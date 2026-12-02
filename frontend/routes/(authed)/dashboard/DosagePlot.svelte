<!-- estrannai.se as a svelte component -->

<script lang="ts" module>
  import * as e2 from "#lib/e2.svelte.ts";
  import { DateTime, Interval } from "luxon";

  export class Data {
    private anchorEnd_ = $state<DateTime<true>>();
    private doses = $state<{
      dosage?: api.Dosage;
      history?: e2.DosageHistory;
    }>({});

    readonly dosage = $derived(this.doses?.dosage);
    readonly history = $derived(this.doses?.history ?? []);
    readonly anchorEnd = $derived(this.anchorEnd_!);
    readonly predictDays = $derived(
      this.dosage
        ? e2.defaultPlotPredictDays(this.dosage.interval)
        : e2.predictAhead().as("days"),
    );

    readonly predictedInterval = $derived(
      Interval.fromDateTimes(
        // Predict ahead proportional to the dosing interval (falling back to preference).
        this.anchorEnd,
        this.anchorEnd.plus({
          milliseconds: Math.round(this.predictDays * 86_400_000),
        }),
      ) as Interval<true>,
    );

    readonly wpathRange = $derived(e2.wpathRange(e2.conversionFactor()));

    readonly idealTrough = $derived(
      this.dosage && e2.idealE2Trough(this.dosage, e2.conversionFactor()),
    );
    readonly idealPeak = $derived(
      this.dosage && e2.idealE2Peak(this.dosage, e2.conversionFactor()),
    );
    readonly idealAverage = $derived(
      this.dosage && e2.idealE2Average(this.dosage, e2.conversionFactor()),
    );

    constructor(init: {
      anchorEnd: DateTime<true>;
      doses: NonNullable<typeof Data.prototype.doses>;
    }) {
      if (init) {
        this.anchorEnd_ = init.anchorEnd;
        this.doses = init.doses;
      }
    }
  }
</script>

<script lang="ts">
  import type * as charts from "lightweight-charts";
  import Icon from "#lib/components/Icon.svelte";
  import Tooltip from "#lib/components/popovers/Tooltip.svelte";

  import * as api from "#lib/api.ts";
  import { createChart, LineStyle, LastPriceAnimationMode } from "lightweight-charts";
  import { untrack } from "svelte";
  import { fade } from "svelte/transition";

  const HISTORY_FETCH_COOLDOWN_MS = 5000;

  let {
    data,
    hasMoreHistory = false,
    loadingHistory = false,
    loadedHistoryBefore,
    oneditdose,
    onlogdose,
    onneedhistory,
  }: {
    data: Data;
    hasMoreHistory?: boolean;
    loadingHistory?: boolean;
    loadedHistoryBefore?: DateTime;
    oneditdose?: (dose: e2.Dose) => void;
    onlogdose?: (takenAt: DateTime) => void;
    onneedhistory?: () => Promise<void> | void;
  } = $props();

  let plotDiv = $state<HTMLDivElement | null>(null);
  let plotWidth = $state(0);

  let styles = $derived(e2.gatherStyles(plotDiv));

  let plotTooltipDiv: HTMLDivElement | null = null;
  let plotTooltip = $state<e2.PlotTooltipData | null>(null);
  let hoveredDoseId: string | undefined = undefined;
  let isMarkerHovered = $state(false);

  let renderInterval = $state<Interval<true> | undefined>(undefined);
  let visibleFromSec = $state<number | undefined>(undefined);
  let renderedActualData: charts.LineData<charts.UTCTimestamp>[] = [];
  let renderedPredictionData: charts.LineData<charts.UTCTimestamp>[] = [];
  let renderedWindow: Interval<true> | undefined = undefined;
  let renderedScaleTimes: number[] = [];

  let updatingChart = false;
  let suppressRangeEvents = false;
  let pendingRestoreRange: { fromSec: number; toSec: number } | undefined = undefined;
  let restoreToken = 0;
  let restoreRafId: number | undefined = undefined;

  let pendingMarkerFrame: number | undefined = undefined;
  let initializedRange = false;
  let lastIntervalDays: number | undefined = undefined;
  let lastAnchorEnd: DateTime<true> | undefined = undefined;

  let isPointerActive = false;
  let pendingSync = false;
  let pendingPanResample = false;
  let resampleTimer: ReturnType<typeof setTimeout> | undefined = undefined;
  let uncertaintyTimer: ReturnType<typeof setTimeout> | undefined = undefined;
  let uncertaintyIdleId: number | undefined = undefined;
  let renderGeneration = 0;

  let hasUserInteractionSinceLastFetch = false;
  let fetchInFlight = false;
  let lastFetchCompletedAt = 0;
  let fetchCooldownTimer: ReturnType<typeof setTimeout> | undefined = undefined;

  function cancelDeferredUncertainty() {
    if (uncertaintyTimer !== undefined) {
      clearTimeout(uncertaintyTimer);
      uncertaintyTimer = undefined;
    }
    if (uncertaintyIdleId !== undefined && typeof cancelIdleCallback === "function") {
      cancelIdleCallback(uncertaintyIdleId);
      uncertaintyIdleId = undefined;
    }
  }

  function logicalToTimeSec(logical: number, times: number[]): number | undefined {
    const n = times.length;
    if (n < 2 || !Number.isFinite(logical)) return undefined;
    const last = n - 1;
    const avgStep = Math.max(1e-6, (times[last] - times[0]) / last);
    if (logical <= 0) {
      return times[0] + logical * avgStep;
    }
    if (logical >= last) {
      return times[last] + (logical - last) * avgStep;
    }
    const lo = Math.floor(logical);
    const hi = Math.min(last, lo + 1);
    const frac = logical - lo;
    return times[lo] + frac * (times[hi] - times[lo]);
  }

  function timeSecToLogical(timeSec: number, times: number[]): number | undefined {
    const n = times.length;
    if (n < 2 || !Number.isFinite(timeSec)) return undefined;
    const last = n - 1;
    const avgStep = Math.max(1e-6, (times[last] - times[0]) / last);
    if (timeSec <= times[0]) {
      return (timeSec - times[0]) / avgStep;
    }
    if (timeSec >= times[last]) {
      return last + (timeSec - times[last]) / avgStep;
    }
    let lo = 0;
    let hi = last - 1;
    while (lo < hi) {
      const mid = (lo + hi + 1) >> 1;
      if (times[mid] <= timeSec) {
        lo = mid;
      } else {
        hi = mid - 1;
      }
    }
    const span = times[lo + 1] - times[lo];
    return span > 0 ? lo + (timeSec - times[lo]) / span : lo;
  }

  function currentVisibleTimeSpan(): { fromSec: number; toSec: number } | undefined {
    if (pendingRestoreRange) {
      return pendingRestoreRange;
    }
    if (!chart || renderedScaleTimes.length < 2) return undefined;
    const lr = chart.timeScale().getVisibleLogicalRange();
    if (!lr) return undefined;
    const fromSec = logicalToTimeSec(lr.from, renderedScaleTimes);
    const toSec = logicalToTimeSec(lr.to, renderedScaleTimes);
    if (fromSec === undefined || toSec === undefined || toSec <= fromSec) return undefined;
    return { fromSec, toSec };
  }

  function initialIntervalsForData(targetData: Data): {
    visibleFrom: DateTime<true>;
    visibleTo: DateTime<true>;
    renderIv: Interval<true>;
  } {
    const pastDays = targetData.dosage ? e2.defaultPlotPastDays(targetData.dosage.interval) : 14;
    const visibleFrom = targetData.anchorEnd.minus({
      milliseconds: Math.round(pastDays * 86_400_000),
    }) as DateTime<true>;
    const visibleTo = targetData.predictedInterval.end as DateTime<true>;
    const spanMs = Math.max(3_600_000, visibleTo.toMillis() - visibleFrom.toMillis());
    const renderStart = visibleFrom.minus({
      milliseconds: Math.round(1.5 * spanMs),
    }) as DateTime<true>;
    return {
      visibleFrom,
      visibleTo,
      renderIv: Interval.fromDateTimes(renderStart, visibleTo) as Interval<true>,
    };
  }

  function maybeFetchMoreHistory() {
    if (!hasMoreHistory || !onneedhistory || loadingHistory || fetchInFlight) return;
    if (!hasUserInteractionSinceLastFetch) return;
    if (isPointerActive) return;

    const span = currentVisibleTimeSpan();
    if (!span) return;

    const visSpanSec = Math.max(3600, span.toSec - span.fromSec);
    const warmupDays = e2.historyWarmupDays(data.dosage, data.history);
    const neededStart = DateTime.fromSeconds(span.fromSec - 0.5 * visSpanSec).minus({
      days: warmupDays,
    });

    if (loadedHistoryBefore && neededStart >= loadedHistoryBefore) {
      return;
    }

    const elapsed = lastFetchCompletedAt > 0 ? Date.now() - lastFetchCompletedAt : Infinity;
    if (elapsed < HISTORY_FETCH_COOLDOWN_MS) {
      if (fetchCooldownTimer === undefined) {
        fetchCooldownTimer = setTimeout(() => {
          fetchCooldownTimer = undefined;
          maybeFetchMoreHistory();
        }, HISTORY_FETCH_COOLDOWN_MS - elapsed);
      }
      return;
    }

    if (fetchCooldownTimer !== undefined) {
      clearTimeout(fetchCooldownTimer);
      fetchCooldownTimer = undefined;
    }

    hasUserInteractionSinceLastFetch = false;
    fetchInFlight = true;
    Promise.resolve(onneedhistory()).finally(() => {
      fetchInFlight = false;
      lastFetchCompletedAt = Date.now();
      hasUserInteractionSinceLastFetch = false;
    });
  }

  function scheduleResampleCheck(delayMs = 120) {
    if (resampleTimer !== undefined) {
      clearTimeout(resampleTimer);
    }
    resampleTimer = setTimeout(() => {
      resampleTimer = undefined;
      maybeResampleFromVisibleRange();
      maybeFetchMoreHistory();
    }, delayMs);
  }

  function maybeResampleFromVisibleRange() {
    if (!chart || isPointerActive || !renderInterval) return;

    const span = currentVisibleTimeSpan();
    if (!span) return;

    const vFrom = span.fromSec;
    const vTo = span.toSec;
    const vSpan = Math.max(3600, vTo - vFrom);
    const rStart = renderInterval.start.toUnixInteger();
    const rEnd = renderInterval.end.toUnixInteger();
    const rSpan = Math.max(3600, rEnd - rStart);
    const maxRightEndSec = data.predictedInterval.end.toUnixInteger();

    const nearLeft = vFrom < rStart + 0.5 * vSpan;
    const nearRight = rEnd < maxRightEndSec - 60 && vTo > rEnd - 0.5 * vSpan;
    const zoomedIn = vSpan < rSpan / 5;
    const zoomedOut = vSpan > rSpan * 0.7;

    if (!nearLeft && !nearRight && !zoomedIn && !zoomedOut) {
      return;
    }

    const leftMargin = vSpan > 120 * 86_400 ? vSpan : 1.5 * vSpan;
    const rightMargin = vSpan > 120 * 86_400 ? 0.5 * vSpan : vSpan;
    const newStartSec = Math.floor(vFrom - leftMargin);
    let newEndSec = Math.min(maxRightEndSec, Math.ceil(vTo + rightMargin));
    if (newEndSec <= newStartSec + 3600) {
      newEndSec = newStartSec + 3600;
    }

    if (Math.abs(newStartSec - rStart) < 60 && Math.abs(newEndSec - rEnd) < 60) {
      return;
    }

    pendingPanResample = true;
    renderInterval = Interval.fromDateTimes(
      DateTime.fromSeconds(newStartSec),
      DateTime.fromSeconds(newEndSec),
    ) as Interval<true>;
  }

  function applyMarkers(
    currentLevelSeries: charts.ISeriesApi<"Line", charts.UTCTimestamp>,
    history: e2.DosageHistory,
    windowIv: Interval<true>,
    targetStyles: e2.PlotStyles,
    activeDoseId: string | undefined,
  ) {
    const prevUpdating = updatingChart;
    updatingChart = true;
    try {
      currentLevelSeries.setMarkers(
        history
          .filter((dose) => dose.takenAt >= windowIv.start && dose.takenAt <= windowIv.end)
          .map((dose) => {
            const isHovered = activeDoseId === dose.id;
            return {
              id: dose.id,
              time: dose.takenAt.toUnixInteger() as charts.UTCTimestamp,
              position: "belowBar" as const,
              color: isHovered ? targetStyles.secondary : targetStyles.primary,
              shape: "arrowUp" as const,
              size: isHovered ? 1.5 : 1,
            };
          }),
      );
    } finally {
      updatingChart = prevUpdating;
    }
  }

  function snapToCurveData(
    curveData: charts.LineData<charts.UTCTimestamp>[],
    targetUnix: number,
  ): charts.LineData<charts.UTCTimestamp> | undefined {
    if (curveData.length === 0) return undefined;
    let lo = 0;
    let hi = curveData.length - 1;
    if (targetUnix <= curveData[0].time) return curveData[0];
    while (lo < hi) {
      const mid = (lo + hi + 1) >> 1;
      if (curveData[mid].time <= targetUnix) {
        lo = mid;
      } else {
        hi = mid - 1;
      }
    }
    return curveData[lo];
  }

  function findNearestMarkerDose(
    activeChart: charts.IChartApi,
    currentLevelSeries: charts.ISeriesApi<"Line", charts.UTCTimestamp>,
    point: { x: number; y: number },
    hoveredObjectId: unknown,
  ): e2.Dose | undefined {
    const win = renderedWindow;
    const visibleDoses = win
      ? data.history.filter((dose) => dose.takenAt >= win.start && dose.takenAt <= win.end)
      : data.history;
    if (visibleDoses.length === 0) return undefined;

    if (typeof hoveredObjectId === "string") {
      const direct = visibleDoses.find((dose) => dose.id === hoveredObjectId);
      if (direct) return direct;
    }

    const curveData =
      renderedPredictionData.length > 0
        ? renderedActualData.length > 0
          ? [...renderedActualData, ...renderedPredictionData.slice(1)]
          : renderedPredictionData
        : renderedActualData;
    if (curveData.length === 0) return undefined;

    const maxDistPx = 22;
    let bestDose: e2.Dose | undefined;
    let bestDist = Infinity;

    for (const dose of visibleDoses) {
      const snapped = snapToCurveData(curveData, dose.takenAt.toUnixInteger());
      if (!snapped) continue;

      const x = activeChart.timeScale().timeToCoordinate(snapped.time);
      const lineY = currentLevelSeries.priceToCoordinate(snapped.value);
      if (x === null || lineY === null) continue;

      // belowBar arrowUp markers sit slightly below the curve coordinate.
      const dist = Math.min(
        Math.hypot(point.x - x, point.y - lineY),
        Math.hypot(point.x - x, point.y - (lineY + 14)),
      );
      if (dist <= maxDistPx && dist < bestDist) {
        bestDist = dist;
        bestDose = dose;
      }
    }

    return bestDose;
  }

  let chart = $derived.by(() => {
    if (!plotDiv) {
      return;
    }

    const div = plotDiv;
    return untrack(() => {
      const chart = createChart(div);

      const wpathFake = chart.addLineSeries({
        visible: true,
      }) as charts.ISeriesApi<"Line", charts.UTCTimestamp>;

      const wpathLower = wpathFake.createPriceLine({
        price: 0,
        color: styles.muted,
        lineWidth: 2,
        lineStyle: LineStyle.Dashed,
        axisLabelVisible: true,
        title: "Lower Target",
      });

      const wpathUpper = wpathFake.createPriceLine({
        price: 0,
        color: styles.muted,
        lineWidth: 2,
        lineStyle: LineStyle.Dashed,
        axisLabelVisible: true,
        title: "Upper Target",
      });

      const idealLevel = chart.addLineSeries({
        color: styles.secondary,
        lineWidth: 2,
        lineStyle: LineStyle.Dashed,
        priceLineVisible: false,
        lastValueVisible: false,
      }) as charts.ISeriesApi<"Line", charts.UTCTimestamp>;

      const currentLevel = chart.addLineSeries({
        title: "Current Level",
        color: styles.primary,
        lineWidth: 2,
        lineStyle: LineStyle.Solid,
        priceLineVisible: e2.plotSide() == "left",
        lastValueVisible: true,
        lastPriceAnimation: LastPriceAnimationMode.OnDataUpdate,
      }) as charts.ISeriesApi<"Line", charts.UTCTimestamp>;

      const currentLevelPrediction = chart.addLineSeries({
        color: styles.primary,
        lineWidth: 1,
        lineStyle: LineStyle.LargeDashed,
        priceLineVisible: false,
        lastValueVisible: false,
      }) as charts.ISeriesApi<"Line", charts.UTCTimestamp>;

      const uncertaintyFillColor = e2.withAlpha(styles.primary, 0.2);
      const uncertaintyPredictedFillColor = e2.withAlpha(styles.primary, 0.12);

      const actualLower = chart.addLineSeries(
        e2.uncertaintyLineSeriesOptions(),
      ) as charts.ISeriesApi<"Line", charts.UTCTimestamp>;

      const actualUpper = chart.addLineSeries(
        e2.uncertaintyLineSeriesOptions(),
      ) as charts.ISeriesApi<"Line", charts.UTCTimestamp>;

      const actualBand = new e2.UncertaintyBandPrimitive({
        color: uncertaintyFillColor,
        visible: e2.showUncertainty(),
      });
      actualUpper.attachPrimitive(actualBand);

      const predictedLower = chart.addLineSeries(
        e2.uncertaintyLineSeriesOptions(),
      ) as charts.ISeriesApi<"Line", charts.UTCTimestamp>;

      const predictedUpper = chart.addLineSeries(
        e2.uncertaintyLineSeriesOptions(),
      ) as charts.ISeriesApi<"Line", charts.UTCTimestamp>;

      const predictedBand = new e2.UncertaintyBandPrimitive({
        color: uncertaintyPredictedFillColor,
        visible: e2.showUncertainty(),
      });
      predictedUpper.attachPrimitive(predictedBand);

      chart.timeScale().subscribeVisibleLogicalRangeChange((logicalRange) => {
        if (updatingChart || suppressRangeEvents || pendingRestoreRange || !logicalRange) return;
        const span = currentVisibleTimeSpan();
        if (!span) return;

        visibleFromSec = span.fromSec;
        if (isPointerActive) return;

        if (renderInterval && span.fromSec < renderInterval.start.toUnixInteger()) {
          maybeResampleFromVisibleRange();
        } else {
          scheduleResampleCheck(120);
        }
      });

      chart.subscribeCrosshairMove((ev) => {
        if (updatingChart) return;

        const idealData = e2.lineDataFromSeriesData(ev.seriesData, idealLevel);
        const actualData = e2.lineDataFromSeriesData(ev.seriesData, currentLevel);
        const predictedData = e2.lineDataFromSeriesData(ev.seriesData, currentLevelPrediction);
        const showUnc = e2.showUncertainty();
        const actualP05 = showUnc
          ? e2.lineDataFromSeriesData(ev.seriesData, actualLower)
          : undefined;
        const actualP95 = showUnc
          ? e2.lineDataFromSeriesData(ev.seriesData, actualUpper)
          : undefined;
        const predP05 = showUnc
          ? e2.lineDataFromSeriesData(ev.seriesData, predictedLower)
          : undefined;
        const predP95 = showUnc
          ? e2.lineDataFromSeriesData(ev.seriesData, predictedUpper)
          : undefined;

        const matchedDose = ev.point
          ? findNearestMarkerDose(chart, currentLevel, ev.point, ev.hoveredObjectId)
          : undefined;
        const nextDoseId = matchedDose?.id;
        if (nextDoseId !== hoveredDoseId) {
          hoveredDoseId = nextDoseId;
          isMarkerHovered = nextDoseId !== undefined;
          if (pendingMarkerFrame !== undefined) {
            cancelAnimationFrame(pendingMarkerFrame);
          }
          pendingMarkerFrame = requestAnimationFrame(() => {
            pendingMarkerFrame = undefined;
            if (renderedWindow) {
              applyMarkers(currentLevel, data.history, renderedWindow, styles, hoveredDoseId);
            }
          });
        }

        const hint = matchedDose
          ? `Click to edit (${matchedDose.dose} ${matchedDose.deliveryMethod.units})`
          : undefined;

        plotTooltip = e2.renderPlotTooltip(
          plotTooltip,
          ev,
          plotDiv,
          plotTooltipDiv,
          [
            { name: "Ideal", value: idealData?.value ?? NaN },
            {
              name: "Current",
              value: actualData?.value ?? NaN,
              range: actualP05 && actualP95 ? [actualP05.value, actualP95.value] : undefined,
            },
            {
              name: "Predicted",
              value: predictedData?.value ?? NaN,
              range: !actualData && predP05 && predP95 ? [predP05.value, predP95.value] : undefined,
            },
          ],
          hint,
        );
      });

      chart.subscribeClick((ev) => {
        if (!ev.point) return;

        const matchedDose = findNearestMarkerDose(
          chart,
          currentLevel,
          ev.point,
          ev.hoveredObjectId,
        );
        if (matchedDose) {
          oneditdose?.(matchedDose);
          return;
        }

        if (ev.sourceEvent?.shiftKey) {
          const clickedTime = chart.timeScale().coordinateToTime(ev.point.x);
          if (typeof clickedTime === "number") {
            onlogdose?.(DateTime.fromSeconds(clickedTime));
          }
        }
      });

      return Object.assign(chart, {
        wpathFake,
        wpathLower,
        wpathUpper,
        idealLevel,
        currentLevel,
        currentLevelPrediction,
        actualLower,
        actualUpper,
        actualBand,
        predictedLower,
        predictedUpper,
        predictedBand,
      });
    });
  });

  function clearUncertaintySeries(activeChart: NonNullable<typeof chart>) {
    activeChart.actualLower.setData([]);
    activeChart.actualUpper.setData([]);
    activeChart.actualBand.setData([], []);
    activeChart.predictedLower.setData([]);
    activeChart.predictedUpper.setData([]);
    activeChart.predictedBand.setData([], []);
  }

  function applyUncertaintySeries(
    activeChart: NonNullable<typeof chart>,
    series: e2.ActualUncertaintySeries,
    splitTime: charts.UTCTimestamp,
    hasActual: boolean,
    hasPredicted: boolean,
  ) {
    const actualP05 = hasActual ? series.p05.filter((d) => d.time <= splitTime) : [];
    const actualP95 = hasActual ? series.p95.filter((d) => d.time <= splitTime) : [];
    const predP05 = hasPredicted ? series.p05.filter((d) => d.time >= splitTime) : [];
    const predP95 = hasPredicted ? series.p95.filter((d) => d.time >= splitTime) : [];

    const prevUpdating = updatingChart;
    updatingChart = true;
    try {
      activeChart.actualLower.setData(actualP05);
      activeChart.actualUpper.setData(actualP95);
      activeChart.actualBand.setData(actualP05, actualP95);
      activeChart.predictedLower.setData(predP05);
      activeChart.predictedUpper.setData(predP95);
      activeChart.predictedBand.setData(predP05, predP95);
    } finally {
      updatingChart = prevUpdating;
    }
  }

  function syncChartData() {
    const activeChart = chart;
    if (!activeChart) return;

    const targetData = data;
    const intervalDays = targetData.dosage?.interval;
    const resetRange = !initializedRange || intervalDays !== lastIntervalDays;

    let initialBounds: ReturnType<typeof initialIntervalsForData> | undefined;
    let targetRenderIv = untrack(() => renderInterval);

    if (resetRange || !targetRenderIv) {
      initialBounds = initialIntervalsForData(targetData);
      targetRenderIv = initialBounds.renderIv;
      untrack(() => {
        renderInterval = targetRenderIv;
      });
    } else if (
      lastAnchorEnd &&
      targetRenderIv.end >= lastAnchorEnd &&
      targetData.predictedInterval.end > targetRenderIv.end
    ) {
      targetRenderIv = targetRenderIv.set({
        end: targetData.predictedInterval.end,
      }) as Interval<true>;
      untrack(() => {
        renderInterval = targetRenderIv;
      });
    }

    lastAnchorEnd = targetData.anchorEnd;

    const cf = e2.conversionFactor();
    const showUnc = e2.showUncertainty();
    // Read plotHighDensity so density changes trigger resampling.
    e2.plotPreferences.plotHighDensity;

    cancelDeferredUncertainty();
    const gen = ++renderGeneration;
    const deferMcmc = pendingPanResample;
    pendingPanResample = false;

    const restoreTarget = resetRange
      ? undefined
      : (pendingRestoreRange ?? currentVisibleTimeSpan());

    let computedTimestamps: DateTime[] = [];
    let computedActiveDoses: e2.PreparedDose[] = [];
    let computedSplitTime = targetData.anchorEnd.toUnixInteger() as charts.UTCTimestamp;
    let hasActual = true;
    let hasPredicted = true;
    let syncSeries: e2.ActualUncertaintySeries | undefined;
    let idealData: charts.LineData<charts.UTCTimestamp>[] = [];

    if (targetData.dosage) {
      const actualRes = e2.fillE2ActualForWindow(
        targetRenderIv,
        targetData.anchorEnd,
        targetData.dosage,
        targetData.history,
        cf,
        {
          includeUncertainty: showUnc && !deferMcmc,
        },
      );
      computedTimestamps = actualRes.timestamps;
      computedActiveDoses = actualRes.activeDoses;
      computedSplitTime = actualRes.splitTime;
      hasActual = actualRes.hasActual;
      hasPredicted = actualRes.hasPredicted;
      syncSeries = actualRes;

      idealData = e2.fillE2IdealData(targetRenderIv, targetData.dosage, cf, {
        takenAt: targetData.history[targetData.history.length - 1]?.takenAt ?? targetData.anchorEnd,
        timestamps: computedTimestamps,
      });
    }

    const actualData =
      syncSeries && hasActual
        ? syncSeries.actual.filter((d) => d.time <= computedSplitTime)
        : [];
    const actualPredictionData =
      syncSeries && hasPredicted
        ? syncSeries.actual.filter((d) => d.time >= computedSplitTime)
        : [];

    const nextScaleTimes: number[] = [];
    const pushScaleTime = (sec: number) => {
      if (nextScaleTimes.length === 0 || sec > nextScaleTimes[nextScaleTimes.length - 1]) {
        nextScaleTimes.push(sec);
      }
    };
    pushScaleTime(targetRenderIv.start.toUnixInteger());
    for (const t of computedTimestamps) {
      pushScaleTime(t.toUnixInteger());
    }
    pushScaleTime(targetRenderIv.end.toUnixInteger());

    renderedActualData = actualData;
    renderedPredictionData = actualPredictionData;
    renderedWindow = targetRenderIv;
    renderedScaleTimes = nextScaleTimes;

    updatingChart = true;
    try {
      activeChart.wpathFake.setData([
        { time: targetRenderIv.start.toUnixInteger() as charts.UTCTimestamp },
        { time: targetRenderIv.end.toUnixInteger() as charts.UTCTimestamp },
      ]);
      activeChart.wpathLower.applyOptions({ price: targetData.wpathRange.lower });
      activeChart.wpathUpper.applyOptions({ price: targetData.wpathRange.upper });

      activeChart.idealLevel.setData(idealData);
      activeChart.currentLevel.setData(actualData);
      activeChart.currentLevelPrediction.setData(actualPredictionData);

      if (showUnc && !deferMcmc && syncSeries) {
        applyUncertaintySeries(activeChart, syncSeries, computedSplitTime, hasActual, hasPredicted);
      } else {
        clearUncertaintySeries(activeChart);
      }

      applyMarkers(
        activeChart.currentLevel,
        targetData.history,
        targetRenderIv,
        styles,
        hoveredDoseId,
      );

      let targetRange: { fromSec: number; toSec: number } | undefined;
      if (resetRange && initialBounds) {
        targetRange = {
          fromSec: initialBounds.visibleFrom.toUnixInteger(),
          toSec: initialBounds.visibleTo.toUnixInteger(),
        };
        initializedRange = true;
        lastIntervalDays = intervalDays;
      } else if (restoreTarget) {
        targetRange = restoreTarget;
      }

      if (targetRange) {
        const lFrom = timeSecToLogical(targetRange.fromSec, nextScaleTimes);
        const lTo = timeSecToLogical(targetRange.toSec, nextScaleTimes);
        if (lFrom !== undefined && lTo !== undefined && lTo > lFrom) {
          pendingRestoreRange = targetRange;
          suppressRangeEvents = true;
          const token = ++restoreToken;
          activeChart.timeScale().setVisibleLogicalRange({ from: lFrom, to: lTo });
          visibleFromSec = targetRange.fromSec;
          if (restoreRafId !== undefined) {
            cancelAnimationFrame(restoreRafId);
          }
          restoreRafId = requestAnimationFrame(() => {
            restoreRafId = undefined;
            if (token === restoreToken) {
              pendingRestoreRange = undefined;
              suppressRangeEvents = false;
            }
          });
        }
      }
    } finally {
      updatingChart = false;
    }

    if (showUnc && deferMcmc && targetData.dosage && computedTimestamps.length > 0) {
      const runDeferred = () => {
        uncertaintyTimer = undefined;
        uncertaintyIdleId = undefined;
        if (gen !== renderGeneration || chart !== activeChart) return;
        if (isPointerActive) {
          pendingSync = true;
          return;
        }
        const mcmcSeries = e2.computeActualWithUncertainty({
          timestamps: computedTimestamps,
          doses: computedActiveDoses,
          conversionFactor: cf,
          includeUncertainty: true,
        });
        if (gen !== renderGeneration || chart !== activeChart) return;
        applyUncertaintySeries(activeChart, mcmcSeries, computedSplitTime, hasActual, hasPredicted);
      };

      if (typeof requestIdleCallback === "function") {
        uncertaintyIdleId = requestIdleCallback(runDeferred, { timeout: 150 });
      } else {
        uncertaintyTimer = setTimeout(runDeferred, 16);
      }
    }
  }

  // Track pointer/touch/wheel interactions so setData never interrupts an active gesture
  // and history fetches require a real user interaction + 5s cooldown between batches.
  $effect(() => {
    const div = plotDiv;
    if (!div) return;

    const markInteraction = () => {
      hasUserInteractionSinceLastFetch = true;
      pendingRestoreRange = undefined;
      suppressRangeEvents = false;
    };

    const onPointerDown = () => {
      isPointerActive = true;
      markInteraction();
      cancelDeferredUncertainty();
    };
    const onPointerEnd = () => {
      if (!isPointerActive) return;
      isPointerActive = false;
      if (pendingSync) {
        pendingSync = false;
        syncChartData();
      }
      maybeResampleFromVisibleRange();
      maybeFetchMoreHistory();
    };
    const onWheel = () => {
      markInteraction();
      cancelDeferredUncertainty();
    };

    div.addEventListener("pointerdown", onPointerDown, { passive: true });
    div.addEventListener("touchstart", onPointerDown, { passive: true });
    div.addEventListener("wheel", onWheel, { passive: true });
    window.addEventListener("pointerup", onPointerEnd, { passive: true });
    window.addEventListener("pointercancel", onPointerEnd, { passive: true });
    window.addEventListener("touchend", onPointerEnd, { passive: true });
    window.addEventListener("touchcancel", onPointerEnd, { passive: true });

    return () => {
      div.removeEventListener("pointerdown", onPointerDown);
      div.removeEventListener("touchstart", onPointerDown);
      div.removeEventListener("wheel", onWheel);
      window.removeEventListener("pointerup", onPointerEnd);
      window.removeEventListener("pointercancel", onPointerEnd);
      window.removeEventListener("touchend", onPointerEnd);
      window.removeEventListener("touchcancel", onPointerEnd);
    };
  });

  $effect(() => {
    const c = chart;
    return () => {
      if (pendingMarkerFrame !== undefined) {
        cancelAnimationFrame(pendingMarkerFrame);
        pendingMarkerFrame = undefined;
      }
      if (restoreRafId !== undefined) {
        cancelAnimationFrame(restoreRafId);
        restoreRafId = undefined;
      }
      if (resampleTimer !== undefined) {
        clearTimeout(resampleTimer);
        resampleTimer = undefined;
      }
      if (fetchCooldownTimer !== undefined) {
        clearTimeout(fetchCooldownTimer);
        fetchCooldownTimer = undefined;
      }
      cancelDeferredUncertainty();
      c?.remove();
    };
  });

  // Enable high-density mode for larger plots without creating a data-effect feedback loop.
  $effect(() => {
    const high = plotWidth > 512;
    if (untrack(() => e2.plotPreferences.plotHighDensity) !== high) {
      e2.plotPreferences.plotHighDensity = high;
    }
  });

  // Watch changes to styling.
  $effect(() => {
    if (!chart) {
      return;
    }

    chart.applyOptions(e2.chartOptions(styles));
    chart.wpathFake.applyOptions({
      visible: e2.showIdealLevels(),
    });

    const baseLineOpts = e2.lineSeriesOptions();
    for (const series of [
      chart.wpathFake,
      chart.idealLevel,
      chart.currentLevel,
      chart.currentLevelPrediction,
    ]) {
      series.applyOptions(baseLineOpts);
    }

    const showUnc = e2.showUncertainty();
    const uncOpts = e2.uncertaintyLineSeriesOptions(showUnc);
    chart.actualLower.applyOptions(uncOpts);
    chart.actualUpper.applyOptions(uncOpts);
    chart.actualBand.setOptions({
      color: e2.withAlpha(styles.primary, 0.2),
      visible: showUnc,
    });
    chart.predictedLower.applyOptions(uncOpts);
    chart.predictedUpper.applyOptions(uncOpts);
    chart.predictedBand.setOptions({
      color: e2.withAlpha(styles.primary, 0.12),
      visible: showUnc,
    });
  });

  // Watch changes to data, renderInterval, or density/units/uncertainty preferences.
  $effect(() => {
    chart;
    data;
    renderInterval;
    e2.conversionFactor();
    e2.showUncertainty();
    e2.plotPreferences.plotHighDensity;

    if (!chart) {
      return;
    }

    if (isPointerActive) {
      pendingSync = true;
      return;
    }

    syncChartData();
  });

  // Record completion timestamp and clear interaction flag whenever a history fetch finishes.
  let wasLoadingHistory = false;
  $effect(() => {
    const loading = loadingHistory;
    if (wasLoadingHistory && !loading) {
      lastFetchCompletedAt = Date.now();
      hasUserInteractionSinceLastFetch = false;
    }
    wasLoadingHistory = loading;
  });

  const earliestDose = $derived(data.history[0]?.takenAt);
  const atBeginningOfHistory = $derived(
    !loadingHistory &&
      !hasMoreHistory &&
      earliestDose !== undefined &&
      visibleFromSec !== undefined &&
      visibleFromSec <= earliestDose.toUnixInteger(),
  );
</script>

<div class="estrannaise spaced">
  {#if loadingHistory || atBeginningOfHistory}
    <div class="history-status-bar">
      <span class="history-pill" transition:fade={{ duration: 150 }}>
        {#if loadingHistory}
          Loading earlier history…
        {:else}
          Beginning of history
        {/if}
      </span>
    </div>
  {/if}

  <div
    class="estrannaise-plot"
    class:clickable={isMarkerHovered}
    bind:this={plotDiv}
    bind:clientWidth={plotWidth}
  >
    <div
      class="estrannaise-plot-tooltip-container"
      style="top: {plotTooltip?.top ?? 0}px; left: {plotTooltip?.left ?? 0}px"
      bind:this={plotTooltipDiv}
    >
      {#if plotTooltip?.visible}
        <div
          class="estrannaise-plot-tooltip text-sm"
          transition:fade={{
            duration: 200,
          }}
        >
          <time class="text-sm" datetime={plotTooltip.time.toISO()}>
            <span class="font-bold">
              {plotTooltip.time.toLocaleString({
                month: "numeric",
                day: "numeric",
                weekday: "long",
              })}
            </span>
            <span>
              {plotTooltip.time.toLocaleString({
                hour: "numeric",
              })}
            </span>
          </time>
          <ul class="tooltip-data p-0">
            {#each plotTooltip.data! as { name, value, range }}
              <li>
                <span class="label font-bold">{name}</span>
                <span class="value text-right">
                  {value}
                  {#if range}
                    <small class="range">{range}</small>
                  {/if}
                </span>
              </li>
            {/each}
          </ul>
          {#if plotTooltip.hint}
            <p class="tooltip-hint">{plotTooltip.hint}</p>
          {/if}
        </div>
      {/if}
    </div>
  </div>

  <ul class="legends">
    <li class="actual primary">
      <Icon name="show-chart" /> Current Levels
    </li>
    <li class="steady secondary">
      <Icon name="auto-graph" /> Ideal Levels
    </li>
    <li class="uncertainty">
      <button
        type="button"
        class="legend-toggle"
        class:active={e2.showUncertainty()}
        aria-pressed={e2.showUncertainty()}
        onclick={() => {
          e2.plotPreferences.showUncertainty = !e2.plotPreferences.showUncertainty;
        }}
      >
        <Icon name="stacked-line-chart" /> Uncertainty
      </button>
      <Tooltip>
        <button type="button" class="legend-help" aria-label="About uncertainty">
          <Icon name="help" />
        </button>
        {#snippet tooltip()}
          5–95% confidence interval across individual pharmacokinetic variation.
        {/snippet}
      </Tooltip>
    </li>
  </ul>
</div>

<style lang="scss">
  .estrannaise {
    position: relative;
  }

  .history-status-bar {
    position: absolute;
    top: -1.75rem;
    right: 0;
    z-index: 5;
    pointer-events: none;
  }

  .history-pill {
    display: inline-block;
    padding: 0.15rem 0.55rem;
    font-size: 0.75rem;
    color: var(--pico-muted-color);
    background: var(--pico-card-sectioning-background-color, var(--pico-card-background-color));
    border: var(--pico-border-width) solid var(--pico-muted-border-color);
    border-radius: 999px;
  }

  .estrannaise-plot {
    --pico-background-color: var(--pico-card-background-color);

    height: clamp(250px, 20vh, 500px);
    position: relative;

    &.clickable {
      cursor: pointer;
    }

    // Reset pico.css' table styling.
    :global {
      th,
      td {
        border: initial;
      }
    }
  }

  .estrannaise-plot-tooltip-container {
    position: absolute;
    z-index: 10;
    pointer-events: none;

    .estrannaise-plot-tooltip {
      padding: calc(var(--pico-spacing) / 2);
      max-width: 40ch;

      border: var(--pico-border-width) solid var(--pico-primary-border);
      border-radius: var(--pico-border-radius);
      background: var(--pico-primary-background);
      color: var(--pico-primary-inverse);

      opacity: 0.75;
      backdrop-filter: blur(4px);
    }

    time {
      text-align: center;
      margin-bottom: calc(var(--pico-spacing) / 4);

      display: flex;
      flex-direction: row;
      justify-content: space-between;
      gap: calc(var(--pico-spacing) / 2);
    }

    ul {
      margin: 0;

      display: grid;
      grid-template-columns: 1fr auto;
      grid-column-gap: calc(var(--pico-spacing) / 2);

      li {
        display: contents; // grid time
      }

      .value {
        display: flex;
        flex-direction: column;
        align-items: flex-end;
      }

      .range {
        font-size: 0.8em;
        opacity: 0.85;
        white-space: nowrap;
      }
    }

    .tooltip-hint {
      margin: calc(var(--pico-spacing) / 3) 0 0;
      padding-top: calc(var(--pico-spacing) / 4);
      border-top: 1px solid color-mix(in srgb, currentColor 25%, transparent);
      font-size: 0.8em;
      opacity: 0.9;
      text-align: center;
    }
  }

  .legends {
    width: 100%;
    padding: 0;

    display: flex;
    flex-direction: row;
    flex-wrap: wrap;
    justify-content: center;
    gap: var(--pico-spacing) calc(2 * var(--pico-spacing));

    li {
      list-style: none;
      display: inline-flex;
      align-items: center;
      gap: 0.35em;
    }

    .legend-toggle,
    .legend-help {
      background: none;
      border: none;
      box-shadow: none;
      padding: 0;
      margin: 0;
      text-decoration: none;
      display: inline-flex;
      align-items: center;
      gap: 0.3em;
    }

    .legend-toggle {
      color: var(--pico-muted-color);
      opacity: 0.65;
      cursor: pointer;

      &:hover {
        opacity: 0.9;
      }

      &.active {
        color: color-mix(in srgb, var(--pico-primary) 75%, var(--pico-color));
        opacity: 1;
      }
    }

    .legend-help {
      color: var(--pico-muted-color);
      opacity: 0.55;
      cursor: help;
      line-height: 1;
      vertical-align: center;

      &:hover,
      &:focus-visible {
        opacity: 0.95;
        color: var(--pico-color);
      }

      :global(.material-symbols-rounded) {
        font-size: 1.05em;
      }
    }
  }
</style>

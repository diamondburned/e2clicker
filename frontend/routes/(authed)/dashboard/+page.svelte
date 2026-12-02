<script lang="ts" module>
  import { DateTime, Duration } from "luxon";

  // The rate at which to poll the server for new data.
  const apiUpdateRate = Duration.fromObject({ minutes: 5 });

  // The rate at which to update PK level metrics.
  const metricsUpdateRate = Duration.fromObject({ minutes: 1 });

  // The rate at which to update the clock used for relative times.
  const durationUpdateRate = Duration.fromObject({ second: 1 });

  function mountTimer(duration: Duration, callback: () => void): () => void {
    const v = setInterval(callback, duration.as("milliseconds"));
    return () => clearInterval(v);
  }
</script>

<script lang="ts">
  import LoadingPage from "#lib/components/LoadingPage.svelte";
  import Icon from "#lib/components/Icon.svelte";

  import NextDoseCountdown from "./NextDoseCountdown.svelte";
  import CurrentLevels from "./CurrentLevels.svelte";
  import LevelRange from "./LevelRange.svelte";
  import DoseHistoryTable from "./DoseHistoryTable.svelte";
  import DosagePlot from "./DosagePlot.svelte";
  import DoseEditor from "./DoseEditor.svelte";
  import DoseInfo from "./DoseInfo.svelte";

  import * as e2 from "#lib/e2.svelte.ts";
  import { Data as DosageData } from "./DosagePlot.svelte";
  import { logErrorToast } from "#lib/toasts.ts";
  import { onMount } from "svelte";

  // Update this every second.
  // We'll use this just to render relative times.
  let now = $state(DateTime.now());
  onMount(() =>
    mountTimer(durationUpdateRate, () => {
      now = DateTime.now();
    }),
  );

  // Update PK metrics once a minute (and on dose edits).
  let metricsNow = $state(DateTime.now());
  onMount(() =>
    mountTimer(metricsUpdateRate, () => {
      metricsNow = DateTime.now();
    }),
  );

  let historyAnchor = $state(DateTime.now());
  const historyStore = new e2.HistoryStore();

  onMount(() => {
    historyStore.init();
    return mountTimer(apiUpdateRate, () => {
      historyAnchor = DateTime.now();
      historyStore.refresh().catch((err) => {
        logErrorToast("Failed to refresh dosage history", err);
      });
    });
  });

  // Update all the information on this page
  // by refreshing history and updating all time inputs.
  const update = (savedTakenAt?: DateTime, deletedIds?: string[]) => {
    const t = DateTime.now();
    now = t;
    metricsNow = t;
    historyAnchor = t;
    historyStore.refresh({ savedTakenAt, deletedIds }).catch((err) => {
      logErrorToast("Failed to refresh dosage history", err);
    });
  };

  let doses = $derived({
    dosage: historyStore.dosage,
    history: historyStore.doses,
  });

  let plotAnchorEnd = $derived.by(() => {
    const lastDoseAt = doses.history[doses.history.length - 1]?.takenAt;
    return (
      lastDoseAt && lastDoseAt > historyAnchor ? lastDoseAt : historyAnchor
    ) as DateTime<true>;
  });

  let dosageData = $derived(
    new DosageData({
      doses,
      anchorEnd: plotAnchorEnd,
    }),
  );

  let levelMetrics = $derived(
    doses.dosage
      ? e2.computeLevelMetrics({
          now: metricsNow,
          dosage: doses.dosage,
          history: doses.history ?? [],
        })
      : undefined,
  );

  let editorOpen = $state(false);
  let editorMode = $state<"create" | "edit">("edit");
  let editorDose = $state<e2.Dose | undefined>(undefined);
  let editorInitialTakenAt = $state<DateTime | undefined>(undefined);

  function openEditDose(dose: e2.Dose) {
    editorMode = "edit";
    editorDose = dose;
    editorInitialTakenAt = undefined;
    editorOpen = true;
  }

  function openCreateDose(takenAt?: DateTime) {
    editorMode = "create";
    editorDose = undefined;
    editorInitialTakenAt = takenAt;
    editorOpen = true;
  }
</script>

<svelte:head>
  <title>Dashboard - e2clicker</title>
</svelte:head>

<LoadingPage promise={historyStore.firstPromise}>
  {#if doses?.dosage}
    <section class="dashboard-grid">
      <div id="next-dose">
        <NextDoseCountdown {now} {doses} onsubmit={() => update()} />
      </div>

      <article id="estrannaise-plot">
        <h3>Estrogen Levels</h3>
        <DosagePlot
          data={dosageData}
          hasMoreHistory={historyStore.hasMore}
          loadingHistory={historyStore.loadingMore}
          loadedHistoryBefore={historyStore.loadedFloor}
          oneditdose={openEditDose}
          onlogdose={(takenAt) => openCreateDose(takenAt)}
          onneedhistory={() =>
            historyStore.fetchOlderBatch().catch((err) => {
              logErrorToast("Failed to load earlier dosage history", err);
            })}
        />
      </article>

      {#if levelMetrics}
        <article id="levels-now">
          <CurrentLevels now={metricsNow} metrics={levelMetrics} />
        </article>

        <article id="levels-range">
          <LevelRange metrics={levelMetrics} dosage={doses.dosage} />
        </article>

        <article id="dose-info">
          <DoseInfo dosage={doses.dosage} metrics={levelMetrics} />
        </article>
      {/if}
    </section>

    <section id="dose-history" class="as-card">
      <h2>Dose History</h2>
      <DoseHistoryTable
        {now}
        {doses}
        hasMoreHistory={historyStore.hasMore}
        loadingHistory={historyStore.loadingMore}
        onloadmore={() =>
          historyStore.loadNextPage().catch((err) => {
            logErrorToast("Failed to load earlier dosage history", err);
          })}
        {update}
        oneditdose={openEditDose}
        onlogdose={() => openCreateDose()}
      />
    </section>

    <DoseEditor
      bind:open={editorOpen}
      mode={editorMode}
      dose={editorDose}
      initialTakenAt={editorInitialTakenAt}
      {doses}
      {update}
      onselectdose={openEditDose}
    />
  {:else}
    <section id="setup-required" class="w-fit mx-auto">
      <h2>Further setup required</h2>
      <p>
        You don't currently have a dose schedule set up yet.
        <br />
        <span class="brand">Let's get that set up now!</span>
      </p>
      <footer class="text-center my-6">
        <a href="/settings" role="button">
          Head to settings <Icon name="arrow-forward" />
        </a>
      </footer>
    </section>
  {/if}
</LoadingPage>

<style lang="scss">
  @use "sass:map";
  @use "@picocss/pico/scss/settings" as *;

  section:last-child {
    margin-bottom: var(--pico-block-spacing-vertical);
  }

  .dashboard-grid {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    grid-gap: var(--pico-spacing);

    @mixin name-grid($id) {
      ##{$id} {
        grid-area: $id;
      }
    }

    @include name-grid(next-dose);
    @include name-grid(estrannaise-plot);
    @include name-grid(levels-now);
    @include name-grid(levels-range);
    @include name-grid(dose-info);

    grid-template-areas:
      "next-dose next-dose next-dose"
      "estrannaise-plot estrannaise-plot estrannaise-plot"
      "levels-now levels-range dose-info";

    @media (max-width: map.get(map.get($breakpoints, "md"), "breakpoint")) {
      grid-template-columns: minmax(0, 1fr);
      grid-template-areas:
        "next-dose"
        "estrannaise-plot"
        "levels-now"
        "levels-range"
        "dose-info";
    }

    & > * {
      grid-area: attr(data-grid);
    }

    article {
      margin-bottom: 0;
    }
  }

  #next-dose,
  #setup-required {
    --y-margin: clamp(
      var(--pico-block-spacing-vertical),
      10vh,
      calc(6 * var(--pico-block-spacing-vertical))
    );

    margin-top: var(--y-margin);
    margin-bottom: var(--y-margin);

    font-size: clamp(1em, 5vw, 1.15em);
  }
</style>

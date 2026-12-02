import * as api from "#lib/api.ts";
import { DateTime } from "luxon";
import { convertDoseHistory, type Dose } from "./plot";
import { defaultPlotPastDays, historyWarmupDays } from "./plot.svelte";

export type RefreshHistoryOptions = {
  savedTakenAt?: DateTime;
  deletedIds?: string[];
};

export class HistoryStore {
  dosage = $state<api.Dosage | undefined>(undefined);
  doses = $state.raw<Dose[]>([]);
  hasMore = $state(true);
  loadingMore = $state(false);
  loadedFloor = $state<DateTime | undefined>(undefined);
  error = $state<Error | undefined>(undefined);
  firstPromise = $state<Promise<void>>(new Promise(() => {}));

  private byId = new Map<string, Dose>();
  private cursor: api.DoseHistoryCursor | undefined = undefined;
  private targetStart: DateTime | undefined = undefined;
  private loadMorePromise: Promise<void> | undefined = undefined;
  private refreshPromise: Promise<void> | undefined = undefined;
  private initialized = false;

  init(): Promise<void> {
    const p = this.initInternal();
    this.firstPromise = p;
    return p;
  }

  private async initInternal(): Promise<void> {
    this.error = undefined;
    const [dosageRes, firstPage] = await Promise.all([
      api.dosage({}),
      api.dosageHistory({ limit: 200 }),
    ]);

    this.dosage = dosageRes.dosage;
    this.byId.clear();
    this.mergeDoses(firstPage.doses);
    this.setCursorState(firstPage.hasMore, firstPage.nextCursor);
    this.initialized = true;

    const computeInitialTarget = () =>
      DateTime.now().minus({ days: this.batchSpanDays() });

    let target = computeInitialTarget();
    while (this.hasMore && this.cursor) {
      const cursorDt = this.cursorDate();
      if (!cursorDt || cursorDt <= target) break;

      const page = await api.dosageHistory({
        beforeTakenAt: this.cursor.takenAt,
        beforeId: this.cursor.id,
        limit: 200,
      });
      this.mergeDoses(page.doses);
      this.setCursorState(page.hasMore, page.nextCursor);
      target = computeInitialTarget();
    }
  }

  batchSpanDays(): number {
    const visiblePast = this.dosage ? Math.ceil(defaultPlotPastDays(this.dosage.interval)) : 14;
    const warmup = historyWarmupDays(this.dosage, this.doses);
    return Math.max(90, warmup + visiblePast);
  }

  private setCursorState(hasMore: boolean, nextCursor?: api.DoseHistoryCursor) {
    this.hasMore = hasMore && Boolean(nextCursor);
    this.cursor = this.hasMore ? nextCursor : undefined;
    this.loadedFloor = this.cursorDate();
  }

  private cursorDate(): DateTime | undefined {
    if (!this.cursor) return undefined;
    const dt = DateTime.fromISO(this.cursor.takenAt);
    return dt.isValid ? dt : undefined;
  }

  private mergeDoses(rawDoses: api.Dose[]) {
    if (rawDoses.length === 0) return;
    for (const dose of convertDoseHistory(rawDoses)) {
      this.byId.set(dose.id, dose);
    }
    this.rebuildDoses();
  }

  private rebuildDoses() {
    this.doses = Array.from(this.byId.values()).sort(
      (a, b) => a.takenAt.toMillis() - b.takenAt.toMillis() || a.id.localeCompare(b.id),
    );
  }

  async fetchOlderBatch(): Promise<void> {
    if (!this.initialized || !this.hasMore || !this.cursor) {
      return;
    }
    const cursorDt = this.cursorDate();
    if (!cursorDt) {
      return;
    }
    const batchTarget = cursorDt.minus({ days: this.batchSpanDays() });
    return this.ensureLoadedUntil(batchTarget);
  }

  async ensureLoadedUntil(target: DateTime): Promise<void> {
    if (!this.initialized || !this.hasMore || !this.cursor || !target.isValid) {
      return;
    }

    if (this.targetStart === undefined || target < this.targetStart) {
      this.targetStart = target;
    }

    const cursorDt = this.cursorDate();
    if (cursorDt && cursorDt <= this.targetStart) {
      return;
    }

    if (this.loadMorePromise) {
      return this.loadMorePromise;
    }

    this.loadMorePromise = this.drainUntilTarget().finally(() => {
      this.loadMorePromise = undefined;
      this.loadingMore = false;
    });
    return this.loadMorePromise;
  }

  private async drainUntilTarget(): Promise<void> {
    this.loadingMore = true;
    try {
      while (this.hasMore && this.cursor && this.targetStart) {
        const cursorDt = this.cursorDate();
        if (!cursorDt || cursorDt <= this.targetStart) {
          break;
        }

        const page = await api.dosageHistory({
          beforeTakenAt: this.cursor.takenAt,
          beforeId: this.cursor.id,
          limit: 200,
        });
        this.mergeDoses(page.doses);
        this.setCursorState(page.hasMore, page.nextCursor);
      }
      this.error = undefined;
    } catch (err) {
      this.error = err instanceof Error ? err : new Error(`${err}`);
      throw this.error;
    }
  }

  async loadNextPage(limit = 100): Promise<void> {
    if (!this.initialized || !this.hasMore || !this.cursor) {
      return;
    }
    if (this.loadMorePromise) {
      await this.loadMorePromise;
      return;
    }

    const run = async () => {
      this.loadingMore = true;
      try {
        if (!this.hasMore || !this.cursor) return;
        const page = await api.dosageHistory({
          beforeTakenAt: this.cursor.takenAt,
          beforeId: this.cursor.id,
          limit,
        });
        this.mergeDoses(page.doses);
        this.setCursorState(page.hasMore, page.nextCursor);
        this.error = undefined;
      } catch (err) {
        this.error = err instanceof Error ? err : new Error(`${err}`);
        throw this.error;
      }
    };

    this.loadMorePromise = run().finally(() => {
      this.loadMorePromise = undefined;
      this.loadingMore = false;
    });
    return this.loadMorePromise;
  }

  async refresh(opts: RefreshHistoryOptions = {}): Promise<void> {
    if (opts.deletedIds && opts.deletedIds.length > 0) {
      let removed = false;
      for (const id of opts.deletedIds) {
        if (this.byId.delete(id)) removed = true;
      }
      if (removed) this.rebuildDoses();
    }

    if (!this.initialized) {
      return;
    }

    const run = async () => {
      const recentFloor = DateTime.now().minus({ days: 30 });
      const recentFloorIso = recentFloor.toISO()!;

      const [dosageRes, recentDoses] = await Promise.all([
        api.dosage({}),
        this.fetchAllSince(recentFloorIso),
      ]);

      this.dosage = dosageRes.dosage;

      const seenRecent = new Set(recentDoses.map((d) => d.id));
      for (const [id, dose] of this.byId) {
        if (dose.takenAt >= recentFloor && !seenRecent.has(id)) {
          this.byId.delete(id);
        }
      }
      for (const dose of convertDoseHistory(recentDoses)) {
        this.byId.set(dose.id, dose);
      }

      if (opts.savedTakenAt && opts.savedTakenAt.isValid && opts.savedTakenAt < recentFloor) {
        const sliceStart = opts.savedTakenAt.minus({ minutes: 5 }).toISO()!;
        const sliceEnd = opts.savedTakenAt.plus({ minutes: 5 }).toISO()!;
        const slicePage = await api.dosageHistory({
          start: sliceStart,
          end: sliceEnd,
          limit: 500,
        });
        for (const dose of convertDoseHistory(slicePage.doses)) {
          this.byId.set(dose.id, dose);
        }
      }

      this.rebuildDoses();

      if (opts.savedTakenAt && opts.savedTakenAt.isValid) {
        const warmup = historyWarmupDays(this.dosage, this.doses);
        await this.ensureLoadedUntil(opts.savedTakenAt.minus({ days: Math.max(7, warmup) }));
      }
    };

    const next = (this.refreshPromise ?? Promise.resolve()).then(run, run);
    this.refreshPromise = next.finally(() => {
      if (this.refreshPromise === next) {
        this.refreshPromise = undefined;
      }
    });
    return this.refreshPromise;
  }

  private async fetchAllSince(startIso: string): Promise<api.Dose[]> {
    const collected: api.Dose[] = [];
    let beforeTakenAt: string | undefined;
    let beforeId: string | undefined;

    for (;;) {
      const page = await api.dosageHistory({
        start: startIso,
        beforeTakenAt,
        beforeId,
        limit: 500,
      });
      collected.push(...page.doses);
      if (!page.hasMore || !page.nextCursor) {
        break;
      }
      beforeTakenAt = page.nextCursor.takenAt;
      beforeId = page.nextCursor.id;
    }

    return collected;
  }
}

import { useCallback, useEffect, useMemo, useRef } from 'react';
import { create } from 'zustand';
import i18n from '@/i18n';
import { apiClient } from '@/services/api';
import { useAuthStore } from '@/stores';
import { normalizeApiBase } from '@/utils/connection';
import type { AuthFileItem } from '@/types';
import { classifyQuotaFiles } from '@/features/quota/logic';
import { buildTimelineLanes, type TimelineLane } from '@/features/quota/quotaTimelineModel';
import type { QuotaProviderType } from '@/features/quota/providers/types';
import { ANTIGRAVITY_CONFIG } from '@/features/quota/providers/antigravity/data';
import { CLAUDE_CONFIG } from '@/features/quota/providers/claude/data';
import { CODEX_CONFIG } from '@/features/quota/providers/codex/data';
import { COPILOT_CONFIG } from '@/features/quota/providers/copilot/data';
import { DEVIN_CONFIG } from '@/features/quota/providers/devin/data';
import { KIMI_CONFIG } from '@/features/quota/providers/kimi/data';
import { META_CONFIG } from '@/features/quota/providers/meta/data';
import { PLUGIN_CONFIG } from '@/features/quota/providers/plugin/data';
import { XAI_CONFIG } from '@/features/quota/providers/xai/data';
import { getQuotaCacheKey } from '@/utils/quota/identity';
import { QUOTA_TAB_ORDER } from '@/features/quota/constants';
import { useCredentials } from '~/lib/credentials';
import { maskEmail } from '~/lib/format';
import { connectionRevision, errorMessage } from '~/lib/resource';
import { buildKiroLane, isKiroFile, parseKiroLimits } from './kiro';
import { DAY_MS, appendSample, mergeHistory, type Account, type History } from './model';
import { sessionWindowOf, type SessionWindow } from './session';

/** Vendored quota providers plus the ones this panel reads itself. */
export type QuotaType = QuotaProviderType | 'kiro';
export type Lane = Omit<TimelineLane, 'provider'> & {
  provider: QuotaType;
  /** The account's rolling 5-hour window; absent when it reports none. Display only. */
  session?: SessionWindow;
};

/** Provider order of the Quota tabs and cards. */
export const QUOTA_TYPES: readonly QuotaType[] = [...QUOTA_TAB_ORDER, 'kiro'];

interface Fetcher {
  fetchQuota: (file: AuthFileItem, t: typeof i18n.t) => Promise<unknown>;
  buildSuccessState: (data: unknown) => unknown;
}

/** The original dashboard's per-provider quota readers, minus their React bodies. */
const FETCHERS = {
  antigravity: ANTIGRAVITY_CONFIG,
  claude: CLAUDE_CONFIG,
  codex: CODEX_CONFIG,
  copilot: COPILOT_CONFIG,
  devin: DEVIN_CONFIG,
  kimi: KIMI_CONFIG,
  meta: META_CONFIG,
  plugin: PLUGIN_CONFIG,
  xai: XAI_CONFIG,
} as unknown as Record<QuotaProviderType, Fetcher>;

export type QuotaEntry =
  | { key: string; file: AuthFileItem; type: QuotaType; status: 'idle' | 'loading' }
  | { key: string; file: AuthFileItem; type: QuotaType; status: 'error'; error: string }
  | {
      key: string;
      file: AuthFileItem;
      type: QuotaType;
      status: 'success';
      lanes: Lane[];
      fetchedAt: number;
    };

// Pre-rename key, kept so saved history survives the rebrand.
const HISTORY_KEY = 'prox-quota-history-v1';
const HISTORY_PATH = '/observability/quota/history';
const HISTORY_KEEP_MS = 21 * DAY_MS;
const AUTO_REFRESH_MS = 5 * 60_000;
const CONCURRENCY = 4;

/** History is kept per server, so one server's credentials never reach another. */
const historyKey = () => `${HISTORY_KEY}:${normalizeApiBase(useAuthStore.getState().apiBase)}`;

const readHistory = (): History => {
  try {
    const own = localStorage.getItem(historyKey());
    if (own) return JSON.parse(own) as History;
    // History used to live under one key for every server; it moves to the first server read.
    const legacy = localStorage.getItem(HISTORY_KEY);
    if (!legacy) return {};
    localStorage.setItem(historyKey(), legacy);
    localStorage.removeItem(HISTORY_KEY);
    return JSON.parse(legacy) as History;
  } catch {
    return {};
  }
};

const saveHistory = (history: History) => {
  try {
    localStorage.setItem(historyKey(), JSON.stringify(history));
  } catch {
    /* storage full or disabled: history stays in memory */
  }
};

/** One sample per measured lane, keyed like the history. */
const samplesOf = (lanes: Lane[], at: number): History =>
  Object.fromEntries(lanes.filter((l) => l.remaining !== null).map((l) => [l.name, [{ t: at, r: l.remaining as number }]]));

interface QuotaStore {
  /** Connection the results and history belong to; an earlier login's are dropped. */
  revision: number;
  results: Record<string, QuotaEntry>;
  history: History;
  loading: boolean;
  set: (entry: QuotaEntry) => void;
  record: (lanes: Lane[], at: number) => void;
  /** Merge the server's shared history into this browser's. */
  adopt: (server: unknown) => void;
  setLoading: (loading: boolean) => void;
}

const useStore = create<QuotaStore>((set) => ({
  // No connection yet: the first syncRevision loads the connected server's history.
  revision: -1,
  results: {},
  history: {},
  loading: false,
  set: (entry) => set((st) => ({ results: { ...st.results, [entry.key]: entry } })),
  record: (lanes, at) =>
    set((st) => {
      const history = { ...st.history };
      for (const lane of lanes) {
        if (lane.remaining === null) continue;
        history[lane.name] = appendSample(history[lane.name] ?? [], { t: at, r: lane.remaining }, HISTORY_KEEP_MS);
      }
      saveHistory(history);
      return { history };
    }),
  adopt: (server) =>
    set((st) => {
      const history = mergeHistory(st.history, server);
      saveHistory(history);
      return { history };
    }),
  setLoading: (loading) => set({ loading }),
}));

async function fetchLanes(key: string, file: AuthFileItem, type: QuotaType, now: number): Promise<Lane[]> {
  const displayName = file.email || file.name;
  if (type === 'kiro') {
    const raw = await apiClient.get<unknown>('/credentials/kiro-limits', { params: { name: file.name } });
    return [buildKiroLane(key, displayName, parseKiroLimits(raw), now)];
  }
  const fetcher = FETCHERS[type];
  const state = fetcher.buildSuccessState(await fetcher.fetchQuota(file, i18n.t.bind(i18n)));
  const lanes: Lane[] = buildTimelineLanes({
    name: key,
    displayName,
    provider: type,
    quota: state as { status?: string },
    maxPeriodHours: 24 * 14,
  });
  const session = sessionWindowOf(state);
  return session ? lanes.map((lane) => ({ ...lane, session })) : lanes;
}

/** Connection this browser's whole local history was last sent on. */
let uploadedOn: number | null = null;

/**
 * Send samples to the server and adopt its history, which holds what every
 * browser recorded. The first sync on a connection sends the whole local
 * history so samples taken before the server kept them are not lost.
 * `startedOn` is the connection the samples were taken on; a sync that
 * outlived it is dropped, so one server's history never reaches another.
 */
async function syncHistory(samples: History, startedOn: number) {
  if (startedOn !== connectionRevision()) return;
  syncRevision();
  const body = uploadedOn === startedOn ? samples : useStore.getState().history;
  try {
    const res = await apiClient.post<{ history?: unknown }>(HISTORY_PATH, { samples: body });
    if (startedOn !== connectionRevision()) return;
    uploadedOn = startedOn;
    useStore.getState().adopt(res?.history);
  } catch {
    // An older server or a dropped request: keep the local history and resend it all next time.
    if (uploadedOn === startedOn) uploadedOn = null;
  }
}

/** Start a new connection with no results and its own server's history, so another server's quota never shows. */
function syncRevision() {
  const current = connectionRevision();
  if (useStore.getState().revision !== current)
    useStore.setState({ revision: current, results: {}, history: readHistory(), loading: false });
}

/** Fetch one credential's quota and record it; returns the samples taken. */
async function fetchOne(
  key: string,
  file: AuthFileItem,
  type: QuotaType,
  startedOn = connectionRevision()
): Promise<History> {
  if (startedOn !== connectionRevision()) return {};
  syncRevision();
  const store = {
    ...useStore.getState(),
    set: (entry: QuotaEntry) => startedOn === connectionRevision() && useStore.getState().set(entry),
    record: (lanes: Lane[], at: number) =>
      startedOn === connectionRevision() && useStore.getState().record(lanes, at),
  };
  store.set({ key, file, type, status: 'loading' });
  try {
    const fetchedAt = Date.now();
    const lanes = await fetchLanes(key, file, type, fetchedAt);
    store.set({ key, file, type, status: 'success', lanes, fetchedAt });
    store.record(lanes, fetchedAt);
    return startedOn === connectionRevision() ? samplesOf(lanes, fetchedAt) : {};
  } catch (error) {
    store.set({ key, file, type, status: 'error', error: errorMessage(error) });
    return {};
  }
}

async function fetchAll(targets: { key: string; file: AuthFileItem; type: QuotaType }[]) {
  syncRevision();
  // The batch belongs to the connection it was queued on; it stops when that changes.
  const startedOn = connectionRevision();
  const store = useStore.getState();
  if (store.loading) return;
  store.setLoading(true);
  let taken: History = {};
  try {
    const queue = [...targets];
    await Promise.all(
      Array.from({ length: Math.min(CONCURRENCY, queue.length) }, async () => {
        for (let next = queue.shift(); next && startedOn === connectionRevision(); next = queue.shift()) {
          // Read `taken` after the await, or concurrent workers overwrite each other's samples.
          const samples = await fetchOne(next.key, next.file, next.type, startedOn);
          taken = { ...taken, ...samples };
        }
      })
    );
  } finally {
    if (startedOn === connectionRevision()) store.setLoading(false);
  }
  // One sync per batch, so every refresh also picks up what other browsers recorded.
  if (startedOn === connectionRevision()) await syncHistory(taken, startedOn);
}

export interface QuotaView {
  entries: QuotaEntry[];
  fileNames: string[];
  history: History;
  loading: boolean;
  credentialsError: string | null;
  refreshAll: () => void;
  refreshOne: (key: string) => void;
}

/** Quota for every quota-capable credential, fetched once per session and every 5 minutes. */
export function useQuota(): QuotaView {
  const credentials = useCredentials();
  const storeResults = useStore((st) => st.results);
  const storeRevision = useStore((st) => st.revision);
  const current = storeRevision === connectionRevision();
  const results = current ? storeResults : {};
  const storeHistory = useStore((st) => st.history);
  const history = current ? storeHistory : {};
  const loading = useStore((st) => st.loading);

  const targets = useMemo(() => {
    const active = (credentials.data ?? []).filter((file) => !file.disabled);
    return [
      ...classifyQuotaFiles(active.filter((file) => !isKiroFile(file))),
      ...active.filter(isKiroFile).map((file) => ({ file, type: 'kiro' as const })),
    ].map(({ file, type }) => ({ key: getQuotaCacheKey(file), file, type }));
  }, [credentials.data]);
  const fileNames = useMemo(() => [...new Set(targets.map(({ file }) => file.name))], [targets]);
  const lastRead = useRef<typeof targets | null>(null);

  const refreshOne = useCallback(
    (key: string) => {
      const target = targets.find((t) => t.key === key);
      if (!target) return;
      const startedOn = connectionRevision();
      void fetchOne(target.key, target.file, target.type, startedOn).then((samples) => syncHistory(samples, startedOn));
    },
    [targets]
  );

  useEffect(() => {
    syncRevision();
    if ((loading && current) || lastRead.current === targets) return;
    const refreshed = lastRead.current !== null;
    lastRead.current = targets;
    if (targets.length === 0) return;
    const results = useStore.getState().results;
    const pending = refreshed ? targets : targets.filter((target) => !results[target.key]);
    if (pending.length) void fetchAll(pending);
    else if (uploadedOn !== connectionRevision()) void syncHistory({}, connectionRevision());
  }, [targets, loading, current]);

  useEffect(() => {
    if (targets.length === 0) return;
    const timer = window.setInterval(() => void fetchAll(targets), AUTO_REFRESH_MS);
    return () => window.clearInterval(timer);
  }, [targets]);

  const entries = targets.map(
    (t): QuotaEntry => {
      const hit = results[t.key];
      return hit ? { ...hit, file: t.file } : { ...t, status: 'idle' };
    }
  );
  return {
    entries,
    fileNames,
    history,
    loading: credentials.loading || loading,
    credentialsError: credentials.error,
    refreshAll: credentials.refresh,
    refreshOne,
  };
}

/** The credential's note, else its email or file name, masked unless `showEmails`. */
export function entryLabel(entry: QuotaEntry, showEmails: boolean): string {
  const note = typeof entry.file.note === 'string' ? entry.file.note.trim() : '';
  if (note) return note;
  const raw = entry.file.email || entry.file.name;
  return showEmails ? raw : maskEmail(raw);
}

/** One pool account per timeline lane (Antigravity splits a credential into model groups). */
export function entryAccounts(entry: QuotaEntry, label: string): Account[] {
  if (entry.status !== 'success') {
    return [{ id: entry.key, label, weight: 1, remaining: null, resetAtMs: null, periodHours: null }];
  }
  return entry.lanes.map((lane) => ({
    id: lane.name,
    label: lane.groupName ? `${label} · ${lane.groupName}` : label,
    weight: 1,
    remaining: lane.remaining,
    resetAtMs: lane.anchorMs,
    periodHours: lane.periodHours,
    session: lane.session,
  }));
}

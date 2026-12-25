/** Length of the rolling session window some providers report beside their weekly one. */
export const SESSION_PERIOD_HOURS = 5;

/** An account's rolling 5-hour window. */
export interface SessionWindow {
  /** Remaining percent, 0..100. */
  remaining: number;
  /** Next reset instant; later resets repeat every 5 hours. */
  resetAtMs: number | null;
}

const clamp = (v: number) => Math.min(100, Math.max(0, v));
const isNum = (v: unknown): v is number => typeof v === 'number' && Number.isFinite(v);
const resetOf = (v: unknown) => (isNum(v) ? v : null);

/**
 * The account's 5-hour window from a vendored quota success state, or
 * undefined when it reports none. Read structurally: the state is untyped here.
 */
export function sessionWindowOf(state: unknown): SessionWindow | undefined {
  if (!state || typeof state !== 'object') return undefined;
  const { windows, rows } = state as { windows?: unknown; rows?: unknown };
  if (Array.isArray(windows)) {
    // Claude and Codex name the account window `five-hour` and report percent USED.
    // Codex's `code-review-five-hour` and per-feature windows are separate limits.
    const window = windows.find((w) => w?.id === 'five-hour') as
      | { usedPercent?: unknown; resetAtMs?: unknown }
      | undefined;
    if (window && isNum(window.usedPercent)) {
      return { remaining: clamp(100 - window.usedPercent), resetAtMs: resetOf(window.resetAtMs) };
    }
  }
  if (Array.isArray(rows)) {
    // Kimi reports raw counts per limit; its 5-hour row is the rolling request limit.
    const row = rows.find(
      (r) => r?.periodHours === SESSION_PERIOD_HOURS && isNum(r.limit) && r.limit > 0 && isNum(r.used)
    ) as { used: number; limit: number; resetAtMs?: unknown } | undefined;
    if (row) {
      return {
        remaining: clamp(Math.round(((row.limit - row.used) / row.limit) * 100)),
        resetAtMs: resetOf(row.resetAtMs),
      };
    }
  }
  return undefined;
}

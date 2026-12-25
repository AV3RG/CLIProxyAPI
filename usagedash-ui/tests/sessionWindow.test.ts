import { describe, expect, test } from 'bun:test';
import type { TFunction } from 'i18next';
import { CLAUDE_CONFIG, buildClaudeQuotaWindows } from '../src/core/features/quota/providers/claude/data';
import { CODEX_CONFIG, buildCodexQuotaWindows } from '../src/core/features/quota/providers/codex/data';
import { buildKimiQuotaRows } from '../src/core/utils/quota/builders';
import { sessionWindowOf } from '../src/app/features/quota/session';

const t = ((key: string) => key) as unknown as TFunction;
const now = Date.UTC(2026, 11, 9, 12);
const H = 3600;
const nowSec = now / 1000;

const codexState = (rateLimit: Record<string, unknown>, codeReview?: Record<string, unknown>) =>
  CODEX_CONFIG.buildSuccessState({
    planType: 'pro',
    subscriptionActiveUntil: null,
    creditBalance: null,
    creditsUnlimited: false,
    rateLimitResetCreditsAvailableCount: 0,
    rateLimitResetCreditsApplicableAvailableCount: 0,
    rateLimitResetCredits: [],
    rateLimitResetCreditsError: '',
    windows: buildCodexQuotaWindows(
      { rate_limit: rateLimit, code_review_rate_limit: codeReview } as never,
      t
    ),
  });

const claudeState = (payload: Record<string, unknown>) =>
  CLAUDE_CONFIG.buildSuccessState({
    windows: buildClaudeQuotaWindows(payload as never, t),
    extraUsage: null,
    planType: null,
    dollarWindows: [],
    observedAt: new Date(now).toISOString(),
  } as never);

describe('sessionWindowOf', () => {
  test('Codex: reads the account five-hour window, not weekly or code review', () => {
    const state = codexState(
      {
        allowed: true,
        primary_window: { used_percent: 36, limit_window_seconds: 5 * H, reset_at: nowSec + 2 * H },
        secondary_window: { used_percent: 80, limit_window_seconds: 168 * H, reset_at: nowSec + 50 * H },
      },
      {
        allowed: true,
        primary_window: { used_percent: 90, limit_window_seconds: 5 * H, reset_at: nowSec + H },
      }
    );
    expect(sessionWindowOf(state)).toEqual({ remaining: 64, resetAtMs: now + 2 * H * 1000 });
  });

  test('Claude: reads five_hour beside seven_day', () => {
    const state = claudeState({
      five_hour: { utilization: 100, resets_at: new Date(now + 3 * H * 1000).toISOString() },
      seven_day: { utilization: 20, resets_at: new Date(now + 90 * H * 1000).toISOString() },
    });
    expect(sessionWindowOf(state)).toEqual({ remaining: 0, resetAtMs: now + 3 * H * 1000 });
  });

  test('no five-hour window: undefined', () => {
    const state = claudeState({
      seven_day: { utilization: 20, resets_at: new Date(now + 90 * H * 1000).toISOString() },
    });
    expect(sessionWindowOf(state)).toBeUndefined();
    expect(sessionWindowOf({ status: 'success', windows: [] })).toBeUndefined();
    expect(sessionWindowOf(undefined)).toBeUndefined();
  });

  test('five-hour window without a used percent: undefined', () => {
    const state = codexState({
      allowed: true,
      primary_window: { limit_window_seconds: 5 * H, reset_at: nowSec + 2 * H },
      secondary_window: { used_percent: 10, limit_window_seconds: 168 * H, reset_at: nowSec + 50 * H },
    });
    expect(sessionWindowOf(state)).toBeUndefined();
  });

  test('Kimi: reads the 5-hour limit row from raw counts', () => {
    const rows = buildKimiQuotaRows({
      limits: [{ window: { duration: 300, timeUnit: 'TIME_UNIT_MINUTE' }, detail: { limit: 200, used: 50 } }],
      usage: { limit: 1000, used: 900 },
    } as never);
    expect(sessionWindowOf({ status: 'success', rows })).toMatchObject({ remaining: 75 });
  });
});

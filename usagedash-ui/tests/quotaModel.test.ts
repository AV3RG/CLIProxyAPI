import { describe, expect, test } from 'bun:test';
import { buildTimelineLanes } from '../src/core/features/quota/quotaTimelineModel';
import { readDevinQuotaResponse } from '../src/core/services/api/devinQuota';
import {
  HOUR_MS,
  appendSample,
  buildPool,
  burnRate,
  mergeHistory,
  projectAccount,
  type Account,
} from '../src/app/features/quota/model';

const now = Date.UTC(2026, 11, 9, 12);
const account = (over: Partial<Account> = {}): Account => ({
  id: 'a',
  label: 'a',
  weight: 1,
  remaining: 80,
  resetAtMs: now + 10 * HOUR_MS,
  periodHours: 168,
  ...over,
});

describe('Devin quota windows', () => {
  const dailyReset = '1797062400';
  const weeklyReset = '1797148800';
  const readStatus = (planStatus: Record<string, unknown>) =>
    readDevinQuotaResponse({ userStatus: { planStatus } }, now);
  const devinLane = (weeklyFields: Record<string, unknown> = {}) => {
    const data = readStatus({
      dailyQuotaRemainingPercent: 100,
      dailyQuotaResetAtUnix: dailyReset,
      weeklyQuotaResetAtUnix: weeklyReset,
      ...weeklyFields,
    });
    const quota = { ...data, status: 'success' };
    return buildTimelineLanes({
      name: 'devin',
      displayName: 'Devin',
      provider: 'devin',
      quota,
      maxPeriodHours: 24 * 14,
    })[0];
  };

  test('shows exhausted weekly quota when Devin omits the zero percentage', () => {
    expect(devinLane()).toMatchObject({
      remaining: 0,
      anchorMs: Number(weeklyReset) * 1000,
      periodHours: 168,
    });
  });

  test.each([0, 64])('keeps a reported weekly percentage of %i', (remaining) => {
    expect(devinLane({ weeklyQuotaRemainingPercent: remaining })).toMatchObject({
      remaining,
      anchorMs: Number(weeklyReset) * 1000,
      periodHours: 168,
    });
  });

  test.each([null, 'unknown', 101])('leaves a malformed weekly percentage of %p unknown', (value) => {
    expect(devinLane({ weeklyQuotaRemainingPercent: value })).toMatchObject({
      remaining: null,
      anchorMs: Number(weeklyReset) * 1000,
      periodHours: 168,
    });
  });

  test('defaults only an omitted percentage with a valid reset in the same window', () => {
    const quota = readStatus({ dailyQuotaResetAtUnix: dailyReset, weeklyQuotaResetAtUnix: 'unknown' });
    expect(quota.windows.map(({ remainingPercent }) => remainingPercent)).toEqual([0, null]);
    expect(readStatus({}).observedAtMs).toBeNull();
  });
});

describe('burnRate', () => {
  test('averages drops over the trailing window', () => {
    const samples = [
      { t: now - 3 * HOUR_MS, r: 90 },
      { t: now - HOUR_MS, r: 84 },
      { t: now, r: 81 },
    ];
    expect(burnRate(samples, now, 3)).toBeCloseTo(3);
  });

  test('ignores refills inside the window', () => {
    const samples = [
      { t: now - 2 * HOUR_MS, r: 4 },
      { t: now - HOUR_MS, r: 100 },
      { t: now, r: 98 },
    ];
    expect(burnRate(samples, now, 3)).toBeCloseTo(1);
  });

  test('is zero without enough history', () => {
    expect(burnRate([{ t: now, r: 50 }], now, 3)).toBe(0);
  });
});

describe('projectAccount', () => {
  test('drains to zero, then refills at the reset', () => {
    const { points, emptyAt } = projectAccount(account({ remaining: 20 }), 5, now, now + 12 * HOUR_MS);
    expect(emptyAt).toBe(now + 4 * HOUR_MS);
    const refill = points.findIndex((p) => p.t === now + 10 * HOUR_MS && p.v === 100);
    expect(refill).toBeGreaterThan(0);
    expect(points[refill - 1]).toEqual({ t: now + 10 * HOUR_MS, v: 0 });
    expect(points.at(-1)).toEqual({ t: now + 12 * HOUR_MS, v: 90 });
  });

  test('repeats resets every period', () => {
    const { resets } = projectAccount(account({ periodHours: 5 }), 0, now, now + 21 * HOUR_MS);
    expect(resets.map((t) => (t - now) / HOUR_MS)).toEqual([10, 15, 20]);
  });
});

describe('buildPool', () => {
  test('sums weighted accounts and reports the refill jump', () => {
    const accounts = [
      account({ id: 'a', label: 'a', remaining: 50 }),
      account({ id: 'b', label: 'b', remaining: 30, weight: 2, resetAtMs: now + 20 * HOUR_MS }),
      account({ id: 'c', label: 'c', remaining: null }),
    ];
    const pool = buildPool(accounts, {}, {
      now,
      from: now - 24 * HOUR_MS,
      to: now + 48 * HOUR_MS,
      burnWindowHours: 3,
      usageFactor: 1,
    });
    expect(pool.capacity).toBe(400);
    expect(pool.current).toBe(110);
    expect(pool.measured).toBe(2);
    expect(pool.jumps[0]).toEqual({ t: now + 10 * HOUR_MS, delta: 50 });
    expect(pool.jumps[1]).toEqual({ t: now + 20 * HOUR_MS, delta: 140 });
    expect(pool.emptyAt).toBeNull();
  });

  test('finds the first account to run dry', () => {
    const history = {
      a: [{ t: now - 2 * HOUR_MS, r: 30 }],
      b: [{ t: now - 2 * HOUR_MS, r: 90 }],
    };
    const accounts = [account({ id: 'a', label: 'a', remaining: 20 }), account({ id: 'b', label: 'b', remaining: 88 })];
    const pool = buildPool(accounts, history, {
      now,
      from: now - 24 * HOUR_MS,
      to: now + 48 * HOUR_MS,
      burnWindowHours: 3,
      usageFactor: 1,
    });
    expect(pool.burnPerHour).toBeCloseTo(6);
    expect(pool.firstEmpty).toEqual({ label: 'a', at: now + 4 * HOUR_MS });
    expect(pool.recorded[0]).toEqual({ t: now - 2 * HOUR_MS, v: 120 });
  });
});

test('appendSample drops duplicates and old samples', () => {
  const kept = appendSample([{ t: now - 10 * HOUR_MS, r: 1 }, { t: now - 30_000, r: 5 }], { t: now, r: 5 }, 5 * HOUR_MS);
  expect(kept).toEqual([{ t: now - 30_000, r: 5 }]);
});

describe('mergeHistory', () => {
  test('unions both histories per series in time order', () => {
    const local = { a: [{ t: 1, r: 90 }, { t: 3, r: 80 }] };
    const server = { a: [{ t: 2, r: 85 }, { t: 3, r: 80 }], b: [{ t: 5, r: 40 }] };
    expect(mergeHistory(local, server)).toEqual({
      a: [
        { t: 1, r: 90 },
        { t: 2, r: 85 },
        { t: 3, r: 80 },
      ],
      b: [{ t: 5, r: 40 }],
    });
  });

  test('ignores a malformed server payload', () => {
    const local = { a: [{ t: 1, r: 90 }] };
    expect(mergeHistory(local, undefined)).toEqual(local);
    expect(mergeHistory(local, { a: 'x', b: [{ t: 'x', r: 1 }, null] })).toEqual({ a: [{ t: 1, r: 90 }], b: [] });
  });
});

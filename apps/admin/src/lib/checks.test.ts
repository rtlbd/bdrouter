import { expect, test } from 'vitest';
import { checkLimits, judge } from './checks';

const now = Date.parse('2026-01-02T03:04:05Z');
const at = (ago: number) => new Date(now - ago).toISOString();

test.each([
  ['a good one', 'ok', at(0), true, 'ok'],
  ['a good one of 3 minutes', 'ok', at(180_000), true, 'ok'],
  ['a good one that is a little older', 'ok', at(180_001), false, 'old: it was ok, and nothing is known about now'],
  ['a good one of the future', 'ok', at(-180_001), false, 'old: it was ok, and nothing is known about now'],
  ['a bad one', 'failed', at(1000), false, 'failed'],
  ['one that could not be made', 'unknown', at(1000), false, 'unknown'],
  ['one that never was', null, null, false, 'never checked'],
  ['a status without a time', 'ok', null, false, 'never checked'],
])('%s', (_, status, checkedAt, good, text) => {
  expect(judge(status, checkedAt, checkLimits.gateway, now)).toMatchObject({ good, text });
});

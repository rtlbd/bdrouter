import { expect, test } from 'vitest';
import { formatCount, formatMicros, formatTime } from './format';

test.each([
  [0, '0.00 BDT'],
  [1, '0.000001 BDT'],
  [-1, '-0.000001 BDT'],
  [10_000, '0.01 BDT'],
  [1_000_000, '1.00 BDT'],
  [1_100_000, '1.10 BDT'],
  [-1_234_567_123_400, '-1,234,567.1234 BDT'],
  [Number.MAX_SAFE_INTEGER, '9,007,199,254.740991 BDT'],
  [Number.MAX_SAFE_INTEGER + 1, 'too large to be shown exactly'],
  [null, '—'],
])('%s micros are %s', (micros, text) => {
  expect(formatMicros(micros, 'BDT')).toBe(text);
});

test('times are UTC, and no value is a dash', () => {
  expect(formatTime('2026-01-02T03:04:05.678+06:00')).toBe('2026-01-01 21:04:05 UTC');
  expect(formatTime(null)).toBe('—');
  expect(formatCount(null)).toBe('—');
  expect(formatCount(1234567)).toBe('1,234,567');
});

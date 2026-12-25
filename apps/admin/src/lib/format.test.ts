import { expect, test } from 'vitest';
import { formatAge, formatBps, formatCount, formatDecimal, formatMicros, formatTime } from './format';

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

test.each([
  ['0', '0'],
  ['0.0000000000', '0'],
  ['10', '10'],
  ['100', '100'],
  ['2.50', '2.5'],
  ['0.0000000001', '0.0000000001'],
  ['1234567.1000', '1,234,567.1'],
  // A number would give 9007199254740992 and 0.30000000000000004.
  ['9007199254740993.1234567891', '9,007,199,254,740,993.1234567891'],
  ['0.3000000000000000400000001', '0.3000000000000000400000001'],
  ['-1.50', '-1.5'],
  ['1e3', '1e3'], // not what the contract allows: shown as it is
  ['', ''],
])('the decimal %s is shown as %s', (value, text) => {
  expect(formatDecimal(value)).toBe(text);
});

test('a decimal has its unit, and no value is a dash', () => {
  expect(formatDecimal('0.10', 'USD')).toBe('0.1 USD');
  expect(formatDecimal(null, 'USD')).toBe('—');
});

test.each([
  [0, '0 %'],
  [1, '0.01 %'],
  [-1, '-0.01 %'],
  [500, '5 %'],
  [-1250, '-12.5 %'],
  [100_000, '1,000 %'],
  [Number.MAX_SAFE_INTEGER + 1, 'too large to be shown exactly'],
  [null, '—'],
])('%s hundredths of a percent are %s', (bps, text) => {
  expect(formatBps(bps)).toBe(text);
});

test.each([
  [-5000, '0 seconds'],
  [999, '0 seconds'],
  [1000, '1 second'],
  [180_000, '3 minutes'],
  [3_661_000, '1 hour 1 minute'],
  [604_800_000, '7 days'],
  [90_000_000, '1 day 1 hour'],
  [86_401_000, '1 day'], // the second is not worth telling
])('%s ms are %s', (age, text) => {
  expect(formatAge(age)).toBe(text);
});

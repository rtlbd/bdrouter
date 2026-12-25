/** Times are shown in UTC, as in the audit log and in the API. */
export function formatTime(time: string | null): string {
  if (time === null) {
    return '—';
  }
  return `${new Date(time).toISOString().slice(0, 19).replace('T', ' ')} UTC`;
}

const grouped = (digits: string) => digits.replace(/\B(?=(\d{3})+$)/g, ',');

/**
 * A price or a rate, which the API sends as text. No digit is lost, because it never becomes a number;
 * only zeros at the end of the fraction are left out.
 */
export function formatDecimal(value: string | null, unit = ''): string {
  if (value === null) {
    return '—';
  }
  const [, sign = '', units = '', fraction = ''] = /^(-?)(\d+)(?:\.(\d+))?$/.exec(value) ?? [];
  const digits = fraction.replace(/0+$/, '');
  const text = units === '' ? value : `${sign}${grouped(units)}${digits === '' ? '' : `.${digits}`}`;
  return `${text} ${unit}`.trim();
}

/** Hundredths of a percent as percent. */
export function formatBps(bps: number | null): string {
  if (bps === null) {
    return '—';
  }
  if (!Number.isSafeInteger(bps)) {
    return 'too large to be shown exactly';
  }
  const digits = String(Math.abs(bps)).padStart(3, '0');
  return formatDecimal(`${bps < 0 ? '-' : ''}${digits.slice(0, -2)}.${digits.slice(-2)}`, '%');
}

/** How long ago something was, in its two largest units. */
export function formatAge(milliseconds: number): string {
  const seconds = Math.max(0, Math.floor(milliseconds / 1000));
  const parts = [
    { name: 'day', value: Math.floor(seconds / 86_400) },
    { name: 'hour', value: Math.floor(seconds / 3600) % 24 },
    { name: 'minute', value: Math.floor(seconds / 60) % 60 },
    { name: 'second', value: seconds % 60 },
  ];
  const first = parts.findIndex((part) => part.value > 0);
  const shown = first < 0 ? parts.slice(-1) : parts.slice(first, first + 2).filter((part) => part.value > 0);
  return shown.map(({ name, value }) => `${String(value)} ${name}${value === 1 ? '' : 's'}`).join(' ');
}

/** 1 currency unit is 1,000,000 micros. The digits are moved as text: no rounding. */
export function formatMicros(micros: number | null, currency: string | null): string {
  if (micros === null) {
    return '—';
  }
  if (!Number.isSafeInteger(micros)) {
    return 'too large to be shown exactly'; // the JSON parser of the browser has rounded it
  }
  const digits = String(Math.abs(micros)).padStart(7, '0');
  const units = grouped(digits.slice(0, -6));
  const fraction = digits.slice(-6).replace(/0{1,4}$/, '');
  return `${micros < 0 ? '-' : ''}${units}.${fraction} ${currency ?? ''}`.trim();
}

export function formatCount(count: number | null): string {
  return count === null ? '—' : grouped(String(count));
}

export const yesNo = (value: boolean | null): string => (value === null ? '—' : value ? 'yes' : 'no');

/** null is the default of the platform. The API does not say what that is. */
export const formatLimit = (limit: number | null): string =>
  limit === null ? 'platform default' : formatCount(limit);

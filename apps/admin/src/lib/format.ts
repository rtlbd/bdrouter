/** Times are shown in UTC, as in the audit log and in the API. */
export function formatTime(time: string | null): string {
  if (time === null) {
    return '—';
  }
  return `${new Date(time).toISOString().slice(0, 19).replace('T', ' ')} UTC`;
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
  const units = digits.slice(0, -6).replace(/\B(?=(\d{3})+$)/g, ',');
  const fraction = digits.slice(-6).replace(/0{1,4}$/, '');
  return `${micros < 0 ? '-' : ''}${units}.${fraction} ${currency ?? ''}`.trim();
}

export function formatCount(count: number | null): string {
  return count === null ? '—' : String(count).replace(/\B(?=(\d{3})+$)/g, ',');
}

export const yesNo = (value: boolean | null): string => (value === null ? '—' : value ? 'yes' : 'no');

/** null is the default of the platform. The API does not say what that is. */
export const formatLimit = (limit: number | null): string =>
  limit === null ? 'platform default' : formatCount(limit);

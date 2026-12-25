import { formatAge } from './format';

const minute = 60_000;

/** After this a check says nothing about now: three periods of the job that repeats it. */
export const checkLimits = { gateway: 3 * minute, drift: 45 * minute };

export interface Verdict {
  /** Whether somebody may rely on it: a good result that is not old. */
  good: boolean;
  text: string;
  age: string;
}

/**
 * What a stored check says at a time. An old one, or one that never was, is never good. A time in
 * the future is as wrong as an old one.
 */
export function judge(status: string | null, checkedAt: string | null, limit: number, now: number): Verdict {
  if (checkedAt === null || status === null) {
    return { good: false, text: 'never checked', age: '—' };
  }
  const age = now - Date.parse(checkedAt);
  const ago = `${formatAge(age)} ago`;
  return Math.abs(age) <= limit
    ? { good: status === 'ok', text: status, age: ago }
    : { good: false, text: `old: it was ${status}, and nothing is known about now`, age: ago };
}

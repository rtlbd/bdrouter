import type { Schemas } from '@bdrouter/api-client/admin';
import { formatAge, formatBps, formatCount, formatMicros } from './format';

type Setting = Schemas['SystemSetting'];
type Key = Schemas['SystemSettingKey'];

interface About {
  meaning: string;
  /** What a number of it stands for. A setting without it is true or false. */
  number?: { unit: string; min: number; max: number; show: (value: number) => string };
  /** Asked before the change, by the new value. */
  question?: (value: Setting['value']) => string;
}

const hours = { unit: 'hours', min: 1, max: 720, show: (value: number) => `${formatCount(value)} hours` };
const guard = 'This bounds what one person alone may do. A lower value is in force at once, and a second person has to approve a higher one.';

const about: Record<Key, About> = {
  approval_lifetime_hours: { meaning: 'How long an approval request can be decided', number: hours },
  email_verification_required: { meaning: 'Whether customers need a verified address to log in' },
  fx_max_age: {
    meaning: 'The largest age of the exchange rate before requests of customers are refused',
    number: { ...hours, show: (value) => `${hours.show(value)} (${formatAge(value * 3_600_000)})` },
  },
  inference_drain: {
    meaning: 'Drain mode: whether new requests of customers are refused with 503. Running ones go on',
    question: (value) =>
      value === true
        ? 'Every new request of every customer is refused with 503, until somebody switches drain mode off again. It never ends by itself.'
        : 'Customers can send requests again at once. After a restart of the gateway, look first whether its checks are good and newer than the restart, and probe the routes concerned.',
  },
  max_request_duration: {
    meaning: 'The longest call to the gateway',
    number: { unit: 'seconds', min: 270, max: 300, show: (value) => `${formatCount(value)} seconds` },
  },
  platform_output_cap: {
    meaning: 'The upper bound of every output cap',
    number: { unit: 'tokens', min: 16, max: 2_147_483_647, show: (value) => `${formatCount(value)} tokens` },
  },
  price_guard_rail_bps: {
    meaning: 'How far one person alone may move a price or a rate',
    number: { unit: 'hundredths of a percent', min: 0, max: 5000, show: formatBps },
    question: () => guard,
  },
  provider_spend_alarm_usd_micros: {
    meaning: 'The cost of one provider in an hour that raises an alert',
    number: {
      unit: 'millionths of a USD',
      min: 1,
      max: Number.MAX_SAFE_INTEGER,
      show: (value) => formatMicros(value, 'USD'),
    },
  },
  reservation_safety_bps: {
    meaning: 'The margin on top of every hold',
    number: { unit: 'hundredths of a percent', min: 0, max: 10_000, show: formatBps },
  },
  single_operator_daily_cap_micros: {
    meaning: 'What one person alone may approve on a day (UTC), for each currency',
    number: {
      unit: 'millionths of the currency',
      min: 0,
      max: Number.MAX_SAFE_INTEGER,
      show: (value) => `${formatMicros(value, null)} in each currency`,
    },
    question: () => guard,
  },
};

/** The server can be newer than this page: a setting that it does not know is shown as it is. */
export const aboutSetting = (key: string): About =>
  Object.hasOwn(about, key) ? about[key as Key] : { meaning: 'This page does not know the setting' };

export const formatSetting = (key: string, value: Setting['value']): string =>
  typeof value === 'boolean' ? (value ? 'on' : 'off') : (aboutSetting(key).number?.show(value) ?? String(value));

/** A value from a payload or an audit row, whose type nobody has checked. */
export const showSetting = (key: unknown, value: unknown): string =>
  typeof value === 'number' || typeof value === 'boolean'
    ? formatSetting(String(key), value)
    : (JSON.stringify(value) ?? '—');

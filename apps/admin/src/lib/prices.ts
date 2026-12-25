import type { Schemas } from '@bdrouter/api-client/admin';
import { reactive, ref, shallowRef, useTemplateRef } from 'vue';
import { focusOn } from './focus';
import type { Page } from './list';
import { timeInUTC } from './list';
import { asRefusal, type Refusal } from './session';

/** What the versions of prices and rates have in common. */
export interface Version {
  id: string;
  status: Schemas['VersionStatus'];
  effective_from: string;
  effective_to: string | null;
  approval_request_id: string;
}

export const amounts = [
  { name: 'input_usd_per_mtok', label: 'Input', unit: 'USD per million tokens', optional: false },
  { name: 'output_usd_per_mtok', label: 'Output', unit: 'USD per million tokens', optional: false },
  { name: 'cached_read_usd_per_mtok', label: 'Read from the cache', unit: 'USD per million tokens', optional: true },
  { name: 'cached_write_usd_per_mtok', label: 'Written to the cache', unit: 'USD per million tokens', optional: true },
  { name: 'per_request_usd', label: 'Each request', unit: 'USD', optional: true },
] as const;

/** For the head of a table. The amounts have two units, so no caption can say one for all. */
export const amountTitles = amounts.map(({ label, unit }) => `${label}, ${unit}`);

type AmountName = (typeof amounts)[number]['name'];

/** The amounts as somebody typed them. They stay text all the way: a number would lose digits. */
export type Amounts = Record<AmountName, string>;

export const enteredAmounts = (from: Partial<Record<AmountName, string | null>> = {}): Amounts =>
  Object.fromEntries(amounts.map(({ name }) => [name, from[name] ?? ''])) as Amounts;

const orNull = (text: string) => (text.trim() === '' ? null : text.trim());

export const amountsOf = (form: Amounts) => ({
  input_usd_per_mtok: form.input_usd_per_mtok.trim(),
  output_usd_per_mtok: form.output_usd_per_mtok.trim(),
  cached_read_usd_per_mtok: orNull(form.cached_read_usd_per_mtok),
  cached_write_usd_per_mtok: orNull(form.cached_write_usd_per_mtok),
  per_request_usd: orNull(form.per_request_usd),
});

/** An empty start is the time of the approval. */
export const startOf = (entered: string): string | null => (entered === '' ? null : timeInUTC(entered));

/** A plan can be withdrawn until a minute before it begins. */
export const lastWithdrawal = (version: Version): string =>
  new Date(Date.parse(version.effective_from) - 60_000).toISOString();

/** The plan that a list is about to withdraw. The page has the elements `heading` and `status`, for the focus. */
export function useWithdrawal<V extends Version>() {
  const plan = shallowRef<V>();
  const outcome = ref('');
  const heading = useTemplateRef<HTMLElement>('heading');
  const status = useTemplateRef<HTMLElement>('status');
  return {
    plan,
    outcome,
    open(version: V) {
      outcome.value = '';
      plan.value = version;
    },
    close(withdrawn: boolean) {
      outcome.value = withdrawn ? 'The plan is withdrawn.' : '';
      plan.value = undefined;
      void focusOn(withdrawn ? status : heading);
    },
  };
}

/** The version in force and the planned one of one thing, read when it is chosen. */
export function usePresent<V extends Version>(load: (id: string) => Promise<Page<V>>) {
  let run = 0;
  const present = reactive({
    of: '',
    inForce: undefined as V | undefined,
    planned: undefined as V | undefined,
    refusal: undefined as Refusal | undefined,
    async read(id: string) {
      const mine = ++run;
      Object.assign(present, { of: '', inForce: undefined, planned: undefined, refusal: undefined });
      if (id === '') {
        return;
      }
      try {
        const { data } = await load(id);
        if (mine === run) {
          Object.assign(present, {
            of: id,
            inForce: data.find((v) => v.status === 'in_force'),
            planned: data.find((v) => v.status === 'planned'),
          });
        }
      } catch (error) {
        const refusal = asRefusal(error);
        if (mine === run) {
          present.refusal = refusal;
        }
      }
    },
  });
  return present;
}

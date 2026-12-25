import { reactive, shallowRef } from 'vue';
import { useAction } from './action';
import { amendAddress, href, route } from './router';
import { asRefusal, type Refusal } from './session';

export interface Page<T> {
  data: T[];
  next_cursor: string | null;
}

/** The rows of a list of the API that were read so far. */
export interface List<T> {
  rows: readonly T[];
  loaded: boolean;
  busy: boolean;
  more: boolean;
  refusal: Refusal | undefined;
  reload: () => Promise<void>;
  loadMore: () => Promise<void>;
}

/** Reads the first page at once, unless the list waits for a search. */
export function useList<T>(load: (page: { cursor?: string }) => Promise<Page<T>>, wait = false): List<T> {
  let run = 0;
  let next: string | null = null;
  const rows = shallowRef<readonly T[]>([]);

  const read = async (cursor: string | null) => {
    const mine = ++run;
    list.busy = true;
    list.refusal = undefined;
    try {
      const page = await load(cursor === null ? {} : { cursor });
      if (mine === run) {
        rows.value = cursor === null ? page.data : [...rows.value, ...page.data];
        next = page.next_cursor;
        list.more = next !== null;
        list.loaded = true;
      }
    } catch (error) {
      const refusal = asRefusal(error);
      if (mine === run) {
        list.refusal = refusal;
      }
    } finally {
      if (mine === run) {
        list.busy = false;
      }
    }
  };

  const list = reactive({
    rows,
    loaded: false,
    busy: false,
    more: false,
    refusal: undefined as Refusal | undefined,
    reload: () => {
      rows.value = [];
      list.loaded = false;
      list.more = false;
      return read(null);
    },
    loadMore: async () => {
      if (!list.busy && next !== null) {
        await read(next);
      }
    },
  });
  if (!wait) {
    void read(null);
  }
  return list as List<T>;
}

/** Rows that came with something else, for the parts that show a list. */
export const fixedList = <T>(rows: readonly T[]): List<T> => ({
  rows,
  loaded: true,
  busy: false,
  more: false,
  refusal: undefined,
  reload: () => Promise.resolve(),
  loadMore: () => Promise.resolve(),
});

/** Reads every page. For the things of the catalog, which staff make by hand, and for short periods. */
export async function readAll<T>(
  load: (page: { limit: number; cursor?: string }) => Promise<Page<T>>,
  enough: (last: T) => boolean = () => false,
): Promise<T[]> {
  const rows: T[] = [];
  let cursor: string | null = null;
  do {
    const page: Page<T> = await load({ limit: 200, ...(cursor === null ? {} : { cursor }) });
    rows.push(...page.data);
    cursor = page.next_cursor;
    const last = page.data.at(-1);
    if (last === undefined || enough(last)) {
      break;
    }
  } while (cursor !== null);
  return rows;
}

/** Reads one thing at once. */
export function useItem<T>(load: () => Promise<T>) {
  const value = shallowRef<T>();
  let run = 0;

  /** The answer counts only when nothing newer was stored or asked for since it was requested. */
  const read = async () => {
    const mine = ++run;
    try {
      const found = await load();
      if (mine === run) {
        value.value = found;
      }
    } catch (error) {
      const refusal = asRefusal(error);
      if (mine === run) {
        throw refusal;
      }
    }
  };
  const action = useAction(read);
  void action.start();

  return {
    value: value as Readonly<typeof value>,
    action,
    /** Stores what a write returned. A read that is still on its way may be older. */
    set(changed: T) {
      run++;
      value.value = changed;
    },
    /**
     * Reads it again after a write was refused, also while an older read is on its way. False when that failed.
     * A write does not wait for it: a reading that hangs would keep the next one from starting.
     */
    async renew(): Promise<boolean> {
      action.refusal = undefined;
      try {
        await read();
        return true;
      } catch (error) {
        action.refusal = asRefusal(error);
        return false;
      }
    },
  };
}

export interface Field<Name extends string = string> {
  name: Name;
  label: string;
  /** The allowed values. Without them the field takes text. */
  choices?: readonly string[];
  /** A time in UTC. */
  time?: boolean;
  /** Personal data, such as an email address. It stays out of the address of the page. */
  personal?: boolean;
}

export type Values = Record<string, string>;

/**
 * The filters of a list. They are a part of the address of the page, so that a link can set them
 * and the back button restores them. Q is the query of the operation in the API.
 */
export function useFilters<Q extends object>(fields: Field<keyof Q & string>[]) {
  const { screen, id, query } = route.value;
  const path = id === undefined ? screen : `${screen}/${id}`;
  const pick = (keep: (field: Field) => boolean, value: (field: Field) => string): Values =>
    Object.fromEntries(
      fields.filter((f) => keep(f) && value(f) !== '').map((f) => [f.name, value(f)]),
    );
  const values = shallowRef(pick((f) => f.personal !== true, (f) => query.get(f.name) ?? ''));

  return reactive({
    fields: fields as Field[],
    values,
    set(changed: Values) {
      values.value = pick(() => true, (f) => (changed[f.name] ?? '').trim());
      amendAddress(href(path, pick((f) => f.personal !== true, (f) => values.value[f.name] ?? '')));
    },
    /** The API checks the values: an address can hold anything. */
    query: (): Q => pick(() => true, (f) => inUTC(f, values.value[f.name] ?? '')) as Q,
  });
}

const inUTC = (field: Field, value: string): string => (field.time === true ? timeInUTC(value) : value);

/** The value of a datetime-local field has no zone; the console shows and reads UTC only. */
export function timeInUTC(value: string): string {
  const time = new Date(`${value}Z`);
  return Number.isNaN(time.getTime()) ? value : time.toISOString();
}

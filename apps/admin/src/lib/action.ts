import { reactive } from 'vue';
import { asRefusal, type Refusal } from './session';

/** Something that a person starts. A second start while the first one runs does nothing. */
export function useAction<Args extends unknown[]>(run: (...args: Args) => Promise<void>) {
  const action = reactive({
    busy: false,
    refusal: undefined as Refusal | undefined,
    async start(...args: Args) {
      if (action.busy) {
        return;
      }
      action.busy = true;
      action.refusal = undefined;
      try {
        await run(...args);
      } catch (error) {
        action.refusal = asRefusal(error);
      } finally {
        action.busy = false;
      }
    },
  });
  return action;
}

/**
 * The Idempotency-Key of one intention. A repetition of the same request has the same key, so
 * that a lost answer does not lead to a second execution; a changed request has a new one.
 */
export function useIntention() {
  let key = '';
  let last = '';
  return {
    header(body: unknown = null) {
      const text = JSON.stringify(body);
      if (key === '' || text !== last) {
        key = crypto.randomUUID();
        last = text;
      }
      return { 'Idempotency-Key': key };
    },
    /** The intention is carried out. The next request is a new one, even with the same body. */
    done() {
      key = '';
      last = '';
    },
  };
}

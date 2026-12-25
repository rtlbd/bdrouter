import type { Schemas } from '@bdrouter/api-client/admin';
import { shallowReactive } from 'vue';
import { api, may, Refusal, send } from './session';

/** Whether new requests of customers are refused. Every screen says so while it is on. */
export const drain = shallowReactive({
  state: undefined as Schemas['GatewayHealth']['drain'] | undefined,
  /** The last reading failed, so nobody knows. */
  unknown: false,
});

let run = 0;

/**
 * Reads it anew: with each screen, and after a change of the setting. Never by a timer: a page that
 * asks by itself would keep the session of an absent person alive.
 */
export async function readDrain(): Promise<void> {
  const mine = ++run;
  if (!may('gateway.view')) {
    drain.state = undefined;
    drain.unknown = false;
    return;
  }
  try {
    const health = await send(api.GET('/admin/v1/gateway/health'));
    if (mine === run) {
      drain.state = health.drain;
      drain.unknown = false;
    }
  } catch (error) {
    if (!(error instanceof Refusal)) {
      throw error;
    }
    if (mine === run) {
      drain.unknown = true;
    }
  }
}

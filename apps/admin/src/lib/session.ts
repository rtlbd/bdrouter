import { createAdminClient, type Problem, type Schemas } from '@bdrouter/api-client/admin';
import { shallowReactive } from 'vue';
import { noteServerTime } from './clock';
import { navigate } from './router';

export type Me = Schemas['Me'];

/** How far the sign-in has come. The server decides; this only selects the screen. */
type Step =
  | { name: 'starting' }
  | { name: 'unreachable'; refusal: Refusal }
  | { name: 'signedOut'; notice: string }
  | { name: 'secondFactor' }
  | { name: 'enrolment' }
  | { name: 'signedIn'; me: Me; notice: string };

export const session = shallowReactive<{ step: Step }>({ step: { name: 'starting' } });

/** The CSRF token of the session. It lives in memory only and is gone after a reload. */
let csrfToken = '';

export const api = createAdminClient('');

api.use({
  onRequest({ request }) {
    if (csrfToken !== '' && request.method !== 'GET') {
      request.headers.set('x-csrf-token', csrfToken);
    }
  },
  onResponse({ response }) {
    noteServerTime(response.headers.get('date'));
    csrfToken = response.headers.get('x-csrf-token') ?? csrfToken;
  },
});

/** A request that was refused, or that got no usable answer. */
export class Refusal extends Error {
  readonly code: string;
  readonly detail: string;
  readonly errors: { field: string; message: string }[];
  /** What keeps a route or a model from starting, as words of the contract. */
  readonly unmet: string[];
  readonly requestId: string;
  readonly resourceId: string;
  /** Seconds until the next attempt makes sense, or 0. */
  readonly retryAfter: number;

  constructor(problem: Partial<Problem> & { code: string; title: string }, retryAfter = 0) {
    super(problem.title);
    this.code = problem.code;
    this.detail = problem.detail ?? '';
    this.errors = problem.errors ?? [];
    this.unmet = problem.unmet ?? [];
    this.requestId = problem.request_id ?? '';
    this.resourceId = problem.resource_id ?? '';
    this.retryAfter = retryAfter;
  }
}

const isProblem = (body: unknown): body is Problem =>
  typeof body === 'object' && body !== null && 'code' in body && 'title' in body;

type Answer<T> = { data?: T; error?: unknown; response: Response };

/** Waits for the answer of a call and returns its data. Everything else is thrown as a Refusal. */
export async function send<T>(call: Promise<Answer<T>>): Promise<T> {
  let answer: Answer<T>;
  try {
    answer = await call;
  } catch {
    throw new Refusal({ code: 'no_answer', title: 'The API gave no usable answer.', detail: 'Check the connection and try again.' });
  }
  const { data, error, response } = answer;
  if (response.ok) {
    return data as T;
  }
  const refusal = isProblem(error)
    ? new Refusal(error, Number(response.headers.get('retry-after')) || 0)
    : new Refusal({ code: 'no_answer', title: `The API cannot be reached (status ${String(response.status)}).` });
  throw (await followSession(refusal)) ?? refusal;
}

/** Changes the step when a refusal says that the session is not what this page believed. */
async function followSession(refusal: Refusal): Promise<Refusal | undefined> {
  const { name } = session.step;
  if (name !== 'signedIn' && name !== 'secondFactor' && name !== 'enrolment') {
    return undefined;
  }
  if (refusal.code === 'unauthenticated') {
    end('Your session has ended. Sign in again.');
  } else if (refusal.code === 'mfa_required') {
    end('The sign-in was not completed. Sign in again.');
  } else if (refusal.code === 'csrf_failed' && name === 'signedIn') {
    // Another tab signed in again. The browser shares the cookie, but not the CSRF token.
    session.step = { name: 'signedIn', me: await send(api.GET('/admin/v1/me')), notice: '' };
    return new Refusal({
      code: refusal.code,
      title: 'Nothing was changed.',
      detail: 'The session of this page had changed, for example in another tab. Check who is signed in, then try again.',
    });
  } else if (refusal.code === 'csrf_failed') {
    end('The sign-in was not completed. Sign in again.');
  }
  return undefined;
}

function end(notice: string) {
  csrfToken = '';
  session.step = { name: 'signedOut', notice };
}

/** Asks the server who is signed in: after the page was loaded, and at the end of a login. */
export async function resume(notice = ''): Promise<void> {
  session.step = { name: 'starting' };
  try {
    session.step = { name: 'signedIn', me: await send(api.GET('/admin/v1/me')), notice };
  } catch (error) {
    const refusal = asRefusal(error);
    if (refusal.code === 'unauthenticated') {
      end('');
    } else if (refusal.code === 'mfa_required') {
      // The CSRF token of a half-finished login came with the password and cannot be read again.
      end('The sign-in was not completed. Sign in again.');
    } else {
      session.step = { name: 'unreachable', refusal };
    }
  }
}

export async function login(body: Schemas['LoginRequest']): Promise<void> {
  const result = await send(api.POST('/admin/v1/auth/login', { body }));
  session.step = { name: result.totp_confirmed ? 'secondFactor' : 'enrolment' };
}

export async function completeLogin(body: Schemas['SecondFactor']): Promise<void> {
  await send(api.POST('/admin/v1/auth/mfa', { body }));
  await resume();
}

export async function confirmFactor(code: string): Promise<void> {
  await send(api.POST('/admin/v1/auth/mfa/totp/verify', { body: { code } }));
  navigate('account');
  await resume(
    'The second factor is set up. Create recovery codes now, and change your password if somebody else gave it to you.',
  );
}

export function dismissNotice(): void {
  if (session.step.name === 'signedIn') {
    session.step = { ...session.step, notice: '' };
  }
}

export async function logout(): Promise<void> {
  await send(api.POST('/admin/v1/auth/logout'));
  end('You are signed out.');
}

/** For the server has revoked the session of this page itself. */
export const signedOutHere = () => {
  end('You are signed out.');
};

/** Whether the role has a permission. It only hides what the API would refuse. */
export const may = (permission: Schemas['Permission']): boolean =>
  session.step.name === 'signedIn' && session.step.me.permissions.includes(permission);

export const isMe = (staffId: string | null): boolean =>
  session.step.name === 'signedIn' && session.step.me.id === staffId;

/** For catch clauses: a fault of the console itself is not a refusal and is thrown again. */
export function asRefusal(error: unknown): Refusal {
  if (error instanceof Refusal) {
    return error;
  }
  throw error;
}

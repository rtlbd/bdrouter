import type { Problem, Schemas } from '@bdrouter/api-client/admin';
import { afterEach, beforeEach, expect, vi } from 'vitest';
import { type App as VueApp, createApp } from 'vue';

/** Runs the whole console in a simulated browser, against an API that a test describes. */

export interface Call {
  method: string;
  path: string;
  query: Record<string, string>;
  headers: Headers;
  body: unknown;
}

export interface Reply {
  status: number;
  body?: unknown;
  headers?: Record<string, string>;
}

type Handler = (call: Call) => Reply | Promise<Reply>;

let handlers: Record<string, Handler> = {};
let calls: Call[] = [];
let unexpected: string[] = [];
let mounted: VueApp | undefined;

async function answer(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
  const request = new Request(input, init);
  const url = new URL(request.url);
  const text = await request.text();
  const call: Call = {
    method: request.method,
    path: url.pathname,
    query: Object.fromEntries(url.searchParams),
    headers: request.headers,
    body: text === '' ? undefined : JSON.parse(text),
  };
  calls.push(call);
  const handler = handlers[`${call.method} ${call.path}`];
  if (!handler) {
    unexpected.push(`${call.method} ${call.path}`);
    throw new TypeError('no such handler');
  }
  const reply = await handler(call);
  return new Response(reply.body === undefined ? null : JSON.stringify(reply.body), {
    status: reply.status,
    headers: { 'content-type': 'application/json', ...reply.headers },
  });
}

// The client keeps the fetch function that it finds when it is created.
vi.stubGlobal('fetch', answer);
const { default: App } = await import('../App.vue');
const { session } = await import('../lib/session');
const { noteServerTime } = await import('../lib/clock');

beforeEach(() => {
  handlers = {};
  calls = [];
  unexpected = [];
  window.location.hash = '';
  noteServerTime(new Date().toISOString()); // the clock of the server, unless a test sends another one
});

afterEach(() => {
  mounted?.unmount();
  mounted = undefined;
  document.body.innerHTML = '';
  // No screen may ever store anything in the browser, whatever the test did.
  expect(localStorage).toHaveLength(0);
  expect(sessionStorage).toHaveLength(0);
  expect(document.cookie).toBe('');
  expect(unexpected).toEqual([]);
});

/** An answer that arrives when the test says so. */
export function later() {
  let arrive: (reply: Reply) => void = () => undefined;
  const reply = new Promise<Reply>((resolve) => {
    arrive = resolve;
  });
  return {
    reply,
    async arrive(value: Reply) {
      arrive(value);
      await settle();
    },
  };
}

/** Adds or replaces answers. The keys are such as 'GET /admin/v1/me'. */
export function serve(added: Record<string, Handler>): void {
  Object.assign(handlers, added);
}

/** The calls of an operation so far, or all of them. */
export const callsOf = (operation?: string): Call[] =>
  calls.filter((c) => operation === undefined || `${c.method} ${c.path}` === operation);

/** Opens the console at an address, as after a reload. */
export async function open(address = ''): Promise<void> {
  mounted?.unmount();
  document.body.innerHTML = '<div id="app"></div>';
  window.location.hash = address;
  await settle(); // no hashchange follows the start of a real page
  session.step = { name: 'starting' }; // the only state that outlives an App in a test
  mounted = createApp(App);
  mounted.config.warnHandler = (message) => {
    throw new Error(message);
  };
  mounted.mount('#app');
  await settle();
}

/** Waits until every answer has arrived and is on the screen. */
export async function settle(): Promise<void> {
  for (let i = 0; i < 10; i++) {
    await new Promise((resolve) => {
      setTimeout(resolve, 0);
    });
  }
}

/** The text of the page, with a space between two elements. */
export function page(): string {
  const texts: string[] = [];
  const nodes = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  while (nodes.nextNode()) {
    texts.push(nodes.currentNode.nodeValue ?? '');
  }
  return texts.join(' ').replace(/\s+/g, ' ');
}

function only<T extends Element>(found: T[], what: string): T {
  const [first] = found;
  if (first === undefined || found.length > 1) {
    throw new Error(`${String(found.length)} times ${what} in: ${page()}`);
  }
  return first;
}

const named = (selector: string, name: string) =>
  [...document.querySelectorAll<HTMLElement>(selector)].filter((e) => (e.textContent ?? '').trim() === name);

export const buttons = (): string[] =>
  [...document.querySelectorAll('button')].map((b) => (b.textContent ?? '').trim());

export function button(name: string): HTMLButtonElement {
  return only(named('button', name) as HTMLButtonElement[], `the button ${name}`);
}

/** The text of the element that has the focus. */
export const focused = (): string => (document.activeElement?.textContent ?? '').replace(/\s+/g, ' ').trim();

export const links = (): string[] =>
  [...document.querySelectorAll('a')].map((a) => (a.textContent ?? '').trim());

/** Follows a link, or presses a button that does not submit a form. */
export async function press(name: string): Promise<void> {
  only(named('a, button', name), name).click();
  await settle();
}

/** Finds a field by its label, which is also what a screen reader needs. */
export function field(label: string): HTMLInputElement {
  const id = only(named('label', label), `the label ${label}`).getAttribute('for') ?? '';
  return only([...document.querySelectorAll<HTMLInputElement>(`[id="${id}"]`)], `the field ${label}`);
}

export async function enter(values: Record<string, string>): Promise<void> {
  for (const [label, value] of Object.entries(values)) {
    const input = field(label);
    input.value = value;
    input.dispatchEvent(new Event('input'));
    input.dispatchEvent(new Event('change'));
  }
  await settle();
}

/** Ticks a box, or takes the tick away. */
export async function tick(label: string): Promise<void> {
  field(label).click();
  await settle();
}

/** Submits the form that has the button, without the checks of the browser. */
export async function submit(button: string): Promise<void> {
  const form = only(named('button', button), button).closest('form');
  form?.dispatchEvent(new Event('submit', { cancelable: true }));
  await settle();
}

export const problem = (status: number, code: string, more: Partial<Problem> = {}): Reply => ({
  status,
  body: {
    type: `urn:bdrouter:problem:${code}`,
    title: `Title of ${code}.`,
    status,
    code,
    request_id: '00000000-0000-7000-8000-0000000000ff',
    ...more,
  } satisfies Problem,
});

export const ok = (body: unknown, csrf?: string): Reply => ({
  status: 200,
  body,
  ...(csrf === undefined ? {} : { headers: { 'x-csrf-token': csrf } }),
});

export const list = (data: unknown[], next_cursor: string | null = null): Reply => ok({ data, next_cursor });

/** An id that says what it is of: id('a', 1). */
export const id = (kind: string, n = 1): string =>
  `00000000-0000-7000-8000-${kind}${String(n).padStart(12 - kind.length, '0')}`;

export const time = '2026-01-02T03:04:05Z';

const allPermissions: Schemas['Permission'][] = [
  'staff.manage',
  'orgs.view',
  'orgs.suspend',
  'org_limits.request',
  'org_limits.approve',
  'users.view',
  'users.disable',
  'wallets.view',
  'approvals.view',
  'requests.view',
  'audit.view',
  'catalog.view',
  'catalog.edit',
  'routes.probe',
  'prices.view',
  'prices.request',
  'prices.approve',
  'settings.view',
  'settings.edit',
  'settings.approve',
  'gateway.view',
  'approvals.decide',
  'approvals.withdraw',
];

export const me = (changed: Partial<Schemas['Me']> = {}): Schemas['Me'] => ({
  id: id('a'),
  email: 'owner@example.test',
  role: 'owner',
  status: 'active',
  last_login_at: time,
  permissions: allPermissions,
  ...changed,
});

/** Nothing is wrong, and drain mode is off. */
export const gatewayHealth = (changed: Partial<Schemas['GatewayHealth']> = {}): Schemas['GatewayHealth'] => ({
  gateway: { instance: 'gateway-1', pinned_version: 'v1.2.3', live: true, reason: null, checked_at: time },
  profiles: [{ name: 'managed-default', canary_status: 'ok', canary_error: null, canary_checked_at: time }],
  drift: {
    checked_at: time,
    active_routes: 1,
    failed: [],
    configuration: { status: 'ok', differences: [], checked_at: time },
  },
  evidence: { dropped_logs: 0, checked_at: time },
  drain: { on: false, since: null, open_requests: 3, quiet: false },
  ...changed,
});

/** Lets GET /me answer that somebody is signed in. */
export function signedIn(changed: Partial<Schemas['Me']> = {}, csrf = 'csrf-of-me'): void {
  serve({
    'GET /admin/v1/me': () => ok(me(changed), csrf),
    'GET /admin/v1/auth/sessions': () => list([]),
    'GET /admin/v1/gateway/health': () => ok(gatewayHealth()),
  });
}

export const staffUser = (changed: Partial<Schemas['StaffUser']> = {}): Schemas['StaffUser'] => ({
  id: id('a', 2),
  email: 'second@example.test',
  role: 'support',
  status: 'active',
  totp_confirmed: true,
  last_login_at: null,
  created_at: time,
  updated_at: time,
  ...changed,
});

const wallet: Schemas['Wallet'] = {
  id: id('d'),
  org_id: id('b'),
  currency: 'BDT',
  balance_micros: 12_345_678_900,
  reserved_micros: 1_000_000,
  available_micros: 12_344_678_900,
  non_refundable_micros: 0,
  low_balance_threshold_micros: null,
  status: 'active',
  created_at: time,
  updated_at: time,
};

export const organization = (
  changed: Partial<Schemas['OrganizationDetail']> = {},
): Schemas['OrganizationDetail'] => ({
  id: id('b'),
  name: 'First customer',
  slug: 'p-abcdefgh',
  type: 'personal',
  status: 'active',
  country: null,
  billing_email: null,
  limits: { rpm_limit: null, tpm_limit: 5000, max_concurrent_requests: null, updated_by: null, updated_at: null },
  created_at: time,
  updated_at: time,
  members: [
    { user_id: id('c'), email: 'customer@example.test', display_name: 'First customer', role: 'owner', created_at: time },
  ],
  wallet,
  ...changed,
});

export const walletDetail = (changed: Partial<Schemas['WalletDetail']> = {}): Schemas['WalletDetail'] => ({
  ...wallet,
  open_holds_count: 1,
  open_holds_micros: 1_000_000,
  ...changed,
});

export const user = (changed: Partial<Schemas['UserDetail']> = {}): Schemas['UserDetail'] => ({
  id: id('c'),
  email: 'customer@example.test',
  email_verified_at: time,
  display_name: 'First customer',
  status: 'active',
  mfa_enabled: false,
  last_login_at: null,
  created_at: time,
  organizations: [
    { id: id('b'), name: 'First customer', slug: 'p-abcdefgh', type: 'personal', status: 'active', role: 'owner' },
  ],
  ...changed,
});

export const approval = (changed: Partial<Schemas['ApprovalDetail']> = {}): Schemas['ApprovalDetail'] => ({
  id: id('e'),
  kind: 'org_limit_change',
  subject_type: 'organization',
  subject_id: id('b'),
  payload: { rpm_limit: 600, tpm_limit: null, max_concurrent_requests: 40 },
  amount_micros: null,
  currency: null,
  reason: 'The customer grows.',
  status: 'pending',
  requested_by: id('a', 2),
  decided_by: null,
  decided_at: null,
  single_operator: false,
  created_at: time,
  ...changed,
});

export const auditRow = (changed: Partial<Schemas['AuditLog']> = {}): Schemas['AuditLog'] => ({
  id: id('f'),
  seq: 7,
  actor_type: 'staff',
  actor_id: id('a', 2),
  org_id: id('b'),
  action: 'organization.status_changed',
  target_type: 'organization',
  target_id: id('b'),
  ip: '192.0.2.1',
  user_agent: 'Test browser',
  before: { status: 'active' },
  after: { status: 'suspended', reason: 'Unpaid.' },
  prev_hash: '0'.repeat(64),
  row_hash: '1'.repeat(64),
  created_at: time,
  ...changed,
});

export const inferenceRequest = (
  changed: Partial<Schemas['InferenceRequest']> = {},
): Schemas['InferenceRequest'] => ({
  id: id('9'),
  org_id: id('b'),
  api_key_id: id('8'),
  attempt_id: id('7'),
  model: 'example/chat',
  model_id: id('6'),
  provider_model_id: id('5'),
  gateway_profile_id: id('4'),
  gateway_instance: 'gateway-1',
  served_provider: 'example-provider',
  served_model: 'example-model',
  endpoint: 'chat_completions',
  stream: true,
  billing_mode: 'managed',
  status: 'settled',
  outcome: 'success',
  http_status: 200,
  error_type: null,
  error_code: null,
  upstream_status: 200,
  upstream_retries: 0,
  fault_domain: null,
  termination_cause: null,
  settle_after: null,
  settle_attempts: 0,
  started_at: time,
  first_byte_at: time,
  completed_at: time,
  duration_ms: 1234,
  ttfb_ms: 321,
  input_tokens: 1100,
  output_tokens: 220,
  cached_read_tokens: 33,
  cached_write_tokens: 44,
  reasoning_tokens: 55,
  total_tokens: 1320,
  usage_source: 'provider_reported',
  estimated: false,
  estimation_detail: null,
  output_cap: 4096,
  hold_micros: 2_500_000,
  charge_micros: 1_230_001,
  overage_micros: 0,
  currency: 'BDT',
  list_price_usd: '0.0101',
  fx_rate: '121.5',
  provider_cost_usd: '0.0077',
  absorbed_cost_usd: null,
  provider_price_version_id: id('3'),
  model_price_version_id: id('2'),
  fx_rate_id: id('1'),
  ledger_transaction_id: id('0'),
  ...changed,
});

export const provider = (changed: Partial<Schemas['Provider']> = {}): Schemas['Provider'] => ({
  id: id('10'),
  slug: 'example-provider',
  display_name: 'Example provider',
  gateway_provider_name: 'example-gateway-name',
  kind: 'custom',
  status: 'active',
  created_at: time,
  updated_at: time,
  ...changed,
});

export const providerModel = (changed: Partial<Schemas['ProviderModel']> = {}): Schemas['ProviderModel'] => ({
  id: id('11'),
  provider_id: id('10'),
  provider_slug: 'example-provider',
  upstream_model_id: 'example-upstream',
  modality: 'chat',
  context_window: 128_000,
  max_output_tokens: 4096,
  default_output_cap: 1024,
  capabilities: { streaming: true, sampling: true },
  usage_reliability: 'verified',
  cap_verified: true,
  status: 'active',
  created_at: time,
  updated_at: time,
  ...changed,
});

export const modelRoute = (changed: Partial<Schemas['Route']> = {}): Schemas['Route'] => ({
  id: id('12'),
  model_id: id('13'),
  model_slug: 'example/chat',
  provider_model_id: id('11'),
  provider_slug: 'example-provider',
  upstream_model_id: 'example-upstream',
  gateway_profile_id: id('4'),
  gateway_profile: 'managed-default',
  status: 'active',
  last_probe_at: time,
  last_probe_status: 'passed',
  last_probe_error: null,
  unmet: [],
  probe: null,
  created_at: time,
  updated_at: time,
  ...changed,
});

export const modelPrice = (changed: Partial<Schemas['ModelPrice']> = {}): Schemas['ModelPrice'] => ({
  id: id('14'),
  model_id: id('13'),
  pricing_mode: 'fixed',
  markup_bps: null,
  input_usd_per_mtok: '2.5',
  output_usd_per_mtok: '10',
  cached_read_usd_per_mtok: '0.0000000001',
  cached_write_usd_per_mtok: null,
  per_request_usd: null,
  effective_from: time,
  effective_to: null,
  status: 'in_force',
  approval_request_id: id('e'),
  created_by: id('a', 2),
  ...changed,
});

export const providerPrice = (changed: Partial<Schemas['ProviderPrice']> = {}): Schemas['ProviderPrice'] => ({
  id: id('15'),
  provider_model_id: id('11'),
  input_usd_per_mtok: '1.25',
  output_usd_per_mtok: '5',
  cached_read_usd_per_mtok: null,
  cached_write_usd_per_mtok: null,
  per_request_usd: null,
  source: 'Example price page',
  effective_from: time,
  effective_to: null,
  status: 'in_force',
  approval_request_id: id('e'),
  created_by: id('a', 2),
  ...changed,
});

export const fxRate = (changed: Partial<Schemas['FxRate']> = {}): Schemas['FxRate'] => ({
  id: id('16'),
  base_currency: 'USD',
  quote_currency: 'BDT',
  mid_rate: '120',
  spread_bps: 250,
  rate: '123',
  source: 'Example bank',
  effective_from: time,
  effective_to: null,
  status: 'in_force',
  approval_request_id: id('e'),
  created_by: id('a', 2),
  ...changed,
});

export const model = (changed: Partial<Schemas['ModelDetail']> = {}): Schemas['ModelDetail'] => ({
  id: id('13'),
  slug: 'example/chat',
  display_name: 'Example chat',
  description: null,
  family: 'example',
  modality: 'chat',
  visibility: 'public',
  status: 'draft',
  created_at: time,
  updated_at: time,
  routes: [modelRoute()],
  price: modelPrice(),
  unmet: [],
  ...changed,
});

export const setting = (
  key: Schemas['SystemSettingKey'],
  value: Schemas['SystemSettingValue'],
  changed: Partial<Schemas['SystemSetting']> = {},
): Schemas['SystemSetting'] => ({
  key,
  value,
  raise_needs_approval: key === 'price_guard_rail_bps' || key === 'single_operator_daily_cap_micros',
  updated_by: null,
  updated_at: time,
  ...changed,
});

export const review = (changed: Partial<Schemas['PriceReview']> = {}): Schemas['PriceReview'] => ({
  replaces: {
    id: id('14'),
    effective_from: time,
    values: {
      pricing_mode: 'fixed',
      markup_bps: null,
      input_usd_per_mtok: '2.5',
      output_usd_per_mtok: '10',
      cached_read_usd_per_mtok: null,
      cached_write_usd_per_mtok: null,
      per_request_usd: null,
    },
  },
  change_bps: 400,
  beyond_guard_rail: false,
  reasons: [],
  obstacle: null,
  margin_bps: 5000,
  margin_model: 'example/chat',
  below_cost: false,
  other_routes: [],
  ...changed,
});

/** A pending request for another list price of a model. */
export const priceRequest = (changed: Partial<Schemas['ApprovalDetail']> = {}): Schemas['ApprovalDetail'] =>
  approval({
    kind: 'price_change',
    subject_type: 'model',
    subject_id: id('13'),
    payload: {
      new: { ...review().replaces?.values, input_usd_per_mtok: '2.6' },
      effective_from: null,
      replaces: review().replaces,
      withdraws: null,
    },
    reason: 'The provider charges more.',
    review: review(),
    ...changed,
  });

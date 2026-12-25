import { expect, onTestFinished, test, vi } from 'vitest';
import {
  approval, auditRow, buttons, callsOf, enter, id, inferenceRequest, links, list, ok, open, organization, page, press,
  problem, type Reply, serve, settle, signedIn, staffUser, submit, time, user, walletDetail,
} from './testing/console';

const limitsPath = `/admin/v1/orgs/${id('b')}/limits`;
const orgPath = `/admin/v1/orgs/${id('b')}`;
const approvalPath = `/admin/v1/approvals/${id('e')}`;

test('the menu has the areas of the role, and another address asks the API for nothing', async () => {
  signedIn({ role: 'catalog', permissions: ['orgs.view', 'users.view', 'approvals.view', 'requests.view'] });
  await open('#/wallets');
  expect(links()).toEqual([
    'Organizations', 'Users', 'Requests', 'Approvals', 'owner@example.test (catalog)',
  ]);
  expect(page()).toContain('Your role does not include this area.');
  expect(callsOf().map((c) => c.path)).toEqual(['/admin/v1/me']);

  await open('#/constructor');
  expect(page()).toContain('There is no such page.');
});

test('a list appends pages with the same filters and says when it is complete', async () => {
  signedIn();
  serve({
    'GET /admin/v1/orgs': ({ query }) =>
      query.cursor === 'second'
        ? list([organization({ id: id('b', 2), name: 'Older customer' })])
        : list([organization()], 'second'),
  });
  await open('#/orgs?status=active&limit=9');
  await press('Show more');
  expect(callsOf('GET /admin/v1/orgs').map((c) => c.query)).toEqual([
    { status: 'active' },
    { status: 'active', cursor: 'second' },
  ]);
  expect(page()).toContain('First customer');
  expect(page()).toContain('Older customer');
  expect(page()).toContain('2 shown, these are all.');
  expect(buttons()).not.toContain('Show more');
});

test('a late answer to an older search does not replace the newer one', async () => {
  const waiting: ((reply: Reply) => void)[] = [];
  signedIn();
  serve({ 'GET /admin/v1/orgs': () => new Promise((resolve) => waiting.push(resolve)) });
  await open('#/orgs');
  await enter({ Status: 'suspended' });
  await submit('Apply');
  waiting[1]?.(list([organization({ name: 'The newer answer' })]));
  await settle();
  waiting[0]?.(list([organization({ name: 'The older answer' })]));
  await settle();
  expect(page()).toContain('The newer answer');
  expect(page()).not.toContain('The older answer');
});

test('filters are a part of the address, except for personal data', async () => {
  signedIn();
  serve({ 'GET /admin/v1/orgs': () => list([]), 'GET /admin/v1/users': () => list([user()]) });
  await open('#/orgs');
  await enter({ Status: 'suspended', 'Part of the name or slug': 'Customer' });
  await submit('Apply');
  expect(callsOf('GET /admin/v1/orgs').at(-1)?.query).toEqual({ status: 'suspended', q: 'Customer' });
  expect(window.location.hash).toBe('#/orgs?status=suspended');

  await open('#/users');
  expect(callsOf('GET /admin/v1/users')).toHaveLength(0); // reading it is audited
  await enter({ 'Whole email address': 'customer@example.test' });
  await submit('Search');
  expect(callsOf('GET /admin/v1/users')[0]?.query).toEqual({ email: 'customer@example.test' });
  expect(window.location.hash).toBe('#/users');
});

test('the back button restores the filters', async () => {
  signedIn();
  serve({ 'GET /admin/v1/orgs': () => list([]) });
  await open('#/orgs?status=active');
  await enter({ Status: 'closed' });
  await submit('Apply');
  expect(window.location.hash).toBe('#/orgs?status=closed');
  // happy-dom has no history; the browser changes the address and reports it like this.
  window.location.hash = '#/orgs?status=active';
  await settle();
  expect(callsOf('GET /admin/v1/orgs').map((c) => c.query.status)).toEqual(['active', 'closed', 'active']);
});

test('times of a filter are UTC, whatever the zone of the browser is', async () => {
  vi.stubEnv('TZ', 'Asia/Dhaka');
  onTestFinished(() => {
    vi.unstubAllEnvs();
  });
  expect(new Date().getTimezoneOffset()).toBe(-360);
  signedIn();
  serve({ 'GET /admin/v1/audit-logs': () => list([auditRow()]) });
  await open('#/audit-logs?from=2026-01-02T03:04&to=nonsense');
  expect(callsOf('GET /admin/v1/audit-logs')[0]?.query).toEqual({
    from: '2026-01-02T03:04:00.000Z',
    to: 'nonsense', // the API refuses it
  });
  expect(page()).toContain('2026-01-02 03:04:05 UTC');
  expect(page()).toContain('"reason": "Unpaid."');
  expect(page()).toContain('0'.repeat(64));
});

test('the errors of single fields are shown', async () => {
  signedIn();
  serve({
    'GET /admin/v1/requests': () =>
      problem(422, 'validation_failed', { errors: [{ field: 'org_id', message: 'Must be a UUID.' }] }),
  });
  await open('#/requests?org_id=x');
  expect(page()).toContain('org_id Must be a UUID.');
  expect(page()).toContain('Request id: 00000000-0000-7000-8000-0000000000ff');
});

test('text of a customer is text, not markup', async () => {
  signedIn();
  serve({ 'GET /admin/v1/orgs': () => list([organization({ name: '<img src=x onerror=alert(1)>' })]) });
  await open('#/orgs');
  expect(page()).toContain('<img src=x onerror=alert(1)>');
  expect(document.querySelector('img')).toBeNull();
});

test('the first password of a new staff user is shown once', async () => {
  signedIn();
  serve({
    'GET /admin/v1/staff': () => list([staffUser()]),
    'POST /admin/v1/staff': () => ({ status: 201, body: { ...staffUser(), initial_password: 'dev-only-initial' } }),
  });
  await open('#/staff');
  await enter({ 'Email address': 'second@example.test' });
  await submit('Create the account');
  expect(callsOf('POST /admin/v1/staff')[0]?.body).toEqual({ email: 'second@example.test', role: 'readonly' });
  expect(page()).toContain('dev-only-initial');
  await press('I have stored it');
  expect(page()).not.toContain('dev-only-initial');
});

test('one intention has one key: the same after a lost answer, another one for another account', async () => {
  const answers = [
    () => Promise.reject(new TypeError('connection lost')),
    () => problem(409, 'conflict'),
    () => problem(409, 'idempotency_replay', { resource_type: 'staff_user', resource_id: id('a', 2) }),
    () => ({ status: 201, body: { ...staffUser(), initial_password: 'dev-only-initial' } }),
  ];
  signedIn();
  serve({
    'GET /admin/v1/staff': () => list([]),
    'POST /admin/v1/staff': () => answers.shift()?.() ?? problem(500, 'internal_error'),
  });
  await open('#/staff');
  await enter({ 'Email address': 'first@example.test' });
  await submit('Create the account');
  await submit('Create the account');
  await enter({ 'Email address': 'second@example.test' });
  await submit('Create the account');
  expect(page()).toContain('the answer with its first password was lost');
  await enter({ 'Email address': 'second@example.test' });
  await submit('Create the account');

  const keys = callsOf('POST /admin/v1/staff').map((c) => c.headers.get('idempotency-key'));
  expect(keys[1]).toBe(keys[0]);
  expect(keys[2]).not.toBe(keys[1]);
  expect(keys[3]).not.toBe(keys[2]); // the intention before was carried out
});

test('a change of a staff user sends the changed fields only', async () => {
  signedIn();
  serve({
    [`GET /admin/v1/staff/${id('a', 2)}`]: () => ok(staffUser()),
    [`PATCH /admin/v1/staff/${id('a', 2)}`]: () => ok(staffUser({ status: 'disabled' })),
  });
  await open(`#/staff/${id('a', 2)}`);
  await submit('Save the changes');
  expect(page()).toContain('There is nothing to change.');
  await enter({ Status: 'disabled' });
  await submit('Save the changes');
  expect(callsOf(`PATCH /admin/v1/staff/${id('a', 2)}`).map((c) => c.body)).toEqual([{ status: 'disabled' }]);
  expect(page()).toContain('The account is changed');
});

test('an organization is suspended with a reason', async () => {
  signedIn();
  serve({
    [`GET ${orgPath}`]: () => ok(organization()),
    [`PUT ${orgPath}/status`]: () => {
      const changed: Partial<ReturnType<typeof organization>> = organization({ status: 'suspended' });
      delete changed.members;
      delete changed.wallet;
      return ok(changed);
    },
  });
  await open(`#/orgs/${id('b')}`);
  expect(page()).toContain('Balance 12,345.6789 BDT');
  await enter({ 'Reason for the status': 'Unpaid.' });
  await submit('Suspend the organization');
  expect(callsOf(`PUT ${orgPath}/status`)[0]?.body).toEqual({ status: 'suspended', reason: 'Unpaid.' });
  expect(buttons()).toContain('Reactivate the organization');
  expect(page()).toContain('customer@example.test'); // the answer has no members; they stay
});

test('other limits are requested, and an empty field is the platform default', async () => {
  signedIn();
  serve({ [`GET ${orgPath}`]: () => ok(organization()), [`PUT ${limitsPath}`]: () => ({ status: 202, body: approval() }) });
  await open(`#/orgs/${id('b')}`);
  await enter({ 'Requests per minute': '600', 'Tokens per minute': '', 'Reason for the limits': 'Grows.' });
  await submit('Request the limits');
  const [call] = callsOf(`PUT ${limitsPath}`);
  expect(call?.body).toEqual({ rpm_limit: 600, tpm_limit: null, max_concurrent_requests: null, reason: 'Grows.' });
  expect(call?.headers.get('idempotency-key')).not.toBeNull();
  expect(page()).toContain('The approval request was created.');
});

test('a role that may only look gets no form, and no wallet that the API withheld', async () => {
  signedIn({ role: 'catalog', permissions: ['orgs.view', 'users.view'] });
  serve({
    [`GET ${orgPath}`]: () => ok(organization({ wallet: null })),
    [`GET /admin/v1/users/${id('c')}`]: () => ok(user()),
  });
  await open(`#/orgs/${id('b')}`);
  expect(page()).toContain('Your role does not include wallets.');
  expect(buttons()).toEqual(['Sign out']);
  await press('customer@example.test');
  expect(page()).toContain('Second factor no');
  expect(buttons()).toEqual(['Sign out']);
});

test('a user is suspended with a reason', async () => {
  signedIn();
  serve({
    [`GET /admin/v1/users/${id('c')}`]: () => ok(user()),
    [`PUT /admin/v1/users/${id('c')}/status`]: () => problem(409, 'conflict', { detail: 'The user is deleted.' }),
  });
  await open(`#/users/${id('c')}`);
  await enter({ 'Reason for the status': 'Abuse.' });
  await submit('Suspend the user');
  expect(callsOf(`PUT /admin/v1/users/${id('c')}/status`)[0]?.body).toEqual({ status: 'suspended', reason: 'Abuse.' });
  expect(page()).toContain('The user is deleted.');
});

test('a wallet shows its ledger and warns when the holds do not add up', async () => {
  signedIn();
  serve({
    [`GET /admin/v1/wallets/${id('d')}`]: () => ok(walletDetail({ open_holds_micros: 2_000_000 })),
    [`GET /admin/v1/wallets/${id('d')}/ledger`]: () =>
      list([
        {
          id: id('f', 2),
          transaction_id: id('f', 3),
          type: 'usage_capture',
          direction: 'debit',
          amount_micros: 1_230_001,
          currency: 'BDT',
          wallet_balance_after_micros: -500_000,
          idempotency_key: 'usage:1',
          reference_type: 'inference_request',
          reference_id: id('9'),
          reverses_transaction_id: null,
          approval_request_id: null,
          created_by: null,
          posted_at: time,
        },
      ]),
  });
  await open(`#/wallets/${id('d')}`);
  expect(page()).toContain('do not add up');
  expect(page()).toContain('-1.230001 BDT');
  expect(page()).toContain('-0.50 BDT');
  expect(document.querySelector(`a[href="#/requests/${id('9')}"]`)).not.toBeNull();
});

test('a request is found by its id, with every field of the answer', async () => {
  const request = inferenceRequest({ estimation_detail: { reason: 'dev-only' }, error_code: 'some_code' });
  signedIn();
  serve({
    'GET /admin/v1/requests': () => list([]),
    [`GET /admin/v1/requests/${id('9')}`]: () => ok(request),
  });
  await open('#/requests');
  await enter({ 'Request id': id('9') });
  await submit('Open the request');
  const text = page();
  for (const shown of [
    ...Object.values(request).filter((v) => typeof v === 'string' && v !== time),
    '1,100', '220', '33', '44', '55', '1,320', '4,096', '1,234 ms', '321 ms', '2.50 BDT', '1.230001 BDT',
  ]) {
    expect(text).toContain(String(shown));
  }
});

test('a request that was refused early has an explanation', async () => {
  signedIn();
  serve({ [`GET /admin/v1/requests/${id('9')}`]: () => problem(404, 'not_found') });
  await open(`#/requests/${id('9')}`);
  expect(page()).toContain('refused before money was held');
});

test('the request of somebody else can be approved or rejected, next to what applies now', async () => {
  signedIn();
  serve({
    [`GET ${approvalPath}`]: () => ok(approval()),
    [`GET ${limitsPath}`]: () => ok(organization().limits),
    [`POST ${approvalPath}/approve`]: () => problem(403, 'self_approval_not_allowed'),
    [`POST ${approvalPath}/reject`]: () => ok(approval({ status: 'rejected', decided_by: id('a'), decided_at: time })),
  });
  await open(`#/approvals/${id('e')}`);
  expect(page()).toContain('Requests per minute platform default 600');
  expect(page()).toContain('Tokens per minute 5,000 platform default');
  expect(buttons()).toEqual(['Sign out', 'Approve and apply the change', 'Reject the request']);

  await submit('Approve and apply the change');
  expect(callsOf(`POST ${approvalPath}/approve`)[0]?.body).toEqual({});
  expect(page()).toContain('Title of self_approval_not_allowed.');

  await enter({ Reason: 'Too much.' });
  await submit('Reject the request');
  expect(callsOf(`POST ${approvalPath}/reject`)[0]?.body).toEqual({ reason: 'Too much.' });
  expect(page()).toContain('Status rejected');
  expect(buttons()).toEqual(['Sign out']);
});

test('the own request can be cancelled, not rejected', async () => {
  signedIn();
  serve({
    [`GET ${approvalPath}`]: () => ok(approval({ requested_by: id('a') })),
    [`GET ${limitsPath}`]: () => ok(organization().limits),
    [`POST ${approvalPath}/cancel`]: () => ok(approval({ requested_by: id('a'), status: 'cancelled' })),
  });
  await open(`#/approvals/${id('e')}`);
  expect(page()).toContain('This is your own request.');
  expect(buttons()).toEqual(['Sign out', 'Approve and apply the change', 'Cancel your request']);
  await submit('Cancel your request');
  expect(page()).toContain('Status cancelled');
  expect(buttons()).toEqual(['Sign out']);
});

test('another kind of request is shown and cannot be decided here', async () => {
  signedIn();
  serve({
    [`GET ${approvalPath}`]: () => ok(approval({ kind: 'manual_topup', subject_type: 'wallet', payload: { price: '1.5' } })),
  });
  await open(`#/approvals/${id('e')}`);
  expect(page()).toContain('"price": "1.5"');
  expect(buttons()).toEqual(['Sign out']);
});

test('the list of approvals has a link to the daily review', async () => {
  signedIn();
  serve({ 'GET /admin/v1/approvals': () => list([approval({ requested_by: id('a'), single_operator: true })]) });
  await open('#/approvals');
  expect(page()).toContain('org_limit_change');
  await press('Requested and approved by one person');
  expect(callsOf('GET /admin/v1/approvals').at(-1)?.query).toEqual({ single_operator: 'true' });
});

import { expect, test } from 'vitest';
import {
  approval, button, buttons, callsOf, enter, field, focused, fxRate, id, later, list, model, modelPrice, modelRoute, ok, open, page, press, priceRequest,
  problem, providerModel, providerPrice, type Reply, review, serve, setting, settle, signedIn, submit, time,
} from './testing/console';

const approvalPath = `/admin/v1/approvals/${id('e')}`;
const accepted = () => ({ status: 202, body: priceRequest() });
const far = '2999-01-01T00:00:00Z';

function servePrices(changed: Parameters<typeof serve>[0] = {}) {
  signedIn();
  serve({
    'GET /admin/v1/provider-models': () => list([providerModel()]),
    'GET /admin/v1/models': () => list([model()]),
    'GET /admin/v1/routes': () => list([modelRoute()]),
    'GET /admin/v1/provider-prices': () => list([providerPrice()]),
    'GET /admin/v1/model-prices': () => list([modelPrice()]),
    'GET /admin/v1/fx-rates': () => list([fxRate()]),
    'GET /admin/v1/system-settings/fx_max_age': () => ok(setting('fx_max_age', 168)),
    'POST /admin/v1/provider-prices': accepted,
    'POST /admin/v1/model-prices': accepted,
    'POST /admin/v1/fx-rates': accepted,
    ...changed,
  });
}

const amountFields = {
  'Input, USD per million tokens': '0.1000000001',
  'Output, USD per million tokens': ' 9007199254.7409931234 ',
};

test('a provider price is requested as text, digit by digit', async () => {
  servePrices();
  await open(`#/provider-prices?provider_model_id=${id('11')}`);
  expect(page()).toContain('example-provider example-upstream');
  await enter({
    ...amountFields,
    Source: 'Example price page',
    'Begins (UTC, optional)': '2026-03-04T05:06',
    'Reason for the request': 'New prices.',
  });
  await submit('Request the change');
  const [call] = callsOf('POST /admin/v1/provider-prices');
  expect(call?.body).toEqual({
    provider_model_id: id('11'),
    input_usd_per_mtok: '0.1000000001',
    output_usd_per_mtok: '9007199254.7409931234',
    cached_read_usd_per_mtok: null,
    cached_write_usd_per_mtok: null,
    per_request_usd: null,
    source: 'Example price page',
    effective_from: '2026-03-04T05:06:00.000Z',
    reason: 'New prices.',
  });
  expect(call?.headers.get('idempotency-key')).not.toBeNull();
  expect(document.querySelector(`a[href="#/approvals/${id('e')}"]`)).not.toBeNull();
  expect(page()).toContain('The approval request was created.');
});

test('a repetition after a lost answer has the same key, another price has a new one', async () => {
  const answers: (() => Reply | Promise<Reply>)[] = [
    () => Promise.reject(new TypeError('connection lost')),
    () => problem(409, 'idempotency_in_progress'),
    accepted,
    accepted,
  ];
  servePrices({ 'POST /admin/v1/provider-prices': () => answers.shift()?.() ?? problem(500, 'internal_error') });
  await open(`#/provider-prices?provider_model_id=${id('11')}`);
  await enter({ ...amountFields, Source: 'Example price page', 'Reason for the request': 'New prices.' });
  await submit('Request the change');
  await submit('Request the change');
  await enter({ 'Input, USD per million tokens': '0.2' });
  await submit('Request the change');
  await enter({ 'Reason for the request': 'New prices.' });
  await submit('Request the change');
  const keys = callsOf('POST /admin/v1/provider-prices').map((c) => c.headers.get('idempotency-key'));
  expect(keys).toHaveLength(4);
  expect(keys[1]).toBe(keys[0]);
  expect(new Set(keys).size).toBe(3);
});

test('a list price: only the fields of the mode are sent', async () => {
  servePrices();
  await open(`#/model-prices?model_id=${id('13')}`);
  await enter({ 'Pricing mode': 'fixed', 'Reason for the request': 'First.' });
  await enter(amountFields);
  await submit('Request the change');
  await enter({ 'Pricing mode': 'cost_plus', 'Reason for the request': 'Second.' });
  await enter({ 'On top of the provider price, in hundredths of a percent': '1250' });
  expect(page()).toContain('That is 12.5 %.');
  await submit('Request the change');
  expect(callsOf('POST /admin/v1/model-prices').map((c) => c.body)).toEqual([
    {
      model_id: id('13'),
      pricing_mode: 'fixed',
      input_usd_per_mtok: '0.1000000001',
      output_usd_per_mtok: '9007199254.7409931234',
      cached_read_usd_per_mtok: null,
      cached_write_usd_per_mtok: null,
      per_request_usd: null,
      effective_from: null,
      reason: 'First.',
    },
    { model_id: id('13'), pricing_mode: 'cost_plus', markup_bps: 1250, effective_from: null, reason: 'Second.' },
  ]);
});

test('an empty mark-up or spread is never sent as 0', async () => {
  servePrices();
  await open(`#/model-prices?model_id=${id('13')}`);
  await enter({ 'Pricing mode': 'cost_plus', 'Reason for the request': 'x' });
  await submit('Request the change');
  expect(callsOf('POST /admin/v1/model-prices')[0]?.body).toMatchObject({ markup_bps: '' }); // a 422
  await open('#/fx-rates');
  await submit('Request the change');
  expect(callsOf('POST /admin/v1/fx-rates')[0]?.body).toMatchObject({ spread_bps: '' });
});

test('the values in force can be taken over, to confirm an unchanged price for a new route', async () => {
  servePrices();
  await open(`#/model-prices?model_id=${id('13')}`);
  await press('Fill in the values in force');
  expect(field('Pricing mode').value).toBe('fixed');
  await enter({ 'Reason for the request': 'A new route.' });
  await submit('Request the change');
  expect(callsOf('POST /admin/v1/model-prices')[0]?.body).toMatchObject({
    input_usd_per_mtok: '2.5', output_usd_per_mtok: '10', cached_read_usd_per_mtok: '0.0000000001',
  });
  expect(page()).toContain('0.0000000001');
});

test('the form says that the route comes before the price, and that a plan is replaced', async () => {
  servePrices({
    'GET /admin/v1/routes': () => list([]),
    'GET /admin/v1/model-prices': () => list([modelPrice({ status: 'planned', effective_from: far })]),
  });
  await open('#/model-prices');
  expect(page()).not.toContain('This model has no route.');
  await enter({ Model: id('13') });
  expect(callsOf('GET /admin/v1/routes')[0]?.query).toEqual({ model_id: id('13'), limit: '1' });
  expect(page()).toContain('This model has no route. Make the route first');
  expect(page()).toContain('No price is in force. The first one needs a second person.');
  expect(page()).toContain('A version is planned for 2999-01-01 00:00:00 UTC. The new one takes its place');
});

test('a late answer about another model does not replace that of the chosen one', async () => {
  const waiting: Record<string, (reply: Reply) => void> = {};
  servePrices({
    'GET /admin/v1/models': () => list([model(), model({ id: id('13', 2), slug: 'example/second' })]),
    'GET /admin/v1/routes': ({ query }) => list(query.model_id === id('13') ? [] : [modelRoute()]),
    'GET /admin/v1/model-prices': ({ query }) =>
      query.model_id === undefined
        ? list([])
        : new Promise((resolve) => {
            waiting[query.model_id ?? ''] = resolve;
          }),
  });
  await open('#/model-prices');
  await enter({ Model: id('13') });
  await enter({ Model: id('13', 2) });
  waiting[id('13', 2)]?.(list([modelPrice()]));
  await settle();
  waiting[id('13')]?.(list([]));
  await settle();
  expect(page()).not.toContain('This model has no route.');
  expect(buttons()).toContain('Fill in the values in force');
});

test.each([
  ['provider-prices', providerPrice, '15'],
  ['model-prices', modelPrice, '14'],
  ['fx-rates', fxRate, '16'],
] as const)('a planned version of #/%s is withdrawn with a reason, until a minute before', async (address, version, kind) => {
  const planned = { id: id(kind, 2), status: 'planned', effective_from: far, effective_to: null } as const;
  let rows = [version(planned), version({ effective_to: far })];
  const path = `/admin/v1/${address}/${id(kind, 2)}/withdraw`;
  servePrices({
    [`GET /admin/v1/${address}`]: () => list(rows),
    [`POST ${path}`]: () => {
      rows = [version({ ...planned, status: 'withdrawn', effective_to: far }), version()];
      return ok(rows[0]);
    },
  });
  await open(`#/${address}`);
  expect(page()).toContain('can be withdrawn until 2998-12-31 23:59:00 UTC');
  await press('Withdraw');
  expect(callsOf(`POST ${path}`)).toHaveLength(0);
  await enter({ 'Reason for the withdrawal': 'A slipped point.' });
  await submit('Withdraw the plan');
  const [call] = callsOf(`POST ${path}`);
  expect(call?.body).toEqual({ reason: 'A slipped point.' });
  expect(call?.headers.get('idempotency-key')).not.toBeNull();
  expect(page()).toContain('withdrawn');
  expect(page()).toContain('never began');
  expect(buttons()).not.toContain('Withdraw');
  expect(buttons()).not.toContain('Withdraw the plan');
});

test('a plan that begins within a minute cannot be withdrawn, by the clock of the server', async () => {
  const soon = new Date(Date.now() + 3_600_000 + 50_000).toISOString();
  servePrices({ 'GET /admin/v1/fx-rates': () => list([fxRate({ status: 'planned', effective_from: soon })]) });
  await open('#/fx-rates');
  expect(buttons()).toContain('Withdraw');
  // The computer of this person is an hour slow.
  servePrices({
    'GET /admin/v1/fx-rates': () => ({
      ...list([fxRate({ status: 'planned', effective_from: soon })]),
      headers: { date: new Date(Date.now() + 3_600_000).toUTCString() },
    }),
  });
  await open('#/fx-rates');
  expect(page()).toContain('begins too soon to be withdrawn');
  expect(buttons()).not.toContain('Withdraw');
});

test('the refusal of a withdrawal is shown and the plan can be kept', async () => {
  servePrices({
    'GET /admin/v1/fx-rates': () => list([fxRate({ status: 'planned', effective_from: far })]),
    [`POST /admin/v1/fx-rates/${id('16')}/withdraw`]: () => problem(409, 'conflict', { detail: 'It begins in less than a minute.' }),
  });
  await open('#/fx-rates');
  await press('Withdraw');
  await submit('Withdraw the plan');
  expect(page()).toContain('It begins in less than a minute.');
  await press('Keep the plan');
  expect(buttons()).not.toContain('Withdraw the plan');
});

const hoursAgo = (hours: number) => new Date(Date.now() - hours * 3_600_000 - 1000).toISOString();

test.each([
  [167, false],
  [168, true],
])('a rate of %s hours is too old: %s', async (hours, tooOld) => {
  servePrices({ 'GET /admin/v1/fx-rates': () => list([fxRate({ effective_from: hoursAgo(hours) })]) });
  await open('#/fx-rates');
  expect(page()).toContain(`This rate is ${hours === 168 ? '7 days' : '6 days 23 hours'} old.`);
  expect(page()).toContain('refused when it is older than 7 days');
  expect(page().includes('The rate is too old.')).toBe(tooOld);
});

test('without a rate in force, and for a role without the settings', async () => {
  servePrices({ 'GET /admin/v1/fx-rates': () => list([]) });
  await open('#/fx-rates');
  expect(page()).toContain('No rate is in force. Requests of customers are refused with 503');

  signedIn({ role: 'finance', permissions: ['prices.view'] });
  serve({ 'GET /admin/v1/fx-rates': () => list([fxRate()]) });
  const before = callsOf('GET /admin/v1/system-settings/fx_max_age').length;
  await open('#/fx-rates');
  expect(page()).toContain('older than the setting fx_max_age');
  expect(callsOf('GET /admin/v1/system-settings/fx_max_age')).toHaveLength(before);
});

test('an exchange rate is requested for the one pair', async () => {
  servePrices();
  await open('#/fx-rates');
  await enter({
    'Market rate, BDT for 1 USD': '121.1234567891', 'Spread, in hundredths of a percent': '0', Source: 'Example bank',
    'Reason for the request': 'Daily.',
  });
  await submit('Request the change');
  expect(callsOf('POST /admin/v1/fx-rates')[0]?.body).toEqual({
    base_currency: 'USD', quote_currency: 'BDT', mid_rate: '121.1234567891', spread_bps: 0, source: 'Example bank',
    effective_from: null, reason: 'Daily.',
  });
});

/** Opens a pending request for a list price. */
async function openRequest(changed: Parameters<typeof priceRequest>[0] = {}) {
  signedIn();
  serve({
    [`GET ${approvalPath}`]: () => ok(priceRequest(changed)),
    [`GET /admin/v1/models/${id('13')}`]: () => ok(model()),
  });
  await open(`#/approvals/${id('e')}`);
}

test('the approver sees now, requested, change and margin', async () => {
  await openRequest();
  const text = page();
  expect(text).toContain('Concerns (model) example/chat');
  expect(text).toContain('Input 2.5 USD per million tokens 2.6 USD per million tokens (changed)');
  expect(text).toContain('Output 10 USD per million tokens 10 USD per million tokens');
  expect(text).toContain('The new one begins with the approval');
  expect(text).toContain('Largest change of a value 4 %');
  expect(text).toContain('In USD, for a million tokens where nothing else is said');
  expect(text).toContain('Lowest margin of the active routes 50 % (example/chat)');
  expect(text).not.toContain('Needs a second person.');
  expect(text).not.toContain('Below cost.');
  expect(text).not.toContain('It cannot be applied now.');
});

test('what the review finds is said in words', async () => {
  await openRequest({
    payload: {
      ...priceRequest().payload,
      effective_from: '2026-03-01T00:00:00Z',
      withdraws: { id: id('14', 3), effective_from: '2026-02-01T00:00:00Z', values: {} },
    },
    review: review({
      change_bps: null,
      beyond_guard_rail: true,
      reasons: ['drift_above_guard_rail', 'below_cost'],
      obstacle: 'The price was changed after this request was made.',
      margin_bps: -1,
      below_cost: true,
      other_routes: [
        {
          id: id('12', 2), model_slug: 'example/chat', below_cost: true, provider_model_id: id('11', 2), provider_slug: 'other-provider', upstream_model_id: 'other-upstream', price_confirmed: false,
          list_price: {
            input_usd_per_mtok: '1.23456789012345', output_usd_per_mtok: '2', cached_read_usd_per_mtok: null,
            cached_write_usd_per_mtok: null, per_request_usd: null,
          },
          margin_bps: -2000,
        },
        {
          id: id('12', 3), model_slug: 'example/chat', below_cost: false, provider_model_id: id('11', 3), provider_slug: 'third-provider', upstream_model_id: 'x', price_confirmed: true,
          list_price: null, margin_bps: null,
        },
      ],
    }),
  });
  const text = page();
  for (const said of [
    'The new one begins 2026-03-01 00:00:00 UTC.',
    'It takes the place of the version that is planned for 2026-02-01 00:00:00 UTC.',
    'It cannot be applied now. The price was changed after this request was made.',
    'Needs a second person.',
    'the small steps add up',
    'The margin of a model becomes negative',
    'Below cost. Customers would pay less than the provider charges.',
    'has no percentage',
    '-0.01 %',
    'The approval of a second person confirms the price for them as well',
    'Model Route to Input, USD per million tokens Output, USD per million tokens',
    'Each request, USD Margin',
    'example/chat other-provider other-upstream 1.23456789012345 2 — — — -20 % Below cost Price not confirmed',
    'example/chat third-provider x — — — — — not known',
  ]) {
    expect(text).toContain(said);
  }
  expect(buttons()).toContain('Approve and apply the change'); // somebody else asked
});

test('the requester is told that a second person has to decide', async () => {
  await openRequest({ requested_by: id('a'), review: review({ beyond_guard_rail: true, reasons: ['first_version'], replaces: null }) });
  expect(page()).toContain('This is your own request, and it needs a second person.');
  expect(page()).toContain('There is no version before.');
  expect(buttons()).toEqual(['Sign out', 'Cancel your request']);

  await openRequest({ requested_by: id('a') });
  expect(buttons()).toEqual(['Sign out', 'Approve and apply the change', 'Cancel your request']);
});

test('the refusal beyond the guard rail leaves the request pending', async () => {
  await openRequest({ requested_by: id('a') });
  serve({ [`POST ${approvalPath}/approve`]: () => problem(403, 'guard_rail_exceeded') });
  await submit('Approve and apply the change');
  expect(page()).toContain('Title of guard_rail_exceeded.');
  expect(page()).toContain('Status pending');
  expect(buttons()).toContain('Cancel your request');
});

test('a decided request is compared with what applied when it was made', async () => {
  const decided = priceRequest({ status: 'approved', decided_by: id('a'), decided_at: time });
  delete decided.review;
  signedIn();
  serve({
    [`GET ${approvalPath}`]: () => ok(decided),
    [`GET /admin/v1/models/${id('13')}`]: () => problem(404, 'not_found'),
  });
  await open(`#/approvals/${id('e')}`);
  expect(page()).toContain('Value Before Requested');
  expect(page()).toContain('Input 2.5 USD per million tokens 2.6 USD per million tokens (changed)');
  expect(page()).not.toContain('Review');
  expect(page()).toContain(id('13')); // the name could not be read
  expect(buttons()).toEqual(['Sign out']);
});

test('a rate has its own values, and one that this page does not know is shown as it is', async () => {
  await openRequest({
    kind: 'fx_change',
    subject_type: 'fx_rate',
    subject_id: null,
    payload: {
      new: { base_currency: 'USD', quote_currency: 'BDT', mid_rate: '121', spread_bps: 250, rate: '124.0250000000', source: 'Example bank', extra: { a: 1 } },
      effective_from: null, replaces: null, withdraws: null,
    },
    review: review({ replaces: null, margin_bps: null, margin_model: null }),
  });
  expect(page()).toContain('Concerns (fx_rate) the exchange rate');
  expect(page()).toContain('Values of the exchange rate Value');
  expect(page()).not.toContain('million tokens');
  expect(page()).toContain('Market rate — 121 BDT for 1 USD (changed)');
  expect(page()).toContain('Rate for customers — 124.025 BDT for 1 USD (changed)');
  expect(page()).toContain('Spread — 2.5 % (changed)');
  expect(page()).toContain('extra — {"a":1} (changed)');
  expect(page()).toContain('not known: no route is active, or a price or the rate is missing');
});

test('a rate names the stopped routes that lose because of it', async () => {
  await openRequest({
    kind: 'fx_change', subject_type: 'fx_rate', subject_id: null,
    review: review({
      below_cost: true,
      other_routes: [{
        id: id('12', 2), model_slug: 'example/stopped', provider_model_id: id('11'), provider_slug: 'p', upstream_model_id: 'u',
        list_price: null, margin_bps: -300, below_cost: true, price_confirmed: false,
      }],
    }),
  });
  const text = page();
  expect(text).toContain('With this change they would sell below cost, or further below it.');
  expect(text).toContain('example/stopped p u — — — — — -3 % Below cost');
  expect(text).not.toContain('Price not confirmed');
  expect(text).not.toContain('confirms the price');
});

test('an amount that is free for customers and not at the provider has no margin, which is not "unknown"', async () => {
  await openRequest({ review: review({ margin_bps: null, below_cost: true }) });
  expect(page()).toContain(
    'Lowest margin of the active routes none: an amount is free for customers, and the provider charges for it (example/chat)',
  );
});

test('a provider price below which only a stopped route would sell: the approval confirms nothing for it', async () => {
  await openRequest({
    subject_type: 'provider_model',
    subject_id: null,
    review: review({
      margin_bps: null, margin_model: null, below_cost: true,
      other_routes: [{
        id: id('12', 2), model_slug: 'example/stopped', provider_model_id: id('11'), provider_slug: 'p', upstream_model_id: 'u',
        list_price: null, margin_bps: null, below_cost: true, price_confirmed: false,
      }],
    }),
  });
  const text = page();
  expect(text).toContain('Below cost. Customers would pay less than the provider charges. This can also be about a route that is not active');
  expect(text).toContain('not known: no route is active');
  expect(text).toContain('One that would sell below cost starts only after two people approved the list price again.');
  expect(text).not.toContain('confirms the price');
  expect(text).toContain('example/stopped p u — — — — — none Below cost');
});

test.each([
  ['approval_not_pending', { status: 'rejected' as const }, false],
  ['approval_precondition_failed', { review: review({ obstacle: 'A newer version is in force.' }) }, true],
])('after %s the request is read again, and the message stays beside it', async (code, changed, offered) => {
  await openRequest();
  serve({
    [`GET ${approvalPath}`]: () => ok(priceRequest(changed)),
    [`POST ${approvalPath}/approve`]: () => problem(409, code),
  });
  await submit('Approve and apply the change');
  expect(page()).toContain(`Title of ${code}`);
  expect(page()).toContain(offered ? 'A newer version is in force.' : 'Status rejected');
  expect(buttons().includes('Approve and apply the change')).toBe(offered);
});

test('an approval whose answer was lost is shown as approved', async () => {
  await openRequest();
  serve({
    [`GET ${approvalPath}`]: () => ok(priceRequest({ status: 'approved', decided_by: id('a') })),
    [`POST ${approvalPath}/approve`]: () => Promise.reject(new TypeError('connection lost')),
  });
  await submit('Approve and apply the change');
  expect(page()).toContain('The API gave no usable answer.');
  expect(page()).toContain('Status approved');
  expect(buttons()).toEqual(['Sign out']);
});

test('the refusal stays when the request turns out to need a second person', async () => {
  await openRequest({ requested_by: id('a') });
  serve({
    [`GET ${approvalPath}`]: () => ok(priceRequest({ requested_by: id('a'), review: review({ beyond_guard_rail: true }) })),
    [`POST ${approvalPath}/approve`]: () => problem(403, 'guard_rail_exceeded'),
    [`POST ${approvalPath}/cancel`]: () => ok(priceRequest({ requested_by: id('a'), status: 'cancelled' })),
  });
  await submit('Approve and apply the change');
  expect(buttons()).not.toContain('Approve and apply the change');
  expect(page()).toContain('Title of guard_rail_exceeded.');
  await submit('Cancel your request');
  expect(page()).toContain('Status cancelled');
  expect(page()).not.toContain('Title of guard_rail_exceeded.'); // it was about the decision before
});

test('the limits of an organization can be scrolled on a narrow screen', async () => {
  signedIn();
  serve({
    [`GET ${approvalPath}`]: () => ok(approval()),
    [`GET /admin/v1/orgs/${id('b')}/limits`]: () =>
      ok({ rpm_limit: 60, tpm_limit: null, max_concurrent_requests: null, updated_by: null, updated_at: null }),
  });
  await open(`#/approvals/${id('e')}`);
  expect(document.querySelector('table')?.parentElement?.className).toBe('scroll');
});

test.each(['model-prices', 'provider-prices'])('the list #/%s says the unit of each amount', async (address) => {
  servePrices();
  await open(`#/${address}`);
  const heads = [...document.querySelectorAll('th')].map((th) => th.textContent?.trim());
  expect(heads).toContain('Input, USD per million tokens');
  expect(heads).toContain('Each request, USD');
  expect(document.querySelector('caption')?.textContent).not.toContain('million tokens');
});

test.each([
  ['provider-prices', providerPrice, '15', 'Provider prices'],
  ['model-prices', modelPrice, '14', 'List prices'],
  ['fx-rates', fxRate, '16', 'Exchange rates'],
] as const)('the form of a withdrawal in #/%s stays until the answer, and then moves the focus', async (address, version, kind, title) => {
  let post = later();
  servePrices({
    [`GET /admin/v1/${address}`]: () => list([version({ status: 'planned', effective_from: far })]),
    [`POST /admin/v1/${address}/${id(kind)}/withdraw`]: () => post.reply,
  });
  await open(`#/${address}`);
  await press('Withdraw');
  expect(button('Withdraw').disabled).toBe(true); // another form would take the place of this one
  await submit('Withdraw the plan');
  expect(button('Keep the plan').disabled).toBe(true);
  await press('Keep the plan');
  await post.arrive(problem(503, 'service_unavailable'));
  expect(page()).toContain('Title of service_unavailable');
  await press('Keep the plan');
  expect(focused()).toBe(title);

  post = later();
  await press('Withdraw');
  await submit('Withdraw the plan');
  await post.arrive(ok(version()));
  expect(focused()).toBe('The plan is withdrawn.');
});

test('a request of the development seed has other fields and is shown as it is', async () => {
  await openRequest({ status: 'approved', payload: { seed: 'dev-only' } });
  expect(page()).toContain('"seed": "dev-only"');
});

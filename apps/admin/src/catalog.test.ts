import { expect, onTestFinished, test, vi } from 'vitest';
import {
  button, buttons, callsOf, enter, field, focused, id, later, list, model, modelRoute, ok, open, page, press, problem, provider, providerModel,
  type Reply, serve, settle, signedIn, submit, tick, time,
} from './testing/console';

const providerPath = `/admin/v1/providers/${id('10')}`;
const providerModelPath = `/admin/v1/provider-models/${id('11')}`;
const modelPath = `/admin/v1/models/${id('13')}`;
const routePath = `/admin/v1/routes/${id('12')}`;

test('the name of a provider in the gateway is asked for twice, because it stays', async () => {
  signedIn();
  serve({
    'GET /admin/v1/providers': () => list([]),
    'POST /admin/v1/providers': () => ({ status: 201, body: provider() }),
  });
  await open('#/providers');
  await enter({
    Slug: 'example-provider', Name: 'Example provider', Kind: 'custom',
    'Name in the gateway': 'example', 'Name in the gateway, once more': 'exmaple',
  });
  await submit('Create the provider');
  expect(callsOf('POST /admin/v1/providers')).toHaveLength(0);
  expect(page()).toContain('The two names of the provider in the gateway differ.');

  await enter({ 'Name in the gateway, once more': 'example' });
  await submit('Create the provider');
  const [call] = callsOf('POST /admin/v1/providers');
  expect(call?.body).toEqual({
    slug: 'example-provider', display_name: 'Example provider', gateway_provider_name: 'example', kind: 'custom',
  });
  expect(call?.headers.get('idempotency-key')).not.toBeNull();
  expect(page()).toContain('example-provider was created.');
  expect(field('Slug').value).toBe('');
});

test('disabling a provider names its active routes first, and then those that stopped', async () => {
  signedIn();
  serve({
    [`GET ${providerPath}`]: () => ok(provider()),
    'GET /admin/v1/routes': ({ query }) =>
      query.cursor === 'second'
        ? list([modelRoute({ model_slug: 'example/concerned' })])
        : list([modelRoute({ id: id('12', 2), provider_slug: 'other', model_slug: 'example/other' })], 'second'),
    [`PATCH ${providerPath}`]: () => ok({ ...provider({ status: 'disabled' }), stopped_routes: [id('12')] }),
  });
  await open(`#/providers/${id('10')}`);
  await submit('Disable the provider');
  expect(callsOf('GET /admin/v1/routes').map((c) => c.query)).toEqual([
    { status: 'active', limit: '200' },
    { status: 'active', limit: '200', cursor: 'second' },
  ]);
  expect(page()).toContain('example/concerned');
  expect(page()).not.toContain('example/other');
  await press('Go back');
  expect(buttons()).toContain('Disable the provider');
  expect(callsOf(`PATCH ${providerPath}`)).toHaveLength(0);

  await submit('Disable the provider');
  await press('Yes, disable the provider');
  expect(callsOf(`PATCH ${providerPath}`).map((c) => c.body)).toEqual([{ status: 'disabled' }]);
  expect(page()).toContain('The change stopped this route:');
  expect(document.querySelector(`a[href="#/routes/${id('12')}"]`)).not.toBeNull();
  expect(buttons()).toContain('Enable the provider');
});

test('a provider is renamed without a second question', async () => {
  signedIn();
  serve({
    [`GET ${providerPath}`]: () => ok(provider()),
    [`PATCH ${providerPath}`]: () => ok({ ...provider({ display_name: 'New name' }), stopped_routes: [] }),
  });
  await open(`#/providers/${id('10')}`);
  await submit('Save the name');
  expect(page()).toContain('There is nothing to change.');
  await enter({ Name: 'New name' });
  await submit('Save the name');
  expect(callsOf(`PATCH ${providerPath}`).map((c) => c.body)).toEqual([{ display_name: 'New name' }]);
  expect(page()).toContain('The provider is changed.');
});

test('a provider model is created with what was shown to work, and nothing else', async () => {
  signedIn();
  serve({
    'GET /admin/v1/providers': () => list([provider()]),
    'GET /admin/v1/provider-models': () => list([]),
    'POST /admin/v1/provider-models': () => ({ status: 201, body: providerModel() }),
  });
  await open(`#/provider-models?provider_id=${id('10')}`);
  expect(field('Provider').value).toBe(id('10')); // from the address
  expect(page()).toContain('at any size and any detail that is accepted');
  await enter({
    'Model at the provider': 'example-upstream',
    'Context window in tokens (optional)': '128000',
    'Most output tokens of an answer': '4096',
    'Output cap of a request that sets none': '1024',
    'Input tokens for one image': '1500',
  });
  await tick('Streaming');
  await tick('Vision');
  await tick('high');
  await tick('low');
  await submit('Create the provider model');
  expect(callsOf('POST /admin/v1/provider-models')[0]?.body).toEqual({
    provider_id: id('10'),
    upstream_model_id: 'example-upstream',
    modality: 'chat',
    context_window: 128000,
    max_output_tokens: 4096,
    default_output_cap: 1024,
    capabilities: { streaming: true, vision: true, image_input_tokens: 1500, reasoning_efforts: ['low', 'high'] },
  });
  expect(page()).toContain('It has to be verified before a route can use it.');
});

test('an embedding model has no limit of its output', async () => {
  signedIn();
  serve({
    'GET /admin/v1/providers': () => list([provider()]),
    'GET /admin/v1/provider-models': () => list([]),
    'POST /admin/v1/provider-models': () => ({ status: 201, body: providerModel({ modality: 'embedding' }) }),
  });
  await open('#/provider-models');
  await enter({ Provider: id('10'), 'Model at the provider': 'e', 'Most output tokens of an answer': '4096' });
  const modality = [...document.querySelectorAll('label')].filter((l) => l.textContent === 'Modality').at(-1);
  const select = document.getElementById(modality?.getAttribute('for') ?? '') as HTMLSelectElement;
  select.value = 'embedding';
  select.dispatchEvent(new Event('change'));
  await settle();
  expect(page()).not.toContain('Most output tokens of an answer');
  await submit('Create the provider model');
  expect(callsOf('POST /admin/v1/provider-models')[0]?.body).toMatchObject({
    modality: 'embedding', max_output_tokens: null, default_output_cap: null, capabilities: {},
  });
});

/** The time of a change has microseconds, which a Date would lose. */
const seen = '2026-01-02T03:04:05.123456Z';
const seenAfter = (writes: number) => `2026-01-02T03:04:05.12346${String(writes)}Z`;

/** Opens the provider model, whose active routes are given. */
async function openProviderModel(changed: Parameters<typeof providerModel>[0] = {}, active = [modelRoute()]) {
  let now = providerModel({ updated_at: seen, ...changed });
  let writes = 0;
  signedIn();
  serve({
    [`GET ${providerModelPath}`]: () => ok(now),
    'GET /admin/v1/routes': () => list(active),
    [`PATCH ${providerModelPath}`]: ({ body }) => {
      const { seen_updated_at, ...change } = body as { seen_updated_at: string };
      if (seen_updated_at !== now.updated_at) {
        return problem(409, 'conflict');
      }
      now = { ...now, ...change, updated_at: seenAfter(++writes) };
      return ok({ ...now, stopped_routes: active.map((route) => route.id) });
    },
  });
  await open(`#/provider-models/${id('11')}`);
}
const patches = () => callsOf(`PATCH ${providerModelPath}`).map((c) => c.body);
const evidence = 'Shown by the test of today.';

test('a change that takes the verification back asks first, and names the routes that stop', async () => {
  await openProviderModel();
  await enter({ 'Most output tokens of an answer': '8192', 'Reason for the change, and where the evidence is': evidence });
  await tick('Tools');
  await submit('Save the changes');
  expect(patches()).toEqual([]);
  expect(callsOf('GET /admin/v1/routes').at(-1)?.query).toEqual({
    provider_model_id: id('11'), status: 'active', limit: '200',
  });
  expect(page()).toContain('Both verifications, of the usage reports and of the output cap, are taken back.');
  expect(page()).toContain('This active route stops at once');
  expect(document.querySelector('[role=alertdialog]')?.textContent).toContain('example/chat');

  await press('Go back');
  expect(field('Most output tokens of an answer').value).toBe('8192'); // nothing that was typed is lost
  await submit('Save the changes');
  await press('Yes, change it');
  expect(patches()).toEqual([
    {
      max_output_tokens: 8192, capabilities: { streaming: true, sampling: true, tools: true }, reason: evidence,
      seen_updated_at: seen,
    },
  ]);
  expect(page()).toContain('The change stopped this route:');
  expect(document.querySelector('[role=alertdialog]')).toBeNull();
});

test('a change that only narrows, and one of a model without a verification, is sent at once', async () => {
  await openProviderModel();
  await enter({ 'Most output tokens of an answer': '2048', 'Reason for the change, and where the evidence is': evidence });
  await tick('Sampling');
  await submit('Save the changes');
  expect(patches()).toEqual([
    { max_output_tokens: 2048, capabilities: { streaming: true }, reason: evidence, seen_updated_at: seen },
  ]);

  await openProviderModel({ usage_reliability: 'unverified', cap_verified: false }, []);
  await enter({ 'Reason for the change, and where the evidence is': evidence });
  await tick('Tools');
  await submit('Save the changes');
  expect(patches()).toHaveLength(2);
});

test('nothing is sent when nothing changed', async () => {
  await openProviderModel();
  await enter({ 'Reason for the change, and where the evidence is': evidence, 'Reason for the status': evidence });
  await submit('Save the changes');
  await submit('Change the status');
  expect(patches()).toEqual([]);
  expect(page()).toContain('There is nothing to change.');
});

test('each verification is a request of its own, about the values that were read', async () => {
  await openProviderModel({ usage_reliability: 'unverified', cap_verified: false });
  await enter({ 'How it was shown that the provider reports the usage correctly': evidence });
  await submit('Call the usage reports verified');
  await enter({ 'How it was shown that the provider keeps the output cap': evidence });
  await submit('Call the output cap verified');
  expect(patches()).toEqual([
    { usage_reliability: 'verified', reason: evidence, seen_updated_at: seen },
    { cap_verified: true, reason: evidence, seen_updated_at: seenAfter(1) },
  ]);
  expect(buttons()).toContain('Withdraw the verification of the output cap');
});

test.each([
  ['Why the usage reports are not reliable', 'Withdraw the verification of the usage reports', { usage_reliability: 'unverified' }],
  ['Why the output cap does not hold', 'Withdraw the verification of the output cap', { cap_verified: false }],
])('%s: the routes that stop are named first', async (label, name, change) => {
  await openProviderModel();
  await enter({ [label]: evidence });
  await submit(name);
  expect(patches()).toEqual([]);
  expect(page()).toContain('This active route stops at once');
  expect(page()).not.toContain('Both verifications,');
  await press('Yes, change it');
  expect(patches()).toEqual([{ ...change, reason: evidence, seen_updated_at: seen }]);
});

test('disabling asks when a route is active, deprecating does not', async () => {
  await openProviderModel();
  await enter({ Status: 'deprecated', 'Reason for the status': evidence });
  await submit('Change the status');
  expect(patches()).toEqual([{ status: 'deprecated', reason: evidence, seen_updated_at: seen }]);
  await enter({ Status: 'disabled', 'Reason for the status': evidence });
  await submit('Change the status');
  expect(patches()).toHaveLength(1);
  await press('Yes, change it');
  expect(patches()[1]).toEqual({ status: 'disabled', reason: evidence, seen_updated_at: seenAfter(1) });
});

test('a refusal after the second question is shown, and can be repeated', async () => {
  await openProviderModel();
  serve({
    [`PATCH ${providerModelPath}`]: () =>
      problem(422, 'validation_failed', { errors: [{ field: 'reason', message: 'Is too short.' }] }),
  });
  await enter({ 'Why the output cap does not hold': 'short' });
  await submit('Withdraw the verification of the output cap');
  await press('Yes, change it');
  expect(page()).toContain('reason Is too short.');
  await press('Go back');
  expect(field('Why the output cap does not hold').value).toBe('short');
  await submit('Withdraw the verification of the output cap');
  expect(page()).not.toContain('Is too short.'); // nothing was sent for this question
});

const capReason = 'How it was shown that the provider keeps the output cap';

test('a verification of values that somebody else changed is refused, and the new ones are shown', async () => {
  await openProviderModel({ usage_reliability: 'unverified', cap_verified: false }, []);
  const theirs = providerModel({ usage_reliability: 'verified', cap_verified: false, max_output_tokens: 2048, updated_at: seenAfter(9) });
  serve({ [`GET ${providerModelPath}`]: () => ok(theirs) });
  await enter({ [capReason]: evidence });
  // The server has the new state; what this page read is older.
  serve({
    [`PATCH ${providerModelPath}`]: ({ body }) =>
      (body as { seen_updated_at: string }).seen_updated_at === theirs.updated_at
        ? ok({ ...theirs, cap_verified: true, stopped_routes: [] })
        : problem(409, 'conflict'),
  });
  await submit('Call the output cap verified');
  expect(page()).toContain('Title of conflict');
  expect(page()).toContain('Most output tokens 2,048');
  expect(field(capReason).value).toBe(evidence);
  expect(focused()).toBe(
    'This request changed nothing: the provider model has changed since it was read, perhaps by an earlier try of yours. These are the values of now.',
  );
  await submit('Call the output cap verified');
  expect(patches().map((body) => (body as { seen_updated_at: string }).seen_updated_at)).toEqual([seen, seenAfter(9)]);
  expect(page()).not.toContain('Title of conflict');
});

test('the message stays when the change of somebody else has replaced the form', async () => {
  await openProviderModel({ usage_reliability: 'unverified' }, []);
  serve({
    [`GET ${providerModelPath}`]: () => ok(providerModel({ updated_at: seenAfter(9) })),
    [`PATCH ${providerModelPath}`]: () => problem(409, 'conflict'),
  });
  await enter({ 'How it was shown that the provider reports the usage correctly': evidence });
  await submit('Call the usage reports verified');
  expect(buttons()).toContain('Withdraw the verification of the usage reports');
  expect(page()).toContain('Title of conflict');
});

test('an open question keeps the time of what it asked about, and closes when that has changed', async () => {
  await openProviderModel();
  await enter({ 'Why the output cap does not hold': evidence });
  await submit('Withdraw the verification of the output cap');
  serve({
    [`GET ${providerModelPath}`]: () => ok(providerModel({ max_output_tokens: 2048, updated_at: seenAfter(9) })),
    [`PATCH ${providerModelPath}`]: () => problem(409, 'conflict'),
  });
  await press('Yes, change it');
  expect(patches()).toEqual([{ cap_verified: false, reason: evidence, seen_updated_at: seen }]);
  expect(document.querySelector('[role=alertdialog]')).toBeNull(); // its values no longer hold
  expect(page()).toContain('Title of conflict');
  expect(page()).toContain('Most output tokens 2,048');
  expect(field('Why the output cap does not hold').value).toBe(evidence);
});

test('the own change whose answer was lost is not called "nothing"', async () => {
  let now = providerModel({ updated_at: seen });
  let readable = false;
  signedIn();
  serve({
    [`GET ${providerModelPath}`]: () => (now.status === 'active' || readable ? ok(now) : problem(503, 'service_unavailable')),
    'GET /admin/v1/routes': () => list([modelRoute()]),
    [`PATCH ${providerModelPath}`]: ({ body }) => {
      if ((body as { seen_updated_at: string }).seen_updated_at !== now.updated_at) {
        return problem(409, 'conflict');
      }
      now = { ...now, status: 'disabled', updated_at: seenAfter(1) };
      return { status: 502, body: 'bad gateway' };
    },
  });
  const disable = async () => {
    await open(`#/provider-models/${id('11')}`);
    await enter({ Status: 'disabled', 'Reason for the status': evidence });
    await submit('Change the status');
    await press('Yes, change it');
  };
  // Neither the answer nor the state after it arrives. The second try says what is known.
  await disable();
  expect(document.querySelector('[role=alertdialog]')?.textContent).toContain('The API cannot be reached');
  readable = true;
  await press('Yes, change it');
  expect(page()).toContain('Status disabled');
  expect(page()).toContain('perhaps by an earlier try of yours. These are the values of now.');

  // Only the answer is lost.
  now = providerModel({ updated_at: seen });
  await disable();
  expect(document.querySelector('[role=alertdialog]')).toBeNull();
  expect(page()).toContain('Status disabled');
  expect(focused()).toBe(
    'No answer came, and the provider model has changed since it was read, perhaps by this request. These are the values of now.',
  );
});

test('when an answer was lost and nothing has changed, the question and what was typed stay', async () => {
  await openProviderModel();
  serve({ [`PATCH ${providerModelPath}`]: () => ({ status: 502, body: 'bad gateway' }) });
  await enter({ 'Most output tokens of an answer': '8192', 'Reason for the change, and where the evidence is': evidence });
  await submit('Save the changes');
  await press('Yes, change it');
  expect(document.querySelector('[role=alertdialog]')?.textContent).toContain('The API cannot be reached');
  await press('Go back');
  expect(field('Most output tokens of an answer').value).toBe('8192');
});

test('old values are not called those of now when the new ones cannot be read', async () => {
  await openProviderModel({}, []);
  serve({
    [`GET ${providerModelPath}`]: () => problem(503, 'service_unavailable'),
    [`PATCH ${providerModelPath}`]: () => problem(409, 'conflict'),
  });
  await enter({ 'Why the output cap does not hold': evidence });
  await submit('Withdraw the verification of the output cap');
  expect(page()).toContain('The new values could not be read. Load the page again.');
  expect(page()).not.toContain('These are the values of now.');
});

test('a reading after a change that hangs does not block the next question', async () => {
  await openProviderModel();
  await enter({ 'Why the output cap does not hold': evidence });
  await submit('Withdraw the verification of the output cap');
  serve({
    'GET /admin/v1/routes': ({ query }) => (query.status === 'active' ? list([modelRoute()]) : later().reply),
  });
  await press('Yes, change it');
  await enter({ Status: 'disabled', 'Reason for the status': evidence });
  await submit('Change the status');
  expect(button('Go back').disabled).toBe(false);
  await press('Yes, change it');
  expect(patches()).toHaveLength(2);
});

test('a new name for the provider does not hide that disabling was refused', async () => {
  const disabling = later();
  signedIn();
  serve({
    [`GET ${providerPath}`]: () => ok(provider()),
    'GET /admin/v1/routes': () => list([modelRoute()]),
    [`PATCH ${providerPath}`]: ({ body }) =>
      'status' in (body as object) ? disabling.reply : ok({ ...provider({ display_name: 'Other' }), stopped_routes: [] }),
  });
  await open(`#/providers/${id('10')}`);
  await submit('Disable the provider');
  await press('Yes, disable the provider');
  await enter({ Name: 'Other' });
  await submit('Save the name');
  expect(page()).toContain('The provider is changed.');
  await disabling.arrive(problem(503, 'service_unavailable'));
  expect(document.querySelector('[role=alertdialog]')?.textContent).toContain('Title of service_unavailable');
});

test('nobody can go back while a change of a provider model runs, and its refusal is seen', async () => {
  const patch = later();
  await openProviderModel();
  serve({ [`PATCH ${providerModelPath}`]: () => patch.reply });
  await enter({ 'Why the output cap does not hold': evidence });
  await submit('Withdraw the verification of the output cap');
  await press('Yes, change it');
  expect(button('Go back').disabled).toBe(true);
  await patch.arrive(problem(503, 'service_unavailable'));
  expect(document.querySelector('[role=alertdialog]')?.textContent).toContain('Title of service_unavailable');
});

test.each([
  ['Why the usage reports are not reliable', 'Withdraw the verification of the usage reports', 'Usage reports'],
  ['Why the output cap does not hold', 'Withdraw the verification of the output cap', 'Output cap'],
  ['Reason for the status', 'Change the status', 'Status'],
  ['Reason for the change, and where the evidence is', 'Save the changes', 'Limits and capabilities'],
])('%s: the focus goes back to the form, and after the change to what became of it', async (label, name, heading) => {
  await openProviderModel();
  await enter({ [label]: evidence, Status: 'disabled', 'Most output tokens of an answer': '8192' });
  await submit(name);
  await press('Go back');
  expect(focused()).toBe(heading);
  await submit(name);
  await press('Yes, change it');
  expect(focused()).toContain('The provider model is changed');
});

test('disabling a provider: the refusal is in the question, once, and the focus is not lost', async () => {
  let refused = true;
  signedIn();
  serve({
    [`GET ${providerPath}`]: () => ok(provider()),
    'GET /admin/v1/routes': () => list([]),
    [`PATCH ${providerPath}`]: () =>
      refused ? problem(503, 'service_unavailable') : ok({ ...provider({ status: 'disabled' }), stopped_routes: [] }),
  });
  await open(`#/providers/${id('10')}`);
  await submit('Disable the provider');
  await press('Yes, disable the provider');
  expect(document.querySelector('[role=alertdialog]')?.textContent).toContain('Title of service_unavailable');
  await press('Go back');
  expect(focused()).toBe('Disable');
  await submit('Disable the provider');
  expect(page()).not.toContain('Title of service_unavailable');
  refused = false;
  await press('Yes, disable the provider');
  expect(focused()).toBe('The provider is changed.');
});

test('a model is created as a draft, and shows the next step', async () => {
  signedIn();
  serve({ 'GET /admin/v1/models': () => list([]), 'POST /admin/v1/models': () => ({ status: 201, body: model() }) });
  await open('#/models');
  // The filter has these names, too.
  const last = (name: string) => {
    const label = [...document.querySelectorAll('label')].filter((l) => l.textContent === name).at(-1);
    return document.getElementById(label?.getAttribute('for') ?? '') as HTMLSelectElement;
  };
  expect(last('Visibility').value).toBe('public');
  await enter({ Slug: 'example/chat', Name: 'Example chat', 'Family (optional)': '  ' });
  await submit('Create the model');
  expect(callsOf('POST /admin/v1/models')[0]?.body).toEqual({
    slug: 'example/chat', display_name: 'Example chat', description: null, family: null, modality: 'chat', visibility: 'public',
  });
  expect(page()).toContain('example/chat was created. Next it needs a route, and then a price.');
});

test('a model cannot be activated while a condition is open', async () => {
  signedIn();
  serve({ [`GET ${modelPath}`]: () => ok(model({ routes: [], price: null, unmet: ['no_active_route'] })) });
  await open(`#/models/${id('13')}`);
  expect(page()).toContain('Open: the model has an active route');
  expect(page()).toContain('The model has no route.');
  expect(page()).toContain('Make the route first');
  expect(button('Activate the model').disabled).toBe(true);
  expect(buttons()).not.toContain('Deprecate the model');
});

test('a model is activated when every condition is met', async () => {
  let now = model();
  signedIn();
  serve({
    [`GET ${modelPath}`]: () => ok(now),
    [`PATCH ${modelPath}`]: ({ body }) => {
      now = { ...now, ...(body as object) };
      return ok(now);
    },
  });
  await open(`#/models/${id('13')}`);
  expect(page()).toContain('Met: the output cap is verified');
  expect(page()).not.toContain('Open:');
  expect(button('Activate the model').disabled).toBe(false);
  await submit('Activate the model');
  await submit('Deprecate the model');
  await submit('Disable the model');
  expect(callsOf(`PATCH ${modelPath}`).map((c) => c.body)).toEqual([
    { status: 'active' }, { status: 'deprecated' }, { status: 'disabled' },
  ]);
  expect(page()).toContain('Status disabled');
});

test('when a condition was lost meanwhile, the refusal names every reason and the checklist is read again', async () => {
  let unmet: ('usage_not_verified' | 'cap_not_verified')[] = [];
  signedIn();
  serve({
    [`GET ${modelPath}`]: () => ok(model({ unmet })),
    [`PATCH ${modelPath}`]: () => {
      unmet = ['usage_not_verified', 'cap_not_verified'];
      return problem(409, 'activation_rule_not_met', { unmet });
    },
  });
  await open(`#/models/${id('13')}`);
  await submit('Activate the model');
  const alert = document.querySelector('[role=alert]')?.textContent;
  expect(alert).toContain('Nobody has verified that the provider reports the usage correctly.');
  expect(alert).toContain('Nobody has verified that the provider keeps the output cap.');
  expect(page()).toContain('Open: the usage reports are verified');
  expect(button('Activate the model').disabled).toBe(true);
});

test('an active model that nobody can use says so', async () => {
  signedIn();
  serve({ [`GET ${modelPath}`]: () => ok(model({ status: 'active', unmet: ['no_active_route'] })) });
  await open(`#/models/${id('13')}`);
  expect(page()).toContain('The model is active, but nobody can use it');
});

test('only the changed texts of a model are sent, and an empty one is taken away', async () => {
  signedIn();
  serve({ [`GET ${modelPath}`]: () => ok(model()), [`PATCH ${modelPath}`]: () => ok(model()) });
  await open(`#/models/${id('13')}`);
  await submit('Save the changes');
  expect(page()).toContain('There is nothing to change.');
  await enter({ 'Family (optional)': '', Visibility: 'private' });
  await submit('Save the changes');
  expect(callsOf(`PATCH ${modelPath}`).map((c) => c.body)).toEqual([{ family: null, visibility: 'private' }]);
});

test('a route is made for a model and a provider model of one modality', async () => {
  signedIn();
  serve({
    'GET /admin/v1/routes': () => list([]),
    'GET /admin/v1/models': () => list([model()]),
    'GET /admin/v1/provider-models': () =>
      list([providerModel(), providerModel({ id: id('11', 2), upstream_model_id: 'embedder', modality: 'embedding' })]),
    'POST /admin/v1/routes': () => ({ status: 201, body: modelRoute({ status: 'disabled' }) }),
  });
  await open(`#/routes?model_id=${id('13')}`);
  expect(field('Model').value).toBe(id('13'));
  expect(page()).toContain('example-provider example-upstream');
  expect(page()).not.toContain('embedder');
  await enter({ 'Provider model': id('11') });
  await submit('Create the route');
  expect(callsOf('POST /admin/v1/routes')[0]?.body).toEqual({ model_id: id('13'), provider_model_id: id('11') });
  expect(page()).toContain('disabled until somebody probes and activates it');
});

const requested = (status: 'queued' | 'running' | 'passed' | 'failed', error: 'route_refused' | null = null) => ({
  status, error, requested_at: time, finished_at: status === 'passed' || status === 'failed' ? time : null,
});

/** The console uses setInterval only for this and for the age of a check. */
function clock() {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  return async (seconds: number) => {
    for (let i = 0; i < seconds; i++) {
      vi.advanceTimersByTime(1000);
      await settle();
    }
  };
}

test('a probe is read again every 3 seconds until it has a result, which opens the start', async () => {
  const wait = clock();
  let now = modelRoute({ status: 'disabled', unmet: ['probe_outdated'] });
  signedIn();
  serve({
    [`GET ${routePath}`]: () => ok(now),
    [`POST ${routePath}/probe`]: () => {
      now = { ...now, probe: requested('queued') };
      return { status: 202, body: now };
    },
    [`PATCH ${routePath}`]: () => ok(modelRoute()),
  });
  await open(`#/routes/${id('12')}`);
  const reads = () => callsOf(`GET ${routePath}`).length;
  await wait(9);
  expect(reads()).toBe(1); // no probe is open
  expect(button('Start the route').disabled).toBe(true);

  await submit('Probe the route');
  expect(buttons()).not.toContain('Probe the route');
  await wait(6);
  expect(reads()).toBe(3);
  now = { ...now, probe: requested('passed'), unmet: [] };
  await wait(3);
  expect(page()).toContain('Last requested probe passed');
  await wait(9);
  expect(reads()).toBe(4);

  expect(button('Start the route').disabled).toBe(false);
  await submit('Start the route');
  expect(callsOf(`PATCH ${routePath}`)[0]?.body).toEqual({ status: 'active' });
  expect(page()).toContain('The route is active.');
});

test('the reading ends after 2 minutes and says that the worker may be away', async () => {
  const wait = clock();
  signedIn();
  serve({ [`GET ${routePath}`]: () => ok(modelRoute({ probe: requested('running') })) });
  await open(`#/routes/${id('12')}`); // somebody else requested it
  const reads = () => callsOf(`GET ${routePath}`).length;
  await wait(150);
  expect(reads()).toBe(41);
  expect(page()).toContain('The worker may be away');
  await press('Look again');
  await wait(3);
  expect(reads()).toBe(42);
  // Another screen ends it.
  serve({ 'GET /admin/v1/models': () => list([]) });
  await press('Models');
  await wait(9);
  expect(reads()).toBe(42);
}, 20_000);

test('a slow answer is not asked for a second time', async () => {
  const wait = clock();
  let first = true;
  let finish: ((reply: Reply) => void) | undefined;
  signedIn();
  serve({
    [`GET ${routePath}`]: () => {
      if (first) {
        first = false;
        return ok(modelRoute({ probe: requested('queued') }));
      }
      return new Promise((resolve) => {
        finish = resolve;
      });
    },
  });
  await open(`#/routes/${id('12')}`);
  await wait(9);
  expect(callsOf(`GET ${routePath}`)).toHaveLength(2);
  finish?.(ok(modelRoute({ probe: requested('failed', 'route_refused') })));
  await settle();
  expect(page()).toContain('The gateway refused the call before a provider was asked.');
});

test.each([
  ['Stop the route', 'active', 'disabled', 'The route is stopped.'],
  ['Start the route', 'disabled', 'active', 'The route is active.'],
] as const)('%s: a read that began before it does not bring the old status back', async (name, before, after, said) => {
  const wait = clock();
  const late = later();
  let first = true;
  signedIn();
  serve({
    [`GET ${routePath}`]: () => {
      if (first) {
        first = false;
        return ok(modelRoute({ status: before, probe: requested('running') }));
      }
      return late.reply;
    },
    [`PATCH ${routePath}`]: () => ok(modelRoute({ status: after, probe: requested('running') })),
  });
  await open(`#/routes/${id('12')}`);
  await wait(3);
  await submit(name);
  await late.arrive(ok(modelRoute({ status: before, probe: requested('passed') })));
  expect(page()).toContain(`Status ${after}`);
  expect(page()).toContain(said);
});

test('after a refusal the route is read again, also while an older read is on its way', async () => {
  const wait = clock();
  const late = later();
  const answers = [
    () => ok(modelRoute({ status: 'disabled', probe: requested('running') })),
    () => late.reply,
    () => ok(modelRoute({ status: 'disabled', unmet: ['cap_not_verified'], probe: requested('running') })),
  ];
  signedIn();
  serve({
    [`GET ${routePath}`]: () => answers.shift()?.() ?? problem(500, 'internal_error'),
    [`PATCH ${routePath}`]: () => problem(409, 'activation_rule_not_met', { unmet: ['cap_not_verified'] }),
  });
  await open(`#/routes/${id('12')}`);
  await wait(3);
  await submit('Start the route');
  await late.arrive(ok(modelRoute({ status: 'disabled', probe: requested('running') })));
  expect(page()).toContain('Title of activation_rule_not_met');
  expect(page()).toContain('Open: the output cap is verified');
});

test('too many probes: the refusal says when to try again', async () => {
  signedIn();
  serve({
    [`GET ${routePath}`]: () => ok(modelRoute()),
    [`POST ${routePath}/probe`]: () => ({ ...problem(429, 'rate_limited'), headers: { 'retry-after': '90' } }),
  });
  await open(`#/routes/${id('12')}`);
  await submit('Probe the route');
  expect(page()).toContain('Try again in 90 s.');
});

test('a route shows where each open condition is met, and stops without a condition', async () => {
  signedIn();
  serve({
    [`GET ${routePath}`]: () =>
      ok(modelRoute({ unmet: ['cap_not_verified', 'price_not_confirmed'], last_probe_status: 'failed', last_probe_error: 'output_above_cap' })),
    [`PATCH ${routePath}`]: () => ok(modelRoute({ status: 'disabled' })),
  });
  await open(`#/routes/${id('12')}`);
  expect(page()).toContain('Open: the output cap is verified');
  expect(page()).toContain('Met: the usage reports are verified');
  expect(page()).toContain('The provider reported more output than was allowed.');
  expect(document.querySelector(`a[href="#/model-prices?model_id=${id('13')}"]`)?.textContent).toBe('Request the price.');
  expect(document.querySelector(`.conditions a[href="#/provider-models/${id('11')}"]`)).not.toBeNull();
  await submit('Stop the route');
  expect(callsOf(`PATCH ${routePath}`)[0]?.body).toEqual({ status: 'disabled' });
});

test('a condition that this page does not know is open, never met', async () => {
  signedIn();
  serve({ [`GET ${routePath}`]: () => ok({ ...modelRoute({ status: 'disabled' }), unmet: ['a_new_rule'] }) });
  await open(`#/routes/${id('12')}`);
  expect(page()).toContain('Open: a_new_rule');
  expect(button('Start the route').disabled).toBe(true);
});

test('another active route of the model is a conflict that is shown', async () => {
  signedIn();
  serve({
    [`GET ${routePath}`]: () => ok(modelRoute({ status: 'disabled' })),
    [`PATCH ${routePath}`]: () => problem(409, 'conflict', { detail: 'Another route of the model is active.' }),
  });
  await open(`#/routes/${id('12')}`);
  await submit('Start the route');
  expect(page()).toContain('Another route of the model is active.');
  expect(page()).not.toContain('The route is active.');
});

test('a condition that was lost before the start is shown after the refusal', async () => {
  let unmet: 'probe_outdated'[] = [];
  signedIn();
  serve({
    [`GET ${routePath}`]: () => ok(modelRoute({ status: 'disabled', unmet })),
    [`PATCH ${routePath}`]: () => {
      unmet = ['probe_outdated'];
      return problem(409, 'activation_rule_not_met', { unmet });
    },
  });
  await open(`#/routes/${id('12')}`);
  await submit('Start the route');
  expect(page()).toContain('Title of activation_rule_not_met.');
  expect(page()).toContain('Open: a check passed within the last hour');
  expect(button('Start the route').disabled).toBe(true);
});

test('a model can be taken back to private while the reading after the change is slow', async () => {
  let now = model({ visibility: 'private' });
  signedIn();
  serve({
    [`GET ${modelPath}`]: () => ok(now),
    [`PATCH ${modelPath}`]: ({ body }) => {
      now = { ...now, ...(body as object) };
      return ok(now);
    },
  });
  await open(`#/models/${id('13')}`);
  const slow = later();
  serve({ [`GET ${modelPath}`]: () => slow.reply });
  await enter({ Visibility: 'public' });
  await submit('Save the changes');
  expect(page()).toContain('The model is changed.');
  await enter({ Visibility: 'private' });
  await submit('Save the changes');
  expect(callsOf(`PATCH ${modelPath}`).map((call) => call.body)).toEqual([{ visibility: 'public' }, { visibility: 'private' }]);
  expect(page()).not.toContain('There is nothing to change.');
});

test('the question about disabling does not come back when somebody else disabled the provider', async () => {
  let now = provider();
  signedIn();
  serve({
    [`GET ${providerPath}`]: () => ok(now),
    'GET /admin/v1/routes': () => list([modelRoute()]),
    [`PATCH ${providerPath}`]: ({ body }) => {
      now = { ...now, ...(body as object) };
      return ok({ ...now, stopped_routes: [] });
    },
  });
  await open(`#/providers/${id('10')}`);
  await submit('Disable the provider');
  expect(document.querySelector('[role=alertdialog]')).not.toBeNull();
  now = { ...now, status: 'disabled' };
  await enter({ Name: 'Another name' });
  await submit('Save the name');
  expect(page()).toContain('Status disabled');
  await submit('Enable the provider');
  expect(page()).toContain('Status active');
  expect(document.querySelector('[role=alertdialog]')).toBeNull();
});

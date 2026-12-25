import { expect, onTestFinished, test, vi } from 'vitest';
import {
  approval, auditRow, button, buttons, callsOf, enter, focused, gatewayHealth, id, later, list, ok, open, page, press,
  problem, type Reply, serve, setting, settle, signedIn, submit, time,
} from './testing/console';

const drained = gatewayHealth({ drain: { on: true, since: time, open_requests: 2, quiet: false } });

test('while drain mode is on, every screen says so', async () => {
  signedIn();
  serve({ 'GET /admin/v1/gateway/health': () => ok(drained), 'GET /admin/v1/orgs': () => list([]) });
  await open('');
  expect(page()).toContain('Drain mode is on since 2026-01-02 03:04:05 UTC. New requests of customers are refused.');
  await press('Organizations');
  expect(page()).toContain('Drain mode is on since');
  await open('#/no-such-page');
  expect(page()).toContain('Drain mode is on since');

  // The next screen reads it anew.
  serve({ 'GET /admin/v1/gateway/health': () => ok(gatewayHealth()) });
  await press('Organizations');
  expect(page()).not.toContain('Drain mode');
});

test('when it cannot be read, nobody is told that it is off', async () => {
  signedIn();
  serve({ 'GET /admin/v1/gateway/health': () => problem(503, 'service_unavailable'), 'GET /admin/v1/orgs': () => list([]) });
  await open('#/orgs');
  expect(page()).toContain('Whether drain mode is on could not be read.');
});

test('nothing is asked by itself: that would keep the session of an absent person alive', async () => {
  vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  signedIn();
  await open('#/gateway');
  const before = callsOf().length;
  vi.advanceTimersByTime(3_600_000);
  await settle();
  expect(callsOf()).toHaveLength(before);
});

test('after another person signed in, a late answer about the drain mode changes nothing', async () => {
  const waiting: ((reply: Reply) => void)[] = [];
  signedIn();
  serve({
    'GET /admin/v1/gateway/health': () => new Promise((resolve) => waiting.push(resolve)),
    'GET /admin/v1/orgs': () => list([]),
  });
  await open('');
  await press('Organizations');
  waiting[1]?.(ok(gatewayHealth()));
  await settle();
  waiting[0]?.(ok(drained));
  await settle();
  expect(page()).not.toContain('Drain mode is on');
});

/** The settings, with a value that a direct change really changes. */
function serveSetting(key: Parameters<typeof setting>[0], value: number | boolean, answer?: Reply) {
  let now = value;
  signedIn();
  serve({
    [`GET /admin/v1/system-settings/${key}`]: () => ok(setting(key, now)),
    [`PUT /admin/v1/system-settings/${key}`]: ({ body }) => {
      if (answer) {
        return answer;
      }
      now = (body as { value: number | boolean }).value;
      return ok(setting(key, now, { updated_by: id('a') }));
    },
  });
}
const puts = (key: string) => callsOf(`PUT /admin/v1/system-settings/${key}`);

test('the list shows what each setting means, in the unit of people', async () => {
  signedIn();
  serve({
    'GET /admin/v1/system-settings': () =>
      list([
        setting('fx_max_age', 168),
        setting('inference_drain', false, { updated_by: id('a', 2) }),
        setting('price_guard_rail_bps', 500),
        setting('provider_spend_alarm_usd_micros', 20_000_000),
        { ...setting('platform_output_cap', 7), key: 'a_new_setting' },
      ]),
  });
  await open('#/system-settings');
  const text = page();
  expect(text).toContain('168 hours (7 days)');
  expect(text).toContain('inference_drain off');
  expect(text).toContain('5 % a higher value needs a second person');
  expect(text).toContain('20.00 USD');
  expect(text).toContain('a_new_setting 7 This page does not know the setting');
  expect(document.querySelector('a[href="#/system-settings/fx_max_age"]')).not.toBeNull();
});

test('an ordinary setting changes with a reason, and without a second question', async () => {
  serveSetting('platform_output_cap', 4096);
  await open('#/system-settings/platform_output_cap');
  await submit('Change the setting');
  expect(page()).toContain('There is nothing to change.');
  await enter({ 'New value, in tokens': '8192', 'Reason for the change': 'Longer answers.' });
  expect(page()).toContain('That is 8,192 tokens.');
  await submit('Change the setting');
  const [call] = puts('platform_output_cap');
  expect(call?.body).toEqual({ value: 8192, reason: 'Longer answers.' });
  expect(call?.headers.get('idempotency-key')).not.toBeNull();
  expect(page()).toContain('The setting is changed.');
  expect(page()).toContain('Value 8,192 tokens');
});

test('an empty value is not 0', async () => {
  serveSetting('single_operator_daily_cap_micros', 5_000_000);
  await open('#/system-settings/single_operator_daily_cap_micros');
  await enter({ 'New value, in millionths of the currency': '', 'Reason for the change': 'x' });
  await submit('Change the setting');
  expect(page()).toContain('Enter a number first.');
  expect(buttons()).toContain('Change the setting');
});

test('drain mode asks a second time, and then every screen says so at once', async () => {
  serveSetting('inference_drain', false);
  await open('#/system-settings/inference_drain');
  await enter({ 'New value': 'on', 'Reason for the change': 'Restart.' });
  await submit('Change the setting');
  expect(puts('inference_drain')).toHaveLength(0);
  expect(page()).toContain('Every new request of every customer is refused with 503');
  await press('Go back');
  await submit('Change the setting');
  serve({ 'GET /admin/v1/gateway/health': () => ok(drained) });
  await press('Yes, set it to on');
  expect(puts('inference_drain').map((c) => c.body)).toEqual([{ value: true, reason: 'Restart.' }]);
  expect(page()).toContain('Drain mode is on since');

  await enter({ 'New value': 'off', 'Reason for the change': 'Restarted.' });
  await submit('Change the setting');
  expect(page()).toContain('look first whether its checks are good and newer than the restart');
});

test.each(['price_guard_rail_bps', 'single_operator_daily_cap_micros'] as const)(
  'a higher %s asks a second time and waits for a second person',
  async (key) => {
    serveSetting(key, 500, {
      status: 202,
      body: approval({ kind: 'setting_change', subject_type: 'system_setting', subject_id: null, payload: { key, value: 600, before: 500 } }),
    });
    await open(`#/system-settings/${key}`);
    const label = [...document.querySelectorAll('label')].find((l) => l.textContent?.startsWith('New value'))?.textContent ?? '';
    await enter({ [label]: '600', 'Reason for the change': 'More room.' });
    await submit('Change the setting');
    expect(puts(key)).toHaveLength(0);
    expect(page()).toContain('a second person has to approve a higher one');
    const yes = buttons().find((b) => b.startsWith('Yes,')) ?? '';
    await press(yes);
    expect(puts(key).map((c) => c.body)).toEqual([{ value: 600, reason: 'More room.' }]);
    expect(page()).toContain('Nothing has changed yet. The approval request waits for a second person.');
    expect(page()).not.toContain('The setting is changed.');
    expect(document.querySelector(`a[href="#/approvals/${id('e')}"]`)).not.toBeNull();
  },
);

test('a request to raise a guard shows both values, and never lets the requester approve', async () => {
  const request = approval({
    kind: 'setting_change', subject_type: 'system_setting', subject_id: null, requested_by: id('a'),
    payload: { key: 'price_guard_rail_bps', value: 600, before: 500 },
  });
  signedIn();
  serve({ [`GET /admin/v1/approvals/${id('e')}`]: () => ok(request) });
  await open(`#/approvals/${id('e')}`);
  expect(page()).toContain('price_guard_rail_bps 5 % 6 %');
  expect(document.querySelector('table')?.parentElement?.className).toBe('scroll');
  expect(page()).toContain('it needs a second person');
  expect(buttons()).toEqual(['Sign out', 'Cancel your request']);
});

/** Opens the second question about raising the guard from 5 % to 6 %. */
async function askForSix(put: () => Reply | Promise<Reply>) {
  signedIn();
  serve({
    'GET /admin/v1/system-settings/price_guard_rail_bps': () => ok(setting('price_guard_rail_bps', 500)),
    'PUT /admin/v1/system-settings/price_guard_rail_bps': put,
  });
  await open('#/system-settings/price_guard_rail_bps');
  await enter({ 'New value, in hundredths of a percent': '600', 'Reason for the change': 'More room.' });
  await submit('Change the setting');
}

test('nobody can go back while the change runs, and its refusal is seen', async () => {
  const put = later();
  await askForSix(() => put.reply);
  expect(button('Go back').disabled).toBe(false);
  await press('Yes, set it to 6 %');
  expect(button('Go back').disabled).toBe(true);
  await press('Go back');
  expect(page()).toContain('from 5 % to 6 % ?');
  await put.arrive(problem(503, 'service_unavailable'));
  expect(page()).toContain('Title of service_unavailable');
  expect(button('Go back').disabled).toBe(false);
});

test('the refusal of one question is not shown under the next one', async () => {
  await askForSix(() => problem(409, 'conflict'));
  await press('Yes, set it to 6 %');
  expect(page()).toContain('Title of conflict');
  await press('Go back');
  expect(page()).not.toContain('Title of conflict');
  await enter({ 'New value, in hundredths of a percent': '700' });
  await submit('Change the setting');
  expect(puts('price_guard_rail_bps')).toHaveLength(1);
  expect(page()).toContain('to 7 %');
  expect(page()).not.toContain('Title of conflict');
});

test('a reading after a change that hangs does not block the next change', async () => {
  serveSetting('inference_drain', false);
  await open('#/system-settings/inference_drain');
  serve({ 'GET /admin/v1/gateway/health': () => later().reply });
  await enter({ 'New value': 'on', 'Reason for the change': 'Restart.' });
  await submit('Change the setting');
  await press('Yes, set it to on');
  await enter({ 'New value': 'off', 'Reason for the change': 'A mistake.' });
  await submit('Change the setting');
  expect(button('Go back').disabled).toBe(false);
  await press('Yes, set it to off');
  expect(puts('inference_drain').map((c) => c.body)).toEqual([
    { value: true, reason: 'Restart.' }, { value: false, reason: 'A mistake.' },
  ]);
});

test('when a question closes, the focus goes to its form or to what became of it', async () => {
  await askForSix(() => ok(setting('price_guard_rail_bps', 600)));
  expect(document.activeElement?.getAttribute('role')).toBe('alertdialog');
  await press('Go back');
  expect(focused()).toBe('Change');
  await submit('Change the setting');
  await press('Yes, set it to 6 %');
  expect(focused()).toBe('The setting is changed.');
});

/** Opens the screen of the gateway so many minutes after its checks. */
async function openGateway(minutes: number, health = gatewayHealth()) {
  vi.useFakeTimers({ toFake: ['Date'], now: Date.parse(time) + minutes * 60_000 });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  signedIn();
  serve({ 'GET /admin/v1/gateway/health': () => ok(health) });
  await open('#/gateway');
}
const results = () =>
  Object.fromEntries(
    [...document.querySelectorAll('tbody tr')].map((tr) => [...tr.children].slice(0, 2).map((td) => td.textContent?.trim() ?? '')),
  ) as Record<string, string>;

test('good checks that are new are good', async () => {
  await openGateway(3);
  expect(results()).toEqual({
    'The gateway answers': 'ok',
    'The rules of the profile managed-default': 'ok',
    'The active routes': 'ok',
    'The configuration': 'ok',
    'The log of the gateway': 'ok',
  });
  expect(page()).not.toContain('It may be away');
  expect(page()).toContain('Requests that still run 3');
  expect(page()).toContain('v1.2.3');
  expect(document.querySelector('td.bad')).toBeNull();
});

test('after 3 minutes a check is old, after 45 the drift part, and never good', async () => {
  const old = 'old: it was ok, and nothing is known about now';
  await openGateway(4);
  expect(results()).toEqual({
    'The gateway answers': old,
    'The rules of the profile managed-default': old,
    'The active routes': 'ok',
    'The configuration': 'ok',
    'The log of the gateway': old,
  });
  expect(page()).toContain('It may be away. Then probes wait as well');
  vi.useRealTimers();
  await openGateway(46);
  expect(new Set(Object.values(results()))).toEqual(new Set([old]));
});

test('a check grows old while the page is open', async () => {
  vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'], now: Date.parse(time) });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  signedIn();
  await open('#/gateway');
  expect(results()['The gateway answers']).toBe('ok');
  vi.advanceTimersByTime(190_000);
  await settle();
  expect(results()['The gateway answers']).toContain('old');
});

test('a slow clock of the computer does not make an old check a new one', async () => {
  await openGateway(0);
  expect(results()['The gateway answers']).toBe('ok');
  serve({
    'GET /admin/v1/gateway/health': () => ({
      ...ok(gatewayHealth()),
      headers: { date: new Date(Date.parse(time) + 600_000).toUTCString() },
    }),
  });
  await open('#/gateway');
  expect(results()['The gateway answers']).toContain('old');
});

test('what was never checked, and what is wrong', async () => {
  await openGateway(1, gatewayHealth({
    gateway: { instance: 'gateway-1', pinned_version: 'v1.2.3', live: null, reason: null, checked_at: null },
    profiles: [{ name: 'managed-default', canary_status: 'failed', canary_error: 'key_refused', canary_checked_at: time }],
    drift: {
      checked_at: time,
      active_routes: 2,
      failed: [{ route_id: id('12'), model: 'example/chat', error: 'route_refused', checked_at: time }],
      configuration: { status: 'failed', differences: ['allow_direct_keys'], checked_at: time },
    },
    evidence: { dropped_logs: 7, checked_at: time },
    drain: { on: true, since: time, open_requests: 0, quiet: true },
  }));
  expect(results()).toEqual({
    'The gateway answers': 'never checked',
    'The rules of the profile managed-default': 'failed',
    'The active routes': 'failed',
    'The configuration': 'failed',
    'The log of the gateway': 'failed',
  });
  const text = page();
  expect(text).toContain('It may be away');
  expect(text).toContain('The gateway does not know the key of the profile.');
  expect(text).toContain('Not as expected: allow_direct_keys');
  expect(text).toContain('7 rows lost');
  expect(text).toContain('The gateway refused the call before a provider was asked.');
  expect(text).toContain('The gateway can be restarted yes');
  expect(document.querySelector(`a[href="#/routes/${id('12')}"]`)).not.toBeNull();
});

test('without an active route the drift part is not called good', async () => {
  await openGateway(1, gatewayHealth({
    drift: { checked_at: null, active_routes: 0, failed: [], configuration: { status: null, differences: [], checked_at: null } },
  }));
  expect(results()).toMatchObject({ 'The active routes': 'there is none', 'The configuration': 'never checked' });
});

test('the daily review shows today, by the day in UTC', async () => {
  const now = Date.parse('2026-01-02T03:04:05Z');
  vi.useFakeTimers({ toFake: ['Date'], now });
  onTestFinished(() => {
    vi.useRealTimers();
  });
  const alone = (n: number, created_at: string, decided_at: string) =>
    approval({ id: id('e', n), reason: `Alone ${String(n)}.`, single_operator: true, status: 'approved', created_at, decided_at, decided_by: id('a') });
  const raise = (n: number, created_at: string, decided_at: string | null) =>
    approval({
      id: id('e', n), reason: `Raise ${String(n)}.`, kind: 'setting_change', subject_type: 'system_setting', subject_id: null,
      payload: { key: 'price_guard_rail_bps', before: 500, value: 600 + n }, created_at, decided_at,
    });
  signedIn();
  serve({
    'GET /admin/v1/approvals': ({ query }) => {
      if (query.kind === 'setting_change') {
        return list([raise(5, '2026-01-02T00:00:00Z', null), raise(6, '2026-01-01T23:59:59Z', null), raise(7, '2025-12-20T00:00:00Z', '2026-01-02T01:00:00Z')]);
      }
      expect(query.single_operator).toBe('true');
      return query.cursor === undefined
        ? list([alone(1, '2026-01-02T01:00:00Z', '2026-01-02T02:00:00Z'), alone(2, '2026-01-01T01:00:00Z', '2026-01-01T23:59:59Z')], 'second')
        : query.cursor === 'second'
          ? list([alone(3, '2025-12-10T00:00:00Z', '2026-01-02T00:00:00Z'), alone(4, '2025-11-30T00:00:00Z', '2025-11-30T00:00:00Z')], 'third')
          : problem(500, 'internal_error'); // nothing so old can have been decided today
    },
    'GET /admin/v1/audit-logs': () =>
      list([auditRow({
        action: 'system_setting.updated', target_type: 'system_setting', target_id: 'inference_drain', org_id: null,
        before: { value: false }, after: { value: true, reason: 'Restart.' },
      }), auditRow({
        id: id('f', 2), action: 'system_setting.updated', target_type: 'system_setting', target_id: 'single_operator_daily_cap_micros', org_id: null,
        before: { value: 5_000_000_000 }, after: { value: 4_000_000_000, reason: 'Less.' },
      })]),
  });
  await open('#/daily-review');
  const text = page();
  for (const shown of ['Alone 1.', 'Alone 3.', 'Raise 5.', 'Raise 7.', 'off on Restart.', '5,000.00 in each currency 4,000.00 in each currency Less.', 'price_guard_rail_bps 5 % 6.05 % pending']) {
    expect(text).toContain(shown);
  }
  for (const hidden of ['Alone 2.', 'Alone 4.', 'Raise 6.', 'Title of internal_error']) {
    expect(text).not.toContain(hidden);
  }
  expect(callsOf('GET /admin/v1/audit-logs')[0]?.query).toEqual({
    action: 'system_setting.updated', from: '2026-01-02T00:00:00.000Z',
  });
});

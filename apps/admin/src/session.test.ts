import { expect, test } from 'vitest';
import {
  buttons, callsOf, enter, field, list, me, ok, open, organization, page, press, problem, serve, settle, signedIn,
  staffUser, submit,
} from './testing/console';

const signedOut = () => problem(401, 'unauthenticated');

async function signIn() {
  await enter({ 'Email address': 'owner@example.test', Password: 'dev-only-password' });
  await submit('Continue');
}

test('a login needs the password and the second factor, and every step sends the newest CSRF token', async () => {
  serve({
    'GET /admin/v1/me': signedOut,
    'POST /admin/v1/auth/login': () => ok({ mfa_required: true, totp_confirmed: true }, 'csrf-1'),
    'POST /admin/v1/auth/mfa': () => ok(staffUser(), 'csrf-2'),
  });
  await open();
  expect(buttons()).toEqual(['Continue']);

  await signIn();
  expect(callsOf('POST /admin/v1/auth/login')[0]?.body).toEqual({
    email: 'owner@example.test',
    password: 'dev-only-password',
  });
  expect(page()).toContain('Second factor');
  expect(document.querySelector('nav')).toBeNull();

  signedIn({}, 'csrf-3');
  serve({ 'POST /admin/v1/auth/logout': () => ({ status: 204 }) });
  await enter({ 'Code of the authenticator app': '123456' });
  await submit('Sign in');
  expect(callsOf('POST /admin/v1/auth/mfa')[0]).toMatchObject({ body: { code: '123456' } });
  expect(callsOf('POST /admin/v1/auth/mfa')[0]?.headers.get('x-csrf-token')).toBe('csrf-1');
  expect(page()).toContain('Your account');

  await press('Sign out');
  expect(callsOf('POST /admin/v1/auth/logout')[0]?.headers.get('x-csrf-token')).toBe('csrf-3');
  expect(page()).toContain('You are signed out.');
  expect(page()).not.toContain('owner@example.test');
});

test('a GET request never carries the CSRF token', async () => {
  signedIn();
  await open();
  await open();
  expect(callsOf().map((c) => c.method)).not.toContain('POST');
  expect(callsOf().map((c) => c.headers.get('x-csrf-token'))).toEqual(callsOf().map(() => null));
});

test('a recovery code goes into its own field', async () => {
  serve({
    'GET /admin/v1/me': signedOut,
    'POST /admin/v1/auth/login': () => ok({ mfa_required: true, totp_confirmed: true }, 'csrf-1'),
    'POST /admin/v1/auth/mfa': () => problem(401, 'invalid_credentials'),
  });
  await open();
  await signIn();
  await press('Use a recovery code');
  await enter({ 'Recovery code': ' dev-only-code ' });
  await submit('Sign in');
  expect(callsOf('POST /admin/v1/auth/mfa')[0]?.body).toEqual({ recovery_code: 'dev-only-code' });
  // A wrong code is not the end of the session, and it does not stay in the field.
  expect(page()).toContain('Title of invalid_credentials.');
  expect(field('Recovery code').value).toBe('');
});

test('a throttled login says how long to wait', async () => {
  serve({
    'GET /admin/v1/me': signedOut,
    'POST /admin/v1/auth/login': () => ({ ...problem(429, 'rate_limited'), headers: { 'retry-after': '32' } }),
  });
  await open();
  await signIn();
  expect(page()).toContain('Title of rate_limited.');
  expect(page()).toContain('Try again in 32 s.');
});

test('the first login sets up the factor; a lost answer is repeated with the same key', async () => {
  let attempt = 0;
  const answers = [
    () => Promise.reject(new TypeError('connection lost')),
    () => problem(409, 'idempotency_replay', { resource_type: 'staff_user' }),
    () => ok({ secret: 'DEVONLYSECRET234', otpauth_uri: 'otpauth://totp/dev-only' }),
  ];
  serve({
    'GET /admin/v1/me': signedOut,
    'POST /admin/v1/auth/login': () => ok({ mfa_required: true, totp_confirmed: false }, 'csrf-1'),
    'POST /admin/v1/auth/mfa/totp/enroll': () => answers[attempt++]?.() ?? problem(500, 'internal_error'),
    'POST /admin/v1/auth/mfa/totp/verify': () => ok(staffUser(), 'csrf-2'),
  });
  await open('#/orgs');
  await signIn();
  expect(page()).toContain('Set up the second factor');

  await press('Create the secret');
  expect(page()).toContain('The API gave no usable answer.');
  await press('Create the secret');
  expect(page()).toContain('its answer was lost');
  await press('Create the secret');
  expect(page()).toContain('DEVO NLYS ECRE T234');
  expect(page()).not.toContain('its answer was lost');

  const keys = callsOf('POST /admin/v1/auth/mfa/totp/enroll').map((c) => c.headers.get('idempotency-key'));
  expect(keys[0]).toMatch(/^[0-9a-f-]{36}$/);
  expect(keys[1]).toBe(keys[0]);
  expect(keys[2]).not.toBe(keys[0]);

  signedIn();
  await enter({ 'Code of the authenticator app': '654321' });
  await submit('Confirm and sign in');
  expect(callsOf('POST /admin/v1/auth/mfa/totp/verify')[0]?.body).toEqual({ code: '654321' });
  expect(page()).toContain('Your account');
  expect(page()).toContain('Create recovery codes now');
  expect(page()).not.toContain('DEVO');
});

test('recovery codes are shown once', async () => {
  signedIn();
  serve({
    'POST /admin/v1/auth/mfa/recovery-codes': () => ok({ recovery_codes: ['dev-only-1', 'dev-only-2'] }),
  });
  await open('#/account');
  await enter({ Password: 'dev-only-password' });
  await submit('Create recovery codes');
  const [call] = callsOf('POST /admin/v1/auth/mfa/recovery-codes');
  expect(call?.body).toEqual({ current_password: 'dev-only-password' });
  expect(call?.headers.get('idempotency-key')).not.toBeNull();
  expect(page()).toContain('dev-only-1 dev-only-2');

  await press('I have stored it');
  expect(page()).not.toContain('dev-only-1');
  expect(field('Password').value).toBe('');
});

test('after a reload in the middle of a login the password is needed again', async () => {
  serve({ 'GET /admin/v1/me': () => problem(403, 'mfa_required') });
  await open();
  expect(page()).toContain('The sign-in was not completed.');
  expect(buttons()).toEqual(['Continue']);
});

test('without an answer of the API the console offers to try again', async () => {
  serve({ 'GET /admin/v1/me': () => ({ status: 502, body: 'not a problem' }) });
  await open();
  expect(page()).toContain('status 502');
  signedIn();
  await press('Try again');
  expect(page()).toContain('Your account');
});

test('when the session ends, everything that was read leaves the page', async () => {
  signedIn();
  serve({ 'GET /admin/v1/orgs': () => list([organization()]) });
  await open('#/orgs');
  expect(page()).toContain('First customer');

  serve({ 'GET /admin/v1/orgs': signedOut });
  await submit('Apply');
  expect(page()).toContain('Your session has ended.');
  expect(page()).not.toContain('First customer');
});

test('a stale CSRF token is replaced, and the action is left to the person', async () => {
  let refused = false;
  signedIn({}, 'old');
  serve({
    'POST /admin/v1/auth/password/change': (call) => {
      refused = call.headers.get('x-csrf-token') !== 'new';
      return refused ? problem(403, 'csrf_failed') : { status: 204, headers: { 'x-csrf-token': 'newer' } };
    },
    'POST /admin/v1/auth/logout': () => ({ status: 204 }),
  });
  await open('#/account');
  signedIn({}, 'new');
  await enter({
    'Current password': 'dev-only-password',
    'New password': 'dev-only-password-2',
    'New password again': 'dev-only-password-2',
  });
  await submit('Change the password');
  expect(refused).toBe(true);
  expect(page()).toContain('Nothing was changed.');
  expect(callsOf('POST /admin/v1/auth/password/change')).toHaveLength(1);

  await submit('Change the password');
  expect(refused).toBe(false);
  expect(page()).toContain('The password is changed');
  await press('Sign out');
  expect(callsOf('POST /admin/v1/auth/logout')[0]?.headers.get('x-csrf-token')).toBe('newer');
});

test('when another person signed in in another tab, the screen starts anew', async () => {
  signedIn();
  await open('#/account');
  signedIn({ id: staffUser().id, email: 'second@example.test' });
  serve({ 'POST /admin/v1/auth/password/change': () => problem(403, 'csrf_failed') });
  await enter({
    'Current password': 'dev-only-password',
    'New password': 'dev-only-password-2',
    'New password again': 'dev-only-password-2',
  });
  await submit('Change the password');
  expect(page()).toContain('second@example.test');
  expect(field('Current password').value).toBe('');
});

test('two new passwords that differ are not sent', async () => {
  signedIn();
  await open('#/account');
  await enter({
    'Current password': 'dev-only-password',
    'New password': 'dev-only-password-2',
    'New password again': 'dev-only-password-3',
  });
  await submit('Change the password');
  expect(page()).toContain('differ');
  expect(callsOf('POST /admin/v1/auth/password/change')).toHaveLength(0);
});

test('revoking the own session is a logout, revoking another one is not', async () => {
  const row = (n: number, current: boolean) => ({
    id: `00000000-0000-7000-8000-00000000000${String(n)}`,
    ip: '192.0.2.1',
    user_agent: 'Test browser',
    created_at: me().last_login_at,
    last_seen_at: me().last_login_at,
    expires_at: me().last_login_at,
    current,
  });
  signedIn();
  serve({
    'GET /admin/v1/auth/sessions': () => list([row(1, true), row(2, false)]),
    [`DELETE /admin/v1/auth/sessions/${row(1, true).id}`]: () => ({ status: 204 }),
    [`DELETE /admin/v1/auth/sessions/${row(2, false).id}`]: () => ({ status: 204 }),
  });
  await open('#/account');
  await press('Revoke');
  expect(callsOf(`DELETE /admin/v1/auth/sessions/${row(2, false).id}`)).toHaveLength(1);
  expect(page()).toContain('Your account');
  await press('Sign out (this session)');
  expect(page()).toContain('You are signed out.');
});

test('a second press while the first one runs does nothing', async () => {
  let release = () => {};
  signedIn();
  serve({
    'POST /admin/v1/auth/logout': () =>
      new Promise((resolve) => {
        release = () => {
          resolve({ status: 204 });
        };
      }),
  });
  await open();
  await press('Sign out');
  await press('Sign out');
  expect(callsOf('POST /admin/v1/auth/logout')).toHaveLength(1);
  release();
  await settle();
  expect(page()).toContain('You are signed out.');
});

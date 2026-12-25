import { afterEach, expect, test, vi } from 'vitest';
import { createAdminClient } from './admin';
import { createManagementClient, type Problem } from './management';

afterEach(() => {
  vi.unstubAllGlobals();
});

const id = '00000000-0000-7000-8000-000000000000';

test.each([
  [
    'management',
    '/api/v1/orgs/' + id,
    () =>
      createManagementClient('http://api.test').GET('/api/v1/orgs/{org_id}', {
        params: { path: { org_id: id } },
      }),
  ],
  [
    'admin',
    '/admin/v1/orgs/' + id,
    () =>
      createAdminClient('http://api.test').GET('/admin/v1/orgs/{org_id}', {
        params: { path: { org_id: id } },
      }),
  ],
])('the %s client calls the configured origin and returns problem details', async (_, path, call) => {
  const problem: Problem = {
    type: 'urn:bdrouter:problem:not_found',
    title: 'Not found',
    status: 404,
    code: 'not_found',
    request_id: id,
  };
  const fetch = vi.fn<(request: Request) => Promise<Response>>().mockResolvedValue(
    new Response(JSON.stringify(problem), {
      status: 404,
      headers: { 'content-type': 'application/problem+json' },
    }),
  );
  vi.stubGlobal('fetch', fetch);

  const result = await call();

  expect(fetch.mock.calls[0]?.[0].url).toBe('http://api.test' + path);
  expect(result).toMatchObject({ error: problem });
});

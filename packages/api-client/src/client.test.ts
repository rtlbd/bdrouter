import { afterEach, expect, test, vi } from 'vitest';
import { createAdminClient } from './admin';
import { createManagementClient, type Problem } from './management';

afterEach(() => {
  vi.unstubAllGlobals();
});

// The OpenAPI files have no path yet, so the typed clients accept none. The casts below go
// away with the first endpoint.
test.each([
  ['management', createManagementClient],
  ['admin', createAdminClient],
])('the %s client calls the configured origin and returns problem details', async (_, createClient) => {
  const problem: Problem = {
    type: 'urn:bdrouter:problem:not_found',
    title: 'Not found',
    status: 404,
    code: 'not_found',
    request_id: '00000000-0000-7000-8000-000000000000',
  };
  const fetch = vi.fn<(request: Request) => Promise<Response>>().mockResolvedValue(
    new Response(JSON.stringify(problem), {
      status: 404,
      headers: { 'content-type': 'application/problem+json' },
    }),
  );
  vi.stubGlobal('fetch', fetch);

  const result = await createClient('http://api.test').GET('/example' as never, undefined as never);

  expect(fetch.mock.calls[0]?.[0].url).toBe('http://api.test/example');
  expect(result).toMatchObject({ error: problem });
});

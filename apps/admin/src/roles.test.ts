import type { Schemas } from '@bdrouter/api-client/admin';
import { expect, test } from 'vitest';
import contract from '../../core/api/openapi/admin.yaml?raw';
import { staffRoles } from './lib/contract';
import {
  approval, buttons, fxRate, id, links, list, me, model, modelPrice, modelRoute, ok, open, organization, page,
  priceRequest, provider, providerModel, providerPrice, serve, setting, signedIn, staffUser,
} from './testing/console';

type Role = Schemas['StaffRole'];

/** The matrix of the contract, so that this test cannot have another opinion than the API. */
const matrix = Object.fromEntries(
  [...(contract.split('\nx-bdrouter-permissions:\n')[1] ?? '').matchAll(/^ {2}([a-z_]+\.[a-z_]+): \[(.*)\]$/gm)].map(
    ([, permission = '', roles = '']) => [permission, roles.split(', ')],
  ),
) as Record<Schemas['Permission'], Role[]>;

const permissionsOf = (role: Role) => me().permissions.filter((permission) => matrix[permission].includes(role));

/** Every screen of the catalog, the prices, the settings and the gateway, with the buttons that a permission opens. */
const planned = { status: 'planned', effective_from: '2999-01-01T00:00:00Z' } as const;
const screens: [address: string, area: string, view: Schemas['Permission'], Partial<Record<Schemas['Permission'], string[]>>][] = [
  ['providers', 'Providers', 'catalog.view', { 'catalog.edit': ['Create the provider'] }],
  [`providers/${id('10')}`, 'Providers', 'catalog.view', { 'catalog.edit': ['Save the name', 'Disable the provider'] }],
  ['provider-models', 'Provider models', 'catalog.view', { 'catalog.edit': ['Create the provider model'] }],
  [`provider-models/${id('11')}`, 'Provider models', 'catalog.view', {
    'catalog.edit': [
      'Withdraw the verification of the usage reports', 'Withdraw the verification of the output cap',
      'Save the changes', 'Change the status',
    ],
  }],
  ['models', 'Models', 'catalog.view', { 'catalog.edit': ['Create the model'] }],
  [`models/${id('13')}`, 'Models', 'catalog.view', {
    'catalog.edit': ['Activate the model', 'Disable the model', 'Save the changes'],
  }],
  ['routes', 'Routes', 'catalog.view', { 'catalog.edit': ['Create the route'] }],
  [`routes/${id('12')}`, 'Routes', 'catalog.view', {
    'routes.probe': ['Probe the route'], 'catalog.edit': ['Stop the route'],
  }],
  ['provider-prices', 'Provider prices', 'prices.view', {
    'prices.approve': ['Withdraw'], 'prices.request': ['Request the change'],
  }],
  ['model-prices', 'List prices', 'prices.view', {
    'prices.approve': ['Withdraw'], 'prices.request': ['Request the change'],
  }],
  ['fx-rates', 'Exchange rates', 'prices.view', {
    'prices.approve': ['Withdraw'], 'prices.request': ['Request the change'],
  }],
  ['system-settings', 'Settings', 'settings.view', {}],
  ['system-settings/platform_output_cap', 'Settings', 'settings.view', { 'settings.edit': ['Change the setting'] }],
  ['gateway', 'Gateway', 'gateway.view', { 'gateway.view': ['Read again'] }],
  ['daily-review', 'Daily review', 'audit.view', {}],
];

test('the matrix was found in the contract', () => {
  expect(Object.keys(matrix).sort()).toEqual([...me().permissions].sort());
  expect(matrix['settings.edit']).toEqual(['owner']);
});

test.each(staffRoles.flatMap((role) => screens.map((screen) => [role, ...screen] as const)))(
  '%s at #/%s',
  async (role, address, area, view, actions) => {
    const permissions = permissionsOf(role);
    signedIn({ role, permissions });
    serve({
      'GET /admin/v1/providers': () => list([provider()]),
      [`GET /admin/v1/providers/${id('10')}`]: () => ok(provider()),
      'GET /admin/v1/provider-models': () => list([providerModel()]),
      [`GET /admin/v1/provider-models/${id('11')}`]: () => ok(providerModel()),
      'GET /admin/v1/models': () => list([model()]),
      [`GET /admin/v1/models/${id('13')}`]: () => ok(model()),
      'GET /admin/v1/routes': () => list([modelRoute()]),
      [`GET /admin/v1/routes/${id('12')}`]: () => ok(modelRoute()),
      'GET /admin/v1/provider-prices': () => list([providerPrice(planned)]),
      'GET /admin/v1/model-prices': () => list([modelPrice(planned)]),
      'GET /admin/v1/fx-rates': () => list([fxRate(planned)]),
      'GET /admin/v1/system-settings': () => list([setting('platform_output_cap', 4096)]),
      'GET /admin/v1/system-settings/platform_output_cap': () => ok(setting('platform_output_cap', 4096)),
      'GET /admin/v1/system-settings/fx_max_age': () => ok(setting('fx_max_age', 168)),
      'GET /admin/v1/approvals': () => list([]),
      'GET /admin/v1/audit-logs': () => list([]),
    });
    await open(`#/${address}`);
    const mayView = permissions.includes(view);
    expect(links().includes(area)).toBe(mayView);
    expect(page().includes('Your role does not include this area.')).toBe(!mayView);
    const filters = ['Apply', 'Clear'];
    const expected = mayView
      ? permissions.flatMap((permission) => actions[permission] ?? [])
      : [];
    expect(buttons().filter((b) => ![...filters, 'Sign out'].includes(b)).sort()).toEqual(expected.sort());
  },
);

/** Who decides a request of a kind, by the table of ApprovalKind in the contract. */
const kinds = [
  ['org_limit_change', 'org_limits.request', 'org_limits.approve'],
  ['price_change', 'prices.request', 'prices.approve'],
  ['fx_change', 'prices.request', 'prices.approve'],
  ['setting_change', 'settings.edit', 'settings.approve'],
] as const;

test.each(staffRoles.flatMap((role) => kinds.map((kind) => [role, ...kind] as const)))(
  '%s and a request of the kind %s',
  async (role, kind, request, approve) => {
    const permissions = permissionsOf(role);
    signedIn({ role, permissions });
    const asked = (requester: string) =>
      kind === 'org_limit_change'
        ? approval({ requested_by: requester })
        : priceRequest({
            kind,
            requested_by: requester,
            ...(kind === 'setting_change' ? { payload: { key: 'price_guard_rail_bps', before: 500, value: 600 } } : {}),
          });
    let requester = id('a', 2);
    serve({
      [`GET /admin/v1/approvals/${id('e')}`]: () => ok(asked(requester)),
      [`GET /admin/v1/orgs/${id('b')}/limits`]: () => ok(organization().limits),
      [`GET /admin/v1/models/${id('13')}`]: () => ok(model()),
      [`GET /admin/v1/staff/${id('a', 2)}`]: () => ok(staffUser()),
    });
    const decides = permissions.includes('approvals.decide') && permissions.includes(approve);
    await open(`#/approvals/${id('e')}`);
    expect(buttons().slice(1)).toEqual(decides ? ['Approve and apply the change', 'Reject the request'] : []);

    requester = id('a');
    await open(`#/approvals/${id('e')}`);
    expect(buttons().slice(1)).toEqual([
      ...(decides && kind !== 'setting_change' ? ['Approve and apply the change'] : []),
      ...(permissions.includes('approvals.withdraw') && permissions.includes(request) ? ['Cancel your request'] : []),
    ]);
  },
);

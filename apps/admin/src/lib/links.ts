import type { Schemas } from '@bdrouter/api-client/admin';
import { href } from './router';
import { may } from './session';

const screens: Partial<Record<string, { screen: string; permission: Schemas['Permission'] }>> = {
  staff_user: { screen: 'staff', permission: 'staff.manage' },
  organization: { screen: 'orgs', permission: 'orgs.view' },
  user: { screen: 'users', permission: 'users.view' },
  wallet: { screen: 'wallets', permission: 'wallets.view' },
  inference_request: { screen: 'requests', permission: 'requests.view' },
  provider: { screen: 'providers', permission: 'catalog.view' },
  provider_model: { screen: 'provider-models', permission: 'catalog.view' },
  model: { screen: 'models', permission: 'catalog.view' },
  model_route: { screen: 'routes', permission: 'catalog.view' },
  system_setting: { screen: 'system-settings', permission: 'settings.view' },
  approval_request: { screen: 'approvals', permission: 'approvals.view' },
};

/**
 * The address of the screen that shows a thing, by the type names of the audit log and the
 * ledger. undefined without an id, without such a screen, or when the role may not see it.
 */
export function linkTo(type: string, id: string | null): string | undefined {
  const target = screens[type];
  return target && id !== null && may(target.permission) ? href(`${target.screen}/${id}`) : undefined;
}

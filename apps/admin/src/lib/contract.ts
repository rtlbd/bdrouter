import type { Schemas } from '@bdrouter/api-client/admin';

/** The compiler refuses a list that lacks a value of the contract or has another one. */
const all = <T extends string>(values: Record<T, true>) => Object.keys(values) as T[];

export const staffRoles = all<Schemas['StaffRole']>({
  owner: true,
  finance: true,
  support: true,
  catalog: true,
  readonly: true,
});

export const staffStatuses = all<Schemas['StaffStatus']>({ active: true, disabled: true });

export const organizationStatuses = all<Schemas['OrganizationStatus']>({ active: true, suspended: true, closed: true });

export const userStatuses = all<Schemas['UserStatus']>({ active: true, suspended: true, deleted: true });

export const walletStatuses = all<Schemas['WalletStatus']>({ active: true, frozen: true, closed: true });

export const transactionTypes = all<Schemas['WalletTransactionType']>({
  usage_capture: true,
  topup: true,
  refund: true,
  chargeback: true,
  adjustment: true,
  goodwill_credit: true,
  writeoff: true,
  reversal: true,
});

export const approvalStatuses = all<Schemas['ApprovalStatus']>({
  pending: true,
  approved: true,
  rejected: true,
  cancelled: true,
  expired: true,
});

export const approvalKinds = all<Schemas['ApprovalKind']>({
  org_limit_change: true,
  manual_topup: true,
  wallet_adjustment: true,
  goodwill_credit: true,
  refund: true,
  price_change: true,
  fx_change: true,
  setting_change: true,
});

export const requestStatuses = all<Schemas['RequestStatus']>({
  reserved: true,
  in_flight: true,
  settling: true,
  settled: true,
  released: true,
});

export const requestOutcomes = all<Schemas['RequestOutcome']>({
  success: true,
  upstream_error: true,
  gateway_error: true,
  platform_error: true,
  client_cancelled: true,
  timeout: true,
  content_filtered: true,
  abandoned: true,
});

export const actorTypes = all<Schemas['ActorType']>({ user: true, staff: true, system: true });

export const providerKinds = all<Schemas['ProviderKind']>({ builtin: true, custom: true });

export const providerStatuses = all<Schemas['ProviderStatus']>({ active: true, disabled: true });

export const modalities = all<Schemas['Modality']>({ chat: true, embedding: true });

export const providerModelStatuses = all<Schemas['ProviderModelStatus']>({
  active: true,
  deprecated: true,
  disabled: true,
});

export const modelStatuses = all<Schemas['ModelStatus']>({
  draft: true,
  active: true,
  deprecated: true,
  disabled: true,
});

export const visibilities = all<Schemas['Visibility']>({ public: true, private: true });

export const routeStatuses = all<Schemas['RouteStatus']>({ active: true, disabled: true });

export const pricingModes = all<Schemas['PricingMode']>({ fixed: true, cost_plus: true });

export const reasoningEfforts = all<NonNullable<Schemas['Capabilities']['reasoning_efforts']>[number]>({
  none: true,
  minimal: true,
  low: true,
  medium: true,
  high: true,
  xhigh: true,
  max: true,
});

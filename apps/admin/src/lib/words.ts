import type { Schemas } from '@bdrouter/api-client/admin';

/** The closed lists of words of the contract, for people. The compiler refuses a list that lacks one. */
type Texts<Word extends string> = Readonly<Record<Word, string>>;

/** The text of a word. The server can be newer than this page: a word that it does not know stays as it is. */
export const say = (texts: Readonly<Record<string, string>>, word: string): string =>
  Object.hasOwn(texts, word) ? (texts[word] ?? word) : word;

export const unmetTexts: Texts<Schemas['UnmetCondition']> = {
  provider_disabled: 'The provider is disabled.',
  provider_model_disabled: 'The provider model is not active.',
  profile_disabled: 'The profile of the gateway is not active.',
  modality_differs: 'The model and the provider model differ in their modality.',
  usage_not_verified: 'Nobody has verified that the provider reports the usage correctly.',
  cap_not_verified: 'Nobody has verified that the provider keeps the output cap.',
  price_not_confirmed:
    'The price of the model was requested before the route was made, or the route would sell below cost and the price was requested before the provider price was approved. Request it again, also unchanged. It counts when two people have approved it.',
  route_not_probed: 'The route was never probed.',
  probe_failed: 'The last check of the route failed.',
  probe_outdated: 'The last check of the route is older than an hour.',
  no_active_route: 'The model has no active route.',
};

export const probeErrorTexts: Texts<Schemas['ProbeError']> = {
  route_refused: 'The gateway refused the call before a provider was asked.',
  credential_refused: 'The provider refused the key of the gateway.',
  rate_limited: 'The provider refused the call because of its rate limit.',
  timeout: 'There was no answer in time.',
  gateway_unreachable: 'The gateway could not be reached. This says nothing about the route.',
  outcome_unknown: 'The connection broke, and nobody knows what the provider did.',
  cap_not_enforced: 'The gateway did not pass the output cap on. Every route of the provider model stops.',
  provider_error: 'The provider answered with a fault, or its answer was not complete.',
  gateway_error: 'The gateway answered with a fault of its own.',
  usage_missing: 'The provider did not report the usage.',
  output_above_cap: 'The provider reported more output than was allowed. Every route of the provider model stops.',
  other_route_served: 'Another route answered than the one that was asked.',
  route_changed: 'The route was found unfit while the probe ran.',
  worker_lost: 'The worker stopped during the probe. This says nothing about the route.',
};

export const guardRailTexts: Texts<Schemas['GuardRailReason']> = {
  first_version: 'It is the first version.',
  pricing_mode_changed: 'The pricing mode changes.',
  amount_added_or_removed: 'An amount appears or disappears.',
  zero_amount: 'An amount becomes zero, or was zero.',
  change_above_guard_rail: 'A value changes by more than one person may change.',
  drift_above_guard_rail: 'Since two people last approved a version, the small steps add up to more than one person may change.',
  withdraws_planned_version: 'A planned version is replaced.',
  below_cost:
    'The margin of a model becomes negative, and lower than before: on an active route or on a stopped one that one person could start, now or from a planned version on.',
};

type Canary = NonNullable<Schemas['GatewayHealth']['profiles'][number]['canary_error']>;

export const canaryTexts: Texts<Canary> = {
  key_refused: 'The gateway does not know the key of the profile.',
  not_refused: 'The gateway let a request pass that it has to refuse. The rules of the profile do not apply.',
  unexpected_answer: 'The gateway gave an answer that nobody expected.',
};

export const livenessTexts: Texts<NonNullable<Schemas['GatewayHealth']['gateway']['reason']>> = {
  unreachable: 'The gateway could not be reached.',
  unhealthy: 'The gateway says that it is not healthy.',
};

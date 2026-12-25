import type { Condition } from '../components/ConditionList.vue';

const fitness: Condition[] = [
  { text: 'the provider is active', words: ['provider_disabled'] },
  { text: 'the provider model is active', words: ['provider_model_disabled'] },
  { text: 'the profile of the gateway is active', words: ['profile_disabled'] },
  { text: 'the model and the provider model have one modality', words: ['modality_differs'] },
  { text: 'the usage reports are verified', words: ['usage_not_verified'] },
  { text: 'the output cap is verified', words: ['cap_not_verified'] },
];

/** What a route needs to start. */
export const startConditions: Condition[] = [
  ...fitness,
  {
    text: 'the price of the model, if it has one, is confirmed for this route, and for its cost when it is below that',
    words: ['price_not_confirmed'],
  },
  { text: 'a check passed within the last hour', words: ['route_not_probed', 'probe_failed', 'probe_outdated'] },
];

/** What a model needs to be served. Without an active route nothing can be said about the rest. */
export const serviceConditions = (hasActiveRoute: boolean): Condition[] => [
  { text: 'the model has an active route', words: ['no_active_route'] },
  ...(hasActiveRoute ? [...fitness, { text: 'the last check of the route passed', words: ['probe_failed'] }] : []),
];

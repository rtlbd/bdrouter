import type { Schemas } from '@bdrouter/api-client/admin';
import { reasoningEfforts } from './contract';
import { formatCount } from './format';

export type Capabilities = Schemas['Capabilities'];

/** The capabilities that are yes or no. */
export const flags = [
  { name: 'streaming', label: 'Streaming', hint: '' },
  { name: 'sampling', label: 'Sampling', hint: 'temperature and top_p have an effect. Leave it off for reasoning models at a provider openai of the gateway, which drops both.' },
  { name: 'tools', label: 'Tools', hint: '' },
  { name: 'forced_tool_choice', label: 'Forced tool choice', hint: 'tool_choice can demand a call. Needs tools. It opens nothing yet, because the gateway drops the demand for some names of models.' },
  { name: 'json_object', label: 'JSON object', hint: '' },
  { name: 'json_schema', label: 'JSON schema', hint: '' },
  { name: 'vision', label: 'Vision', hint: 'A message can hold images. Needs the number of tokens of an image.' },
  { name: 'prompt_caching', label: 'Prompt caching', hint: 'Only shown. It opens nothing in a request.' },
] as const;

/** What the fields of a form hold. An empty number is ''. */
export interface Entered {
  flags: Record<(typeof flags)[number]['name'], boolean>;
  image_input_tokens: number | '';
  reasoning_efforts: string[];
}

export const entered = (can: Capabilities = {}): Entered => ({
  flags: Object.fromEntries(flags.map(({ name }) => [name, can[name] === true])) as Entered['flags'],
  image_input_tokens: can.image_input_tokens ?? '',
  reasoning_efforts: [...(can.reasoning_efforts ?? [])],
});

/** In one form for equal contents: a name that is absent means no. */
export function capabilitiesOf(form: Entered): Capabilities {
  const can: Capabilities = {};
  for (const { name } of flags) {
    if (form.flags[name]) {
      can[name] = true;
    }
  }
  if (form.image_input_tokens !== '') {
    can.image_input_tokens = form.image_input_tokens;
  }
  const efforts = reasoningEfforts.filter((word) => form.reasoning_efforts.includes(word));
  if (efforts.length > 0) {
    can.reasoning_efforts = efforts;
  }
  return can;
}

export const sameCapabilities = (a: Capabilities, b: Capabilities): boolean =>
  JSON.stringify(capabilitiesOf(entered(a))) === JSON.stringify(capabilitiesOf(entered(b)));

export function describe(can: Capabilities): string {
  const names: string[] = flags.filter(({ name }) => can[name] === true).map(({ label }) => label);
  if (can.image_input_tokens !== undefined) {
    names.push(`${formatCount(can.image_input_tokens)} input tokens for an image`);
  }
  if (can.reasoning_efforts !== undefined && can.reasoning_efforts.length > 0) {
    names.push(`reasoning efforts ${can.reasoning_efforts.join(', ')}`);
  }
  return names.length === 0 ? 'none' : names.join('; ');
}

/**
 * Whether a change takes both verified flags back, because the model may do more than what was
 * verified. The database decides; this only lets the console ask before it happens.
 */
export function setsFlagsBack(model: Schemas['ProviderModel'], change: Schemas['UpdateProviderModelRequest']): boolean {
  const { capabilities: before } = model;
  const after = change.capabilities ?? before;
  const image = after.image_input_tokens;
  return (
    (change.modality !== undefined && change.modality !== model.modality) ||
    (change.max_output_tokens ?? 0) > (model.max_output_tokens ?? 0) ||
    flags.some(({ name }) => name !== 'prompt_caching' && after[name] === true && before[name] !== true) ||
    (image !== undefined && (before.image_input_tokens === undefined || image < before.image_input_tokens)) ||
    (after.reasoning_efforts ?? []).some((word) => !(before.reasoning_efforts ?? []).includes(word))
  );
}

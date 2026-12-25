import type { Schemas } from '@bdrouter/api-client/admin';

/** The modality of a provider model and its limits, as a form holds them. An empty number is ''. */
export interface EnteredLimits {
  modality: string;
  context_window: number | '';
  max_output_tokens: number | '';
  default_output_cap: number | '';
}

export const enteredLimits = (model?: Schemas['ProviderModel']): EnteredLimits => ({
  modality: model?.modality ?? 'chat',
  context_window: model?.context_window ?? '',
  max_output_tokens: model?.max_output_tokens ?? '',
  default_output_cap: model?.default_output_cap ?? '',
});

const orNull = (value: number | '') => (value === '' ? null : value);

/** An embedding model has no output, whatever the hidden fields hold. */
export function limitsOf(form: EnteredLimits) {
  const chat = form.modality !== 'embedding';
  return {
    modality: form.modality as Schemas['Modality'],
    context_window: orNull(form.context_window),
    max_output_tokens: chat ? orNull(form.max_output_tokens) : null,
    default_output_cap: chat ? orNull(form.default_output_cap) : null,
  };
}

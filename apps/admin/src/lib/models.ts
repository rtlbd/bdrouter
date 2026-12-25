import type { Schemas } from '@bdrouter/api-client/admin';

/** What customers read about a model, as a form holds it. */
export interface EnteredPublic {
  display_name: string;
  description: string;
  family: string;
  visibility: string;
}

export const enteredPublic = (model?: Schemas['Model']): EnteredPublic => ({
  display_name: model?.display_name ?? '',
  description: model?.description ?? '',
  family: model?.family ?? '',
  visibility: model?.visibility ?? 'public',
});

const orNull = (text: string) => (text.trim() === '' ? null : text);

export const publicOf = (form: EnteredPublic) => ({
  display_name: form.display_name,
  description: orNull(form.description),
  family: orNull(form.family),
  visibility: form.visibility as Schemas['Visibility'],
});

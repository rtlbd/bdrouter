import createClient from 'openapi-fetch';
import type { components, paths } from './generated/admin';

/** The types of the Admin API by their names in admin.yaml. */
export type Schemas = components['schemas'];

export type Problem = Schemas['Problem'];

/** The query parameters of a list, for example Query<'/admin/v1/orgs'>. */
export type Query<Path extends keyof paths> = paths[Path] extends { get: { parameters: { query?: infer Q } } }
  ? NonNullable<Q>
  : never;

/**
 * Creates the client of the Admin API for the staff console.
 * An empty baseUrl means the origin of the page.
 */
export const createAdminClient = (baseUrl: string) => createClient<paths>({ baseUrl });

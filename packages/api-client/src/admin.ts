import createClient from 'openapi-fetch';
import type { components, paths } from './generated/admin';

export type Problem = components['schemas']['Problem'];

/**
 * Creates the client of the Admin API for the staff console.
 * An empty baseUrl means the origin of the page.
 */
export const createAdminClient = (baseUrl: string) => createClient<paths>({ baseUrl });

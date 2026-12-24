import createClient from 'openapi-fetch';
import type { components, paths } from './generated/management';

export type Problem = components['schemas']['Problem'];

/**
 * Creates the client of the Management API for the customer console.
 * An empty baseUrl means the origin of the page.
 */
export const createManagementClient = (baseUrl: string) => createClient<paths>({ baseUrl });

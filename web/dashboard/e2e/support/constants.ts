/** Fixed credentials of the throwaway local E2E deployment (never used outside a scratch DB). */
export const LOCAL_OWNER_EMAIL = 'owner@e2e.paymesh.test';
export const LOCAL_PASSWORD = 'e2e-local-password-0123';

export const ROLES = ['owner', 'admin', 'developer', 'finance', 'support', 'read_only', 'auditor'] as const;
export type Role = (typeof ROLES)[number];

export function roleEmail(role: Role): string {
  return role === 'owner' ? LOCAL_OWNER_EMAIL : `${role.replace('_', '-')}@e2e.paymesh.test`;
}

/** State written by the global setup and read by the tests. */
export interface LocalState {
  baseURL: string;
  tenantId: string;
  secretKey: string;
  publishableKey: string;
  sandboxConnectionId: string;
  /** Local HTTP receiver for webhook endpoints created by the tests. */
  receiverURL: string;
  /** Playwright storage state (session cookie) per role. */
  storageState: Record<Role, string>;
}

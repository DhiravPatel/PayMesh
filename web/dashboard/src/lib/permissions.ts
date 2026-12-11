import type { Environment, Role } from '../api/types';
import { useSession } from './session';

/**
 * Client-side mirror of the RBAC matrix (spec 09 §9.4). Used only to hide/disable controls;
 * the server is authoritative and returns 403 permission_denied regardless.
 */
export type Permission =
  | 'payments:view'
  | 'payments:manage'
  | 'customers:manage'
  | 'customers:read_pii'
  | 'customers:export_data'
  | 'refunds:create'
  | 'payment_links:manage'
  | 'mandates:manage'
  | 'disputes:answer'
  | 'connections:manage'
  | 'routing:manage'
  | 'webhooks:manage'
  | 'api_keys:manage'
  | 'reconciliation:resolve'
  | 'exports'
  | 'users:manage'
  | 'audit:view'
  | 'tenant:dangerous';

type Grant = true | 'test_only' | 'limited';

const MATRIX: Record<Permission, Partial<Record<string, Grant>>> = {
  'payments:view': { owner: true, admin: true, developer: true, finance: true, support: true, read_only: true, auditor: true },
  'payments:manage': { owner: true, admin: true, developer: 'test_only', finance: true },
  'customers:manage': { owner: true, admin: true, developer: 'test_only' },
  // Unmasked personal data of customers and invoice buyers (expand[]=customer_pii).
  'customers:read_pii': { owner: true, admin: true, finance: true, support: true },
  // Export everything held about one customer, in clear (exports:write and customers:read_pii).
  'customers:export_data': { owner: true, admin: true, finance: true },
  'refunds:create': { owner: true, admin: true, developer: 'test_only', finance: true, support: 'limited' },
  'payment_links:manage': { owner: true, admin: true, developer: 'test_only', finance: true },
  'mandates:manage': { owner: true, admin: true, developer: 'test_only', finance: true },
  'disputes:answer': { owner: true, admin: true, finance: true, support: true },
  'connections:manage': { owner: true, admin: true, developer: 'test_only' },
  'routing:manage': { owner: true, admin: true, developer: 'test_only' },
  'webhooks:manage': { owner: true, admin: true, developer: true },
  'api_keys:manage': { owner: true, admin: true, developer: 'test_only' },
  'reconciliation:resolve': { owner: true, admin: true, finance: true },
  exports: { owner: true, admin: true, finance: true, auditor: true },
  'users:manage': { owner: true, admin: true },
  'audit:view': { owner: true, admin: true, auditor: true },
  // Enable parallel-on-unknown / auto-refund duplicates (owner only).
  'tenant:dangerous': { owner: true },
};

export function can(role: Role | null, permission: Permission, env: Environment): boolean {
  if (!role) return false;
  const grant = MATRIX[permission][role];
  if (!grant) return false;
  if (grant === 'test_only') return env === 'test';
  return true; // 'limited' is enforced server-side (e.g. support refund limit)
}

export function useCan(permission: Permission): boolean {
  const { role, environment } = useSession();
  return can(role, permission, environment);
}

export const ROLES = ['owner', 'admin', 'developer', 'finance', 'support', 'read_only', 'auditor'] as const;

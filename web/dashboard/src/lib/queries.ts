import { useQuery } from '@tanstack/react-query';
import { connections, tenant as tenantApi } from '../api/endpoints';
import { fetchAllPages } from '../api/pagination';
import type { Connection } from '../api/types';

/** All provider connections of the current tenant/environment (bounded), for selects and labels. */
export function useConnections() {
  const q = useQuery({
    queryKey: ['connections', 'all'],
    queryFn: () => fetchAllPages<Connection>((c) => connections.list(c)),
    staleTime: 60_000,
  });
  const byId = new Map((q.data ?? []).map((c) => [c.id, c]));
  return {
    ...q,
    list: q.data ?? [],
    name: (id?: string | null) => (id ? (byId.get(id)?.display_name ?? id) : '—'),
    options: (q.data ?? []).map((c) => ({ value: c.id, label: `${c.display_name} (${c.provider})` })),
  };
}

export const CURRENCIES = ['INR', 'USD', 'EUR', 'GBP', 'SGD', 'AED', 'JPY', 'KWD', 'BHD', 'AUD', 'CAD'];
export const METHODS = ['upi', 'card', 'netbanking', 'wallet', 'emi', 'bnpl', 'bank_transfer'];
export const PAYMENT_STATUSES = [
  'created',
  'requires_review',
  'requires_customer_action',
  'processing',
  'authorized',
  'succeeded',
  'failed',
  'cancelled',
  'expired',
];

/** Current tenant (settings, default currency). Readable by every role. */
export function useTenant() {
  return useQuery({ queryKey: ['tenant'], queryFn: tenantApi.get, staleTime: 300_000 });
}

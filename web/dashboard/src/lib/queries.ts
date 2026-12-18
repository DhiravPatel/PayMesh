import { useQuery } from '@tanstack/react-query';
import { connections, tenant as tenantApi } from '../api/endpoints';
import { fetchAllPages } from '../api/pagination';
import type { Connection } from '../api/types';
import { dayStart } from './format';

/** All provider connections of the current tenant/environment (bounded), for selects and labels. */
export function useConnections(enabled = true) {
  const q = useQuery({
    queryKey: ['connections', 'all'],
    queryFn: () => fetchAllPages<Connection>((c) => connections.list(c)),
    staleTime: 60_000,
    enabled,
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
export const METHODS = ['upi', 'card', 'netbanking', 'wallet', 'emi', 'bnpl', 'paylater', 'bank_transfer', 'international_apm'];
export const REFUND_REASONS = ['requested_by_customer', 'duplicate', 'fraudulent', 'order_cancelled', 'other'];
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

const browserZone = Intl.DateTimeFormat().resolvedOptions().timeZone;

/** Date filters count days in the account's time zone, like "today" on Home. */
export function useDays() {
  const tenant = useTenant();
  const tz = tenant.data?.timezone || 'UTC';
  return {
    tz,
    ready: !tenant.isPending,
    start: (day: string) => dayStart(day, tz),
    /** The end of the day, not included: the start of the next one. */
    end: (day: string) => dayStart(day, tz, 1),
    /** Only worth saying when this computer is elsewhere. */
    hint: tz === browserZone ? undefined : `Days in ${tz}`,
  };
}

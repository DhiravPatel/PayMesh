import { useQuery } from '@tanstack/react-query';
import { reportSchedules } from '../../api/endpoints';
import type { ReportKind, ReportRecipient } from '../../api/types';

/** "Ann Shah (ann@example.com)", or the address alone. */
export const memberLabel = (m: Pick<ReportRecipient, 'email' | 'name'>) => (m.name ? `${m.name} (${m.email})` : m.email);

/**
 * The active members who may receive a kind of report (GET /v1/admin/report_recipients, exports:write).
 * Every role reads a summary, so the summary's list is every active member.
 */
export function useRecipients(kind: ReportKind, enabled = true) {
  const q = useQuery({
    queryKey: ['report_recipients', kind],
    queryFn: () => reportSchedules.recipients(kind),
    enabled,
    staleTime: 60_000,
  });
  const list = q.data?.data ?? [];
  return { ...q, list, byId: (id: string) => list.find((m) => m.id === id) };
}

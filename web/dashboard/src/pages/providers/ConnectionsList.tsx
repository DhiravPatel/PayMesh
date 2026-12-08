import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { connections } from '../../api/endpoints';
import type { BreakerState, Connection } from '../../api/types';
import { Badge, MaturityBadge, StatusBadge } from '../../components/Badge';
import { PageHeader } from '../../components/Misc';
import { EmptyState, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { CheckBadge } from './ConnectionCheck';
import { humanize } from '../../lib/format';
import { useConnections } from '../../lib/queries';
import { useCan } from '../../lib/permissions';
import { useSession } from '../../lib/session';

const SEVERITY: Record<string, number> = { closed: 0, forced_closed: 0, degraded: 1, half_open: 2, open: 3, forced_open: 3 };

export function worstState(states: BreakerState[]): BreakerState | null {
  if (states.length === 0) return null;
  return states.reduce((a, b) => ((SEVERITY[b] ?? 1) > (SEVERITY[a] ?? 1) ? b : a));
}

function HealthCell({ connection }: { connection: Connection }) {
  const q = useQuery({
    queryKey: ['connections', 'health', connection.id],
    queryFn: () => connections.health(connection.id),
    refetchInterval: 30_000,
  });
  if (q.isPending) return <span className="muted">Loading…</span>;
  if (q.isError) return <Badge tone="neutral">Health unavailable</Badge>;
  const worst = worstState(q.data.methods.map((m) => m.state));
  if (!worst) return <Badge tone="neutral">No traffic yet</Badge>;
  const unhealthy = q.data.methods.filter((m) => (SEVERITY[m.state] ?? 0) > 0).map((m) => m.method);
  return (
    <span>
      <StatusBadge status={worst} label={worst === 'closed' ? 'Healthy' : humanize(worst)} />
      {unhealthy.length > 0 && <span className="small"> ({unhealthy.join(', ')})</span>}
    </span>
  );
}

export default function ConnectionsList() {
  const conns = useConnections();
  const { environment } = useSession();
  const canManage = useCan('connections:manage');
  return (
    <>
      <PageHeader
        title="Providers"
        subtitle={`Provider connections in ${environment} mode`}
        actions={
          canManage && (
            <Link to="/providers/new" className="btn btn--primary">
              Add connection
            </Link>
          )
        }
      />
      <QueryState
        query={conns}
        isEmpty={conns.list.length === 0}
        empty={
          <EmptyState
            title="No provider connections"
            action={
              canManage && (
                <Link to="/providers/new" className="btn btn--primary">
                  Add your first connection
                </Link>
              )
            }
          >
            Connect a payment provider account to start routing payments.
          </EmptyState>
        }
      >
        <Table
          caption="Provider connections"
          captionHidden
          rows={conns.list}
          rowKey={(c) => c.id}
          columns={[
            { header: 'Connection', cell: (c) => <Link to={`/providers/${c.id}`}>{c.display_name}</Link> },
            { header: 'Provider', cell: (c) => c.provider },
            { header: 'Status', cell: (c) => <StatusBadge status={c.status} /> },
            { header: 'Health', cell: (c) => <HealthCell connection={c} /> },
            { header: 'Check', cell: (c) => <CheckBadge connection={c} /> },
            { header: 'Adapter maturity', cell: (c) => <MaturityBadge maturity={c.adapter?.maturity} /> },
            { header: 'Methods', cell: (c) => c.enabled_methods.map(humanize).join(', '), priority: 'low' },
            { header: 'Currencies', cell: (c) => c.currencies.join(', '), priority: 'low' },
          ]}
        />
      </QueryState>
    </>
  );
}

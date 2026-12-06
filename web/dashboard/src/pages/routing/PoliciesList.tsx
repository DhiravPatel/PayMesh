import { Link } from 'react-router-dom';
import { routing } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { RoutingPolicy } from '../../api/types';
import { Badge } from '../../components/Badge';
import { PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useSession } from '../../lib/session';

export default function PoliciesList() {
  const { environment } = useSession();
  const canManage = useCan('routing:manage');
  const list = useCursorList<RoutingPolicy>(['routing', 'list'], (c) => routing.list(c));
  return (
    <>
      <PageHeader
        title="Routing"
        subtitle={`Routing policies for ${environment} mode. Activation creates an immutable version.`}
        actions={
          <>
            <Link to="/routing/decisions" className="btn btn--secondary">
              Decision log
            </Link>
            {canManage && (
              <Link to="/routing/new" className="btn btn--primary">
                New policy
              </Link>
            )}
          </>
        }
      />
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          <EmptyState title="No routing policies">
            Without a policy PayMesh routes to the lowest-cost eligible connection. Create a policy to control routing.
          </EmptyState>
        }
      >
        <Table
          caption="Routing policies"
          captionHidden
          rows={list.items}
          rowKey={(p) => p.id}
          columns={[
            { header: 'Policy', cell: (p) => <Link to={`/routing/${p.id}`}>{p.name}</Link> },
            { header: 'Active version', cell: (p) => (p.active_version ? <Badge tone="success">v{p.active_version}</Badge> : <Badge tone="neutral">Not active</Badge>) },
            { header: 'Versions', align: 'right', cell: (p) => p.versions?.length ?? 0 },
            { header: 'Rules', align: 'right', cell: (p) => p.draft?.rules?.length ?? 0 },
            { header: 'Description', cell: (p) => p.description ?? p.draft?.description ?? '—', priority: 'low' },
            { header: 'Created', cell: (p) => formatDateTime(p.created_at) },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

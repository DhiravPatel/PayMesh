import { Link } from 'react-router-dom';
import { reportSchedules } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { ReportSchedule } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useTenant } from '../../lib/queries';
import { formatInZone, kindLabel, scheduleWords } from './schedule';

export default function ReportsList() {
  const canManage = useCan('exports');
  const tz = useTenant().data?.timezone || 'UTC';
  const list = useCursorList<ReportSchedule>(['report_schedules', 'list'], (c) => reportSchedules.list(c));
  const create = canManage && (
    <Link to="/reports/new" className="btn btn--primary">
      Schedule a report
    </Link>
  );

  return (
    <>
      <PageHeader title="Reports" subtitle="Summaries and exports e-mailed to members of the account on a schedule." actions={create} />
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          <EmptyState title="No reports yet" action={create}>
            <p>
              A report is e-mailed every day, week or month to the members you choose. A summary gives sales, refunds, disputes, customers, payment methods and failures. An
              export makes a file of your records, to download here after signing in.
            </p>
            {!canManage && <p>Owners, admins, finance and auditors can schedule reports.</p>}
          </EmptyState>
        }
      >
        <Table
          caption="Reports"
          captionHidden
          rows={list.items}
          rowKey={(s) => s.id}
          columns={[
            { header: 'Report', cell: (s) => <Link to={`/reports/${s.id}`}>{s.name}</Link> },
            { header: 'Kind', cell: (s) => kindLabel(s.kind) },
            { header: 'Sent', cell: (s) => scheduleWords(s) },
            { header: 'Recipients', align: 'right', cell: (s) => formatCount(s.recipients.length) },
            { header: 'Status', cell: (s) => <StatusBadge status={s.status} /> },
            { header: 'Next report', cell: (s) => (s.status === 'paused' ? <span className="muted">Paused</span> : formatInZone(s.next_run_at, tz)), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
        <p className="muted small">Times are in the account&rsquo;s time zone, {tz}.</p>
      </QueryState>
    </>
  );
}

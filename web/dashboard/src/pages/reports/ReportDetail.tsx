import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { exportsApi, reportSchedules } from '../../api/endpoints';
import { describeError, isApiError } from '../../api/errors';
import { useCursorList } from '../../api/pagination';
import type { ReportRun, ReportSchedule } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import type { Tone } from '../../components/Icon';
import { Callout, DescriptionList, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { useToast } from '../../components/Toasts';
import { downloadExport } from '../../lib/exportFile';
import { formatCount, humanize, sentence } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { memberLabel, useRecipients } from './members';
import { coversWords, exportProblem, formatInZone, formatLabel, kindLabel, lastPeriodWords, objectsLabel, periodWords, scheduleWords } from './schedule';

const RUN_TONES: Record<string, Tone> = { pending: 'warning', sent: 'success', failed: 'danger' };

/** The page of a schedule: what it sends, when, to whom, and the reports it sent. The e-mail of an export links here. */
export default function ReportDetail() {
  const { id = '' } = useParams();
  const navigate = useNavigate();
  const canManage = useCan('exports');
  const tz = useTenant().data?.timezone || 'UTC';
  const [confirm, setConfirm] = useState<'send' | 'delete' | null>(null);
  const q = useQuery({ queryKey: ['report_schedules', 'detail', id], queryFn: () => reportSchedules.get(id) });
  const setStatus = useApiMutation({
    fn: (status: 'active' | 'paused', key) => reportSchedules.update(id, { status }, key),
    invalidate: [['report_schedules']],
    successMessage: (_, status) => (status === 'paused' ? 'Report paused.' : 'Report resumed.'),
  });
  const send = useApiMutation({
    fn: (_: void, key) => reportSchedules.send(id, key),
    invalidate: [['report_schedules', id, 'runs']],
    silentError: true,
    successMessage: 'Report on its way. It is listed below.',
  });
  const remove = useApiMutation({
    fn: (_: void) => reportSchedules.remove(id),
    invalidate: [['report_schedules']],
    silentError: true,
    successMessage: 'Report deleted.',
    onSuccess: () => navigate('/reports'),
  });

  if (q.isPending) return <Loading label="Loading report…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const s = q.data;
  const paused = s.status === 'paused';
  const n = s.recipients.length;

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/reports', label: 'Reports' }}
        title={
          <>
            {s.name} <StatusBadge status={s.status} />
          </>
        }
        subtitle={<Mono>{s.id}</Mono>}
        actions={
          canManage && (
            <>
              <Link to={`/reports/${s.id}/edit`} className="btn btn--secondary">
                Edit
              </Link>
              <Button onClick={() => setStatus.mutate(paused ? 'active' : 'paused')} loading={setStatus.isPending}>
                {paused ? 'Resume' : 'Pause'}
              </Button>
              <Button variant="primary" onClick={() => setConfirm('send')}>
                Send now
              </Button>
              <Button variant="danger" onClick={() => setConfirm('delete')}>
                Delete
              </Button>
            </>
          )
        }
      />
      <Details schedule={s} tz={tz} />
      <Runs schedule={s} tz={tz} />

      <ConfirmDialog
        open={confirm === 'send'}
        title="Send this report now?"
        tone="primary"
        confirmLabel="Send now"
        effect={
          <>
            <p>
              PayMesh e-mails the {s.kind === 'export' ? 'export' : 'summary'} for {lastPeriodWords(s.frequency, tz)} to {n === 1 ? 'its recipient' : `its ${n} recipients`} now. The schedule does not
              change.
            </p>
            <p className="muted small">At most 10 reports an hour can be sent this way.</p>
          </>
        }
        onConfirm={() =>
          send.mutateAsync().catch((e: unknown) => {
            // Too many sent: say so in the server's words, without the field.
            throw isApiError(e) && e.status === 429 ? new Error(sentence(e.message).replace(/([^.!?])$/, '$1.')) : e;
          })
        }
        onClose={() => setConfirm(null)}
      />
      <ConfirmDialog
        open={confirm === 'delete'}
        title="Delete this report?"
        confirmLabel="Delete report"
        effect={<p>No more reports are sent, and the list of reports sent is deleted with it. This cannot be undone.</p>}
        onConfirm={() => remove.mutateAsync()}
        onClose={() => setConfirm(null)}
      />
    </>
  );
}

function Details({ schedule: s, tz }: { schedule: ReportSchedule; tz: string }) {
  // Only members who may change reports may list who can receive them.
  const recipients = useRecipients(s.kind, useCan('exports'));
  const count = `${formatCount(s.recipients.length)} ${s.recipients.length === 1 ? 'member' : 'members'}`;
  const who = !recipients.data ? (
    count
  ) : (
    <ul className="plain-list">
      {s.recipients.map((r) => {
        const m = recipients.byId(r);
        return (
          <li key={r}>
            {m ? memberLabel(m) : (
              <>
                <Mono>{r}</Mono> <span className="muted">(can no longer receive it)</span>
              </>
            )}
          </li>
        );
      })}
    </ul>
  );
  return (
    <Section title="Details" id="report-details">
      {s.status === 'paused' && (
        <Callout tone="warning">
          <p>This report is paused: none is sent until it is resumed.</p>
        </Callout>
      )}
      <DescriptionList
        items={[
          ['Kind', s.kind === 'export' ? `Export of ${objectsLabel(s.objects)}, as ${formatLabel(s.format)}` : `${kindLabel(s.kind)}${s.currency ? ` in ${s.currency}` : ' in the account’s currency'}`],
          ['Sent', `${scheduleWords(s)} (${tz}). ${coversWords(s.frequency)}`],
          ['Next report', s.status === 'paused' ? 'Paused' : formatInZone(s.next_run_at, tz)],
          ['Recipients', who],
          ['Created', formatInZone(s.created_at, tz)],
        ]}
      />
    </Section>
  );
}

function Runs({ schedule: s, tz }: { schedule: ReportSchedule; tz: string }) {
  const canDownload = useCan('exports');
  const list = useCursorList<ReportRun>(['report_schedules', s.id, 'runs'], (c) => reportSchedules.runs(s.id, c), {
    refetchInterval: (page) => (page?.data.some((r) => r.status === 'pending') ? 5000 : false),
  });
  const isExport = s.kind === 'export';
  return (
    <Section title="Reports sent" id="report-runs">
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="None sent yet">{s.status === 'paused' ? 'Resume the report to send it again.' : `The first is sent ${formatInZone(s.next_run_at, tz)}.`}</EmptyState>}>
        <Table
          caption="Reports sent"
          captionHidden
          rows={list.items}
          rowKey={(r) => r.id}
          columns={[
            {
              header: 'Period',
              cell: (r) => (
                <>
                  {periodWords(r.period_from, r.period_to, tz)}
                  {r.manual && <div className="muted small">Sent with Send now</div>}
                </>
              ),
            },
            { header: 'Sent', cell: (r) => formatInZone(r.sent_at, tz) },
            { header: 'Status', cell: (r) => <Badge tone={RUN_TONES[r.status] ?? 'neutral'}>{humanize(r.status)}</Badge> },
            { header: 'Recipients', align: 'right', cell: (r) => (r.status === 'sent' ? formatCount(r.recipients) : '—') },
            { header: 'Problem', cell: (r) => (r.error ? sentence(r.error) : ''), priority: 'low' },
            ...(isExport
              ? [
                  {
                    header: <span className="sr-only">Download</span>,
                    cell: (r: ReportRun) =>
                      r.status !== 'sent' || !r.export_id ? null : canDownload ? (
                        <RunDownload run={r} exportId={r.export_id} tz={tz} />
                      ) : (
                        <span className="muted small">Your role cannot download exports.</span>
                      ),
                  },
                ]
              : []),
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} label="Pages of reports sent" />
        <p className="muted small">Times are in the account&rsquo;s time zone, {tz}.</p>
      </QueryState>
    </Section>
  );
}

/** Downloads the export of a report, after checking that it can still be downloaded. */
function RunDownload({ run, exportId, tz }: { run: ReportRun; exportId: string; tz: string }) {
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const [note, setNote] = useState<string | null>(null);
  const download = async () => {
    setBusy(true);
    setNote(null);
    try {
      const e = await exportsApi.get(exportId);
      const problem = exportProblem(e, tz);
      if (problem) setNote(problem);
      else await downloadExport(e);
    } catch (e) {
      if (isApiError(e) && e.status === 404) setNote('This export is no longer kept. It cannot be downloaded any more.');
      else toast.error(describeError(e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="run-download">
      <Button size="sm" onClick={() => void download()} loading={busy} aria-label={`Download the export for ${periodWords(run.period_from, run.period_to, tz)}`}>
        Download
      </Button>
      <span role="status" className="small">
        {note}
      </span>
    </div>
  );
}

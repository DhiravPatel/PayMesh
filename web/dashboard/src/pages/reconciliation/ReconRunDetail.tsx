import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { reconciliation } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { ReconResolution, ReconciliationItem } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { SelectField, TextAreaField, TextField } from '../../components/Field';
import { Callout, DescriptionList, JsonViewer, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useConnections } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { runOrigin, runPeriod } from './ReconRunsList';

export const RESOLUTIONS: { value: ReconResolution; label: string; effect: string }[] = [
  { value: 'accept_provider', label: 'Accept provider record', effect: 'PayMesh submits an observation (source = manual, your user ID) so the PayMesh record matches the provider. If that implies a state change (e.g. a late success) it goes through the state machine and emits events.' },
  { value: 'accept_paymesh', label: 'Accept PayMesh record', effect: 'The PayMesh record is kept as correct; the provider’s figure is treated as their error. No PayMesh records change.' },
  { value: 'link_to_attempt', label: 'Link to an attempt', effect: 'The provider transaction is linked to the given attempt; an unknown attempt is resolved through the state machine.' },
  { value: 'write_off', label: 'Write off', effect: 'The difference is written off. No PayMesh records change; the write-off appears in settlement summaries.' },
  { value: 'ignore', label: 'Ignore', effect: 'The item is closed without action. No PayMesh records change.' },
];

export default function ReconRunDetail() {
  const { id = '' } = useParams();
  const conns = useConnections();
  const canResolve = useCan('reconciliation:resolve');
  const [outcome, setOutcome] = useState('');
  const [resolving, setResolving] = useState<ReconciliationItem | null>(null);
  const [resolution, setResolution] = useState<ReconResolution>('accept_provider');
  const [note, setNote] = useState('');
  const [attemptId, setAttemptId] = useState('');
  const q = useQuery({
    queryKey: ['recon', 'run', id],
    queryFn: () => reconciliation.run(id),
    refetchInterval: (query) => (query.state.data && ['queued', 'running'].includes(query.state.data.status) ? 5000 : false),
  });
  // The status is part of the key: a run has its items when it is done.
  const items = useCursorList<ReconciliationItem>(['recon', 'items', id, outcome, q.data?.status], (c) => reconciliation.items(id, { ...c, outcome: outcome || undefined }), {
    enabled: q.isSuccess,
  });
  const resolve = useApiMutation({
    fn: (v: { itemId: string; resolution: ReconResolution; note: string; attempt_id?: string }, key) =>
      reconciliation.resolve(v.itemId, { resolution: v.resolution, note: v.note, ...(v.attempt_id ? { attempt_id: v.attempt_id } : {}) }, key),
    invalidate: [['recon']],
    silentError: true,
    successMessage: 'Item resolved (audited).',
  });

  if (q.isPending) return <Loading label="Loading run…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const r = q.data;
  const counts = Object.entries(r.summary?.counts ?? {}).sort((a, b) => (a[0] === 'matched' ? 1 : b[0] === 'matched' ? -1 : b[1] - a[1]));
  const cur = r.summary?.currency ?? conns.list.find((c) => c.id === r.connection_id)?.currencies[0];
  const res = RESOLUTIONS.find((x) => x.value === resolution)!;
  const noteValid = note.trim().length >= 3;
  const attemptValid = resolution !== 'link_to_attempt' || /^att_/.test(attemptId.trim());

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/reconciliation', label: 'Reconciliation' }}
        title={<>Run <StatusBadge status={r.status} /></>}
        subtitle={<><Mono>{r.id}</Mono> · {conns.name(r.connection_id)} · {runPeriod(r)}</>}
      />
      <Section title="Summary" id="run-summary">
        <DescriptionList
          items={[
            ['Source', r.source === 'file' ? `File ${r.file_id ?? ''}` : 'Provider API'],
            r.origin ? ['Origin', r.origin === 'provider_report' ? 'Provider report (announced by the provider, imported by PayMesh)' : runOrigin(r.origin)] : null,
            ['Created', formatDateTime(r.created_at)],
            ['Completed', formatDateTime(r.completed_at)],
            r.summary && cur ? ['Net settled', <Money key="n" amount={r.summary.net_settled} currency={cur} />] : null,
            r.summary && cur ? ['Fees (actual)', <Money key="fa" amount={r.summary.fees_actual} currency={cur} />] : null,
            r.summary && cur ? ['Fees (estimated from your fee schedules)', <Money key="fe" amount={r.summary.fees_estimated} currency={cur} />] : null,
          ]}
        />
        {r.status !== 'completed' && r.status !== 'failed' && <Callout tone="info">This run is {r.status}. The page refreshes automatically.</Callout>}
        {!!r.summary?.unreadable && (
          <Callout tone="warning">
            {formatCount(r.summary.unreadable)} provider {r.summary.unreadable === 1 ? 'record' : 'records'} could not be read and {r.summary.unreadable === 1 ? 'was' : 'were'} left out. The payments concerned can show up as missing at the provider.
          </Callout>
        )}
      </Section>

      <Section title="Outcomes" id="run-outcomes">
        {counts.length === 0 ? (
          <p>No outcome counts yet.</p>
        ) : (
          <div className="outcome-filters" role="group" aria-label="Filter items by outcome">
            <Button size="sm" variant={outcome === '' ? 'primary' : 'secondary'} aria-pressed={outcome === ''} onClick={() => setOutcome('')}>
              All
            </Button>
            {counts.map(([o, n]) => (
              <Button key={o} size="sm" variant={outcome === o ? 'primary' : 'secondary'} aria-pressed={outcome === o} onClick={() => setOutcome(o)}>
                {humanize(o)}: {formatCount(n)}
                {r.summary?.amounts?.[o] !== undefined && cur ? (
                  <>
                    {' '}
                    (<Money amount={r.summary.amounts[o]} currency={cur} />)
                  </>
                ) : null}
              </Button>
            ))}
          </div>
        )}
      </Section>

      <Section title={`Items${outcome ? `: ${humanize(outcome)}` : ''}`} id="run-items">
        <QueryState query={items} isEmpty={items.items.length === 0} empty={<EmptyState title="No items for this outcome" />}>
          <Table
            caption="Reconciliation items"
            captionHidden
            rows={items.items}
            rowKey={(i) => i.id}
            columns={[
              { header: 'Item', cell: (i) => <Mono>{i.id}</Mono> },
              { header: 'Outcome', cell: (i) => <StatusBadge status={i.outcome === 'matched' ? 'matched' : 'review'} label={humanize(i.outcome)} /> },
              {
                header: 'PayMesh object',
                cell: (i) =>
                  i.paymesh_object_id ? (
                    i.paymesh_object_type === 'payment' ? (
                      <Link to={`/payments/${i.paymesh_object_id}`} className="mono">{i.paymesh_object_id}</Link>
                    ) : i.paymesh_object_type === 'refund' ? (
                      <Link to={`/refunds/${i.paymesh_object_id}`} className="mono">{i.paymesh_object_id}</Link>
                    ) : (
                      <Mono>{i.paymesh_object_id}</Mono>
                    )
                  ) : (
                    '—'
                  ),
              },
              { header: 'Details', cell: (i) => <JsonViewer value={i.details} label="Details" collapsed /> },
              {
                header: 'Resolution',
                cell: (i) =>
                  i.resolution ? (
                    <span className="small">
                      <Badge tone="success">{humanize(i.resolution)}</Badge> by {i.resolved_by} {formatDateTime(i.resolved_at)}
                      {i.note ? <><br />“{i.note}”</> : null}
                    </span>
                  ) : canResolve && i.outcome !== 'matched' ? (
                    <Button size="sm" onClick={() => { setResolving(i); setNote(''); setAttemptId(''); setResolution('accept_provider'); }}>
                      Resolve
                    </Button>
                  ) : (
                    <Badge tone="warning">Open</Badge>
                  ),
              },
            ]}
          />
          <Pagination page={items.page} hasPrev={items.hasPrev} hasNext={items.hasNext} onPrev={items.prev} onNext={items.next} isFetching={items.isFetching} />
        </QueryState>
      </Section>

      <ConfirmDialog
        open={resolving !== null}
        onClose={() => setResolving(null)}
        title="Resolve reconciliation item"
        tone="primary"
        confirmLabel="Resolve item"
        confirmDisabled={!noteValid || !attemptValid}
        onConfirm={() =>
          resolve.mutateAsync({ itemId: resolving!.id, resolution, note: note.trim(), ...(resolution === 'link_to_attempt' ? { attempt_id: attemptId.trim() } : {}) })
        }
        effect={
          <p>
            Item <code>{resolving?.id}</code> ({humanize(resolving?.outcome)}): {res.effect} The resolution is audited with your note.
          </p>
        }
      >
        <SelectField label="Resolution" value={resolution} onChange={(e) => setResolution(e.target.value as ReconResolution)} options={RESOLUTIONS} />
        {resolution === 'link_to_attempt' && (
          <TextField label="Attempt ID" placeholder="att_…" value={attemptId} onChange={(e) => setAttemptId(e.target.value)} error={attemptValid ? null : 'Enter an attempt ID (att_…)'} required />
        )}
        <TextAreaField label="Note (required)" rows={3} value={note} onChange={(e) => setNote(e.target.value)} error={note && !noteValid ? 'Write a short note explaining the resolution' : null} required />
      </ConfirmDialog>
    </>
  );
}

import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useNavigate } from 'react-router-dom';
import { files, reconciliation } from '../../api/endpoints';
import type { CreateReconRunInput } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { ReconciliationRun } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { Callout, Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { Tabs } from '../../components/Tabs';
import { formatDateTime, formatCount, formatPeriod, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useConnections, useDays } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { describeError } from '../../api/errors';

const DISCREPANCY = (r: ReconciliationRun) =>
  Object.entries(r.summary?.counts ?? {}).reduce((s, [k, v]) => (k === 'matched' ? s : s + v), 0);

/** A run covers whole UTC days; the last one is included. */
export const runPeriod = (r: ReconciliationRun) => formatPeriod(r.period_start, new Date(Date.parse(r.period_end) + 86_400_000).toISOString(), 'UTC');

const ORIGINS: Record<string, string> = { manual: 'Manual', scheduled: 'Daily schedule', provider_report: 'Provider report' };

/** Who started a run; `provider_report`: a report the provider announced, which PayMesh downloaded and imported. */
export const runOrigin = (origin?: string) => (origin ? (ORIGINS[origin] ?? humanize(origin)) : '—');

function RunsTab() {
  const conns = useConnections();
  const canResolve = useCan('reconciliation:resolve');
  const navigate = useNavigate();
  const [connectionId, setConnectionId] = useState('');
  const filters = { connection_id: connectionId || undefined };
  const list = useCursorList<ReconciliationRun>(['recon', 'runs', filters], (c) => reconciliation.runs({ ...filters, ...c }));
  const [open, setOpen] = useState(false);
  const [form, setForm] = useState({ connection_id: '', source: 'provider_api' as 'provider_api' | 'file', start: '', end: '' });
  const [file, setFile] = useState<File | null>(null);
  const [error, setError] = useState<string | null>(null);

  const upload = useApiMutation({ fn: (f: File, key) => files.upload(f, 'reconciliation', key), silentError: true });
  const create = useApiMutation({
    fn: (body: CreateReconRunInput, key) => reconciliation.createRun(body, key),
    invalidate: [['recon']],
    silentError: true,
    successMessage: 'Reconciliation run queued.',
    onSuccess: (r) => navigate(`/reconciliation/${r.id}`),
  });

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    if (!form.connection_id || !form.start || !form.end) return setError('Connection and period are required.');
    if (form.end < form.start) return setError('The period end must be on or after the start.');
    if (form.source === 'file' && !file) return setError('Choose a settlement/transaction file to upload.');
    try {
      let fileId: string | undefined;
      if (form.source === 'file' && file) fileId = (await upload.mutateAsync(file)).id;
      await create.mutateAsync({
        connection_id: form.connection_id,
        source: form.source,
        period_start: `${form.start}T00:00:00Z`,
        period_end: `${form.end}T00:00:00Z`,
        ...(fileId ? { file_id: fileId } : {}),
      });
      setOpen(false);
    } catch (err) {
      setError(describeError(err));
    }
  };

  return (
    <>
      <div className="toolbar">
        <SelectField label="Connection" value={connectionId} onChange={(e) => setConnectionId(e.target.value)} placeholder="All connections" options={conns.options} />
        {canResolve && (
          <Button variant="primary" onClick={() => setOpen(true)}>
            New run
          </Button>
        )}
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No reconciliation runs">Runs are scheduled daily per connection; you can also start one manually.</EmptyState>}>
        <Table
          caption="Reconciliation runs"
          captionHidden
          rows={list.items}
          rowKey={(r) => r.id}
          columns={[
            { header: 'Run', cell: (r) => <Link to={`/reconciliation/${r.id}`} className="mono">{r.id}</Link> },
            { header: 'Connection', cell: (r) => conns.name(r.connection_id) },
            { header: 'Period', cell: (r) => runPeriod(r) },
            { header: 'Source', cell: (r) => (r.source === 'file' ? 'File upload' : 'Provider API') },
            { header: 'Origin', cell: (r) => runOrigin(r.origin), priority: 'low' },
            { header: 'Status', cell: (r) => <StatusBadge status={r.status} /> },
            { header: 'Discrepancies', align: 'right', cell: (r) => (r.summary ? formatCount(DISCREPANCY(r)) : '—') },
            { header: 'Created', cell: (r) => formatDateTime(r.created_at), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>

      <Dialog open={open} onClose={() => setOpen(false)} title="New reconciliation run" busy={upload.isPending || create.isPending}>
        <form onSubmit={submit} className="form">
          <SelectField label="Connection" value={form.connection_id} onChange={(e) => setForm({ ...form, connection_id: e.target.value })} placeholder="Select…" options={conns.options} required />
          <SelectField
            label="Source"
            value={form.source}
            onChange={(e) => setForm({ ...form, source: e.target.value as 'provider_api' | 'file' })}
            options={[
              { value: 'provider_api', label: 'Provider API (pull reports)' },
              { value: 'file', label: 'Upload a provider file' },
            ]}
          />
          {form.source === 'file' && (
            <div className="field">
              <label htmlFor="recon-file" className="field__label">
                Provider settlement / transaction file *
              </label>
              <input id="recon-file" type="file" accept=".csv,.tsv,.txt" required onChange={(e) => setFile(e.target.files?.[0] ?? null)} aria-describedby="recon-file-hint" />
              <p id="recon-file-hint" className="field__hint">Adyen’s settlement details report as it is, or a CSV file in the layout of the payouts guide. Max 1 MiB.</p>
            </div>
          )}
          <div className="grid-2">
            <TextField label="Period start" hint="Days in UTC" type="date" value={form.start} onChange={(e) => setForm({ ...form, start: e.target.value })} required />
            <TextField label="Period end (inclusive)" hint="Days in UTC" type="date" value={form.end} onChange={(e) => setForm({ ...form, end: e.target.value })} required />
          </div>
          {error && <p className="form-error" role="alert">{error}</p>}
          <div className="form-actions">
            <Button onClick={() => setOpen(false)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={upload.isPending || create.isPending}>
              {upload.isPending ? 'Uploading…' : 'Start run'}
            </Button>
          </div>
        </form>
      </Dialog>
    </>
  );
}

function FeeAuditTab() {
  const days = useDays();
  const conns = useConnections();
  const [f, setF] = useState({ connection_id: '', from: '', to: '' });
  const params = { connection_id: f.connection_id || undefined, from: days.start(f.from), to: days.end(f.to) };
  const q = useQuery({ queryKey: ['recon', 'fee_audit', params], queryFn: () => reconciliation.feeAudit(params) });
  return (
    <>
      <Callout tone="info">Estimated fees come from your configured fee schedules; actual fees come from provider reports after reconciliation.</Callout>
      <div className="filters__form filters__form--inline">
        <SelectField label="Connection" value={f.connection_id} onChange={(e) => setF({ ...f, connection_id: e.target.value })} placeholder="All connections" options={conns.options} />
        <TextField label="From" hint={days.hint} type="date" value={f.from} onChange={(e) => setF({ ...f, from: e.target.value })} />
        <TextField label="To" hint={days.hint} type="date" value={f.to} onChange={(e) => setF({ ...f, to: e.target.value })} />
      </div>
      <QueryState query={q} isEmpty={(q.data?.rows.length ?? 0) === 0} empty={<EmptyState title="No reconciled fees in this period" />}>
        <Table
          caption="Fee audit: actual vs estimated fees"
          rows={q.data?.rows ?? []}
          rowKey={(r, i) => `${r.connection_id}-${r.method}-${i}`}
          columns={[
            { header: 'Connection', cell: (r) => conns.name(r.connection_id) },
            { header: 'Method', cell: (r) => r.method },
            { header: 'Transactions', align: 'right', cell: (r) => formatCount(r.n) },
            { header: 'Actual fees', align: 'right', cell: (r) => (r.currency ? <Money amount={r.actual_fees} currency={r.currency} /> : r.actual_fees) },
            { header: 'Estimated fees', align: 'right', cell: (r) => (r.currency ? <Money amount={r.estimated_fees} currency={r.currency} /> : r.estimated_fees) },
            {
              header: 'Drift',
              align: 'right',
              cell: (r) => (
                <>
                  {r.currency ? <Money amount={r.drift} currency={r.currency} /> : r.drift} {r.drift !== 0 && <StatusBadge status={r.drift > 0 ? 'pending' : 'succeeded'} label={r.drift > 0 ? 'Higher than expected' : 'Lower than expected'} />}
                </>
              ),
            },
          ]}
        />
      </QueryState>
    </>
  );
}

export default function ReconRunsList() {
  const [tab, setTab] = useState('runs');
  return (
    <>
      <PageHeader title="Reconciliation" subtitle="Compare PayMesh records with provider reports and settlements." />
      <Tabs
        label="Reconciliation"
        value={tab}
        onChange={setTab}
        items={[
          { id: 'runs', label: 'Runs', content: <RunsTab /> },
          { id: 'fees', label: 'Fee audit', content: <FeeAuditTab /> },
        ]}
      />
    </>
  );
}

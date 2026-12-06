import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, Navigate, useNavigate, useParams } from 'react-router-dom';
import { events, requestLogs, sandbox } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { PayMeshEvent, RequestLog } from '../../api/types';
import { Badge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { Callout, DescriptionList, JsonViewer, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { Tabs } from '../../components/Tabs';
import { dateInputToIso, formatDateTime, formatMs } from '../../lib/format';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { ALL_EVENT_TYPES } from '../webhooks/EventPicker';
import { ApiKeysTab } from './ApiKeysTab';

const TABS = ['api-keys', 'events', 'logs', 'sandbox'] as const;

function EventsTab() {
  const [type, setType] = useState('');
  const [from, setFrom] = useState('');
  const [to, setTo] = useState('');
  const filters = { type: type || undefined, 'created[gte]': dateInputToIso(from), 'created[lt]': to ? dateInputToIso(to, true) : undefined };
  const list = useCursorList<PayMeshEvent>(['events', 'list', filters], (c) => events.list({ ...filters, ...c }));
  return (
    <>
      <div className="filters__form filters__form--inline" role="search" aria-label="Event filters">
        <SelectField label="Type" value={type} onChange={(e) => setType(e.target.value)} placeholder="All types" options={ALL_EVENT_TYPES} />
        <TextField label="From" type="date" value={from} onChange={(e) => setFrom(e.target.value)} />
        <TextField label="To" type="date" value={to} onChange={(e) => setTo(e.target.value)} />
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No events">Events are retained for 30 days.</EmptyState>}>
        <Table
          caption="Events"
          captionHidden
          rows={list.items}
          rowKey={(e) => e.id}
          columns={[
            { header: 'Event', cell: (e) => <Link to={`/developers/events/${e.id}`} className="mono">{e.id}</Link> },
            { header: 'Type', cell: (e) => <code>{e.type}</code> },
            { header: 'Object', cell: (e) => <Mono>{String(e.data?.object?.id ?? '—')}</Mono>, priority: 'low' },
            { header: 'Created', cell: (e) => formatDateTime(e.created_at) },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

function LogsTab() {
  const [draft, setDraft] = useState({ method: '', status: '', path: '', request_id: '' });
  const [applied, setApplied] = useState(draft);
  const filters = Object.fromEntries(Object.entries(applied).filter(([, v]) => v)) as Record<string, string>;
  const list = useCursorList<RequestLog>(['request_logs', filters], (c) => requestLogs.list({ ...filters, ...c }));
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setApplied(draft);
  };
  return (
    <>
      <Callout tone="info">API request log, retained 7 days. Bodies are redacted (secrets, card data and personal data removed).</Callout>
      <form className="filters__form filters__form--inline" onSubmit={submit} aria-label="Request log filters">
        <SelectField label="Method" value={draft.method} onChange={(e) => setDraft({ ...draft, method: e.target.value })} placeholder="Any" options={['GET', 'POST', 'PUT', 'PATCH', 'DELETE']} />
        <SelectField
          label="Status"
          value={draft.status}
          onChange={(e) => setDraft({ ...draft, status: e.target.value })}
          placeholder="Any"
          options={[
            { value: '2xx', label: '2xx success' },
            { value: '4xx', label: '4xx client error' },
            { value: '5xx', label: '5xx server error' },
          ]}
        />
        <TextField label="Path contains" value={draft.path} onChange={(e) => setDraft({ ...draft, path: e.target.value })} />
        <TextField label="Request ID" value={draft.request_id} onChange={(e) => setDraft({ ...draft, request_id: e.target.value })} />
        <Button type="submit" variant="primary">
          Apply
        </Button>
      </form>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No requests match" />}>
        <Table
          caption="Request logs"
          captionHidden
          rows={list.items}
          rowKey={(l) => l.id}
          columns={[
            { header: 'Time', cell: (l) => formatDateTime(l.created_at) },
            { header: 'Request', cell: (l) => <><code>{l.method}</code> <span className="mono break">{l.path}</span></> },
            { header: 'Status', cell: (l) => <Badge tone={l.status >= 500 ? 'danger' : l.status >= 400 ? 'warning' : 'success'}>{l.status}</Badge> },
            { header: 'Duration', align: 'right', cell: (l) => formatMs(l.duration_ms), priority: 'low' },
            { header: 'Request ID', cell: (l) => <Mono>{l.request_id}</Mono>, priority: 'low' },
            {
              header: 'Bodies',
              cell: (l) => (
                <>
                  {l.request_body !== undefined && <JsonViewer value={l.request_body} label="Request (redacted)" collapsed />}
                  {l.response_body !== undefined && <JsonViewer value={l.response_body} label="Response (redacted)" collapsed />}
                </>
              ),
            },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
    </>
  );
}

const DURATION_RE = /^\d+(s|m|h|d)$/;

function SandboxTab() {
  const { environment } = useSession();
  const clock = useQuery({ queryKey: ['sandbox', 'clock'], queryFn: sandbox.clock, enabled: environment === 'test' });
  const [duration, setDuration] = useState('10m');
  const [confirm, setConfirm] = useState(false);
  const advance = useApiMutation({
    fn: (d: string, key) => sandbox.advance(d, key),
    invalidate: [['sandbox'], ['payments']],
    silentError: true,
    successMessage: 'Sandbox clock advanced.',
  });
  if (environment !== 'test') return <Callout tone="info">Sandbox controls are only available in test mode.</Callout>;
  const valid = DURATION_RE.test(duration.trim());
  return (
    <Section title="Sandbox clock" id="sb-clock">
      <QueryState query={clock}>
        <DescriptionList
          items={[
            ['Sandbox time', formatDateTime(clock.data?.now)],
            clock.data?.offset_seconds !== undefined ? ['Offset from real time', `${clock.data.offset_seconds} s`] : null,
          ]}
        />
      </QueryState>
      <div className="filters__form filters__form--inline">
        <TextField
          label="Advance by"
          hint="e.g. 30s, 10m, 2h, 1d"
          value={duration}
          onChange={(e) => setDuration(e.target.value)}
          error={duration && !valid ? 'Use a number followed by s, m, h or d' : null}
        />
        <Button variant="primary" disabled={!valid} onClick={() => setConfirm(true)}>
          Advance clock
        </Button>
      </div>
      <ConfirmDialog
        open={confirm}
        onClose={() => setConfirm(false)}
        title="Advance sandbox clock"
        tone="primary"
        confirmLabel={`Advance by ${duration}`}
        onConfirm={() => advance.mutateAsync(duration.trim())}
        effect={
          <p>
            Test-mode time jumps forward by <strong>{duration}</strong>. Expiries, retries, status inquiries and scheduled jobs due in that window run
            now. Live mode is not affected.
          </p>
        }
      />
    </Section>
  );
}

export default function DevelopersPage() {
  const { tab = 'api-keys' } = useParams();
  const navigate = useNavigate();
  if (!(TABS as readonly string[]).includes(tab)) return <Navigate to="/developers/api-keys" replace />;
  return (
    <>
      <PageHeader title="Developers" subtitle="API keys, events, request logs and sandbox controls." />
      <Tabs
        label="Developers"
        value={tab}
        onChange={(t) => navigate(`/developers/${t}`)}
        items={[
          { id: 'api-keys', label: 'API keys', content: <ApiKeysTab /> },
          { id: 'events', label: 'Events', content: <EventsTab /> },
          { id: 'logs', label: 'Request logs', content: <LogsTab /> },
          { id: 'sandbox', label: 'Sandbox', content: <SandboxTab /> },
        ]}
      />
    </>
  );
}

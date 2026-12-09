import { useState } from 'react';
import type { FormEvent } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { alerts } from '../../api/endpoints';
import type { AlertChannelInput } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Alert, AlertChannel } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { CheckboxField, CheckboxGroup, SelectField, TextField } from '../../components/Field';
import { PageHeader, SecretOnceDialog, Section } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { useToast } from '../../components/Toasts';
import { formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { validateWebhookUrl } from '../webhooks/WebhooksList';

/** The alert kinds of internal/alerts/rules.go. */
const KINDS = [
  { value: 'breaker_open', label: 'Provider unavailable' },
  { value: 'credentials_invalid', label: 'Credentials rejected' },
  { value: 'success_rate_drop', label: 'Success rate dropped' },
  { value: 'unknown_outcomes', label: 'Unknown payment outcomes' },
  { value: 'capture_failed', label: 'Capture failed' },
  { value: 'duplicate_charge', label: 'Customer charged twice' },
  { value: 'refunded_twice', label: 'Customer refunded twice' },
  { value: 'money_held', label: 'Money still held' },
  { value: 'refund_burst', label: 'Unusual refunds' },
  { value: 'dispute_deadline', label: 'Dispute deadline' },
  { value: 'webhook_delivery_failed', label: 'Webhooks not delivered' },
  { value: 'payout_failed', label: 'Payout failed' },
  { value: 'reconciliation_discrepancy', label: 'Reconciliation discrepancies' },
];
const kindLabel = (kind: string) => KINDS.find((k) => k.value === kind)?.label ?? humanize(kind);

const TYPES = [
  { value: 'email', label: 'E-mail' },
  { value: 'slack', label: 'Slack' },
  { value: 'teams', label: 'Microsoft Teams' },
  { value: 'webhook', label: 'Webhook' },
];
const typeLabel = (type: string) => TYPES.find((t) => t.value === type)?.label ?? humanize(type);

const URL_HINTS: Record<string, string> = {
  slack: 'The incoming webhook URL of your Slack app.',
  teams: 'The URL of a Teams workflow that posts to a channel when a webhook request is received.',
  webhook: 'Your own HTTPS address. It gets signed JSON messages.',
};

/** Alert URLs are absolute; inside the dashboard, follow them as a route. */
const pathOf = (url: string) => url.split('/dashboard').slice(1).join('/dashboard') || '/alerts';

interface Draft {
  id?: string;
  type: string;
  name: string;
  to: string;
  all: boolean;
  kinds: string[];
}
const NEW: Draft = { type: 'email', name: '', to: '', all: true, kinds: [] };

function Channels() {
  const canManage = useCan('webhooks:manage');
  const { environment } = useSession();
  const toast = useToast();
  const q = useQuery({ queryKey: ['alerts', 'channels'], queryFn: alerts.channels });
  const [draft, setDraft] = useState<Draft | null>(null);
  const [removing, setRemoving] = useState<AlertChannel | null>(null);
  const [secret, setSecret] = useState<string | null>(null);
  const invalidate = [['alerts', 'channels']];

  const save = useApiMutation({
    fn: (d: Draft, key) => {
      const picked = { name: d.name.trim(), alerts: d.all ? ['*'] : d.kinds };
      if (d.id) return alerts.updateChannel(d.id, picked, key);
      const body: AlertChannelInput = { type: d.type, ...picked, ...(d.type === 'email' ? { email: d.to.trim() } : { url: d.to.trim() }) };
      return alerts.createChannel(body, key);
    },
    invalidate,
    silentError: true,
    successMessage: 'Alert channel saved.',
    onSuccess: (c, d) => {
      setDraft(null);
      if (c.secret) setSecret(c.secret);
      else if (!d.id && d.type === 'webhook') toast.error('The connection dropped before the signing secret arrived, and it cannot be shown again. Delete this channel and add it again.');
    },
  });
  const setStatus = useApiMutation({
    fn: (c: AlertChannel, key) => alerts.updateChannel(c.id, { status: c.status === 'paused' ? 'active' : 'paused' }, key),
    invalidate,
    successMessage: (c) => (c.status === 'paused' ? 'Alert channel paused.' : 'Alert channel resumed.'),
  });
  const remove = useApiMutation({
    fn: (id: string, key) => alerts.removeChannel(id, key),
    invalidate,
    silentError: true,
    successMessage: 'Alert channel deleted.',
  });
  const test = useApiMutation({
    fn: (c: AlertChannel, key) => alerts.testChannel(c.id, key),
    onSuccess: (r, c) =>
      r.sent
        ? toast.success(c.type === 'email' ? `Test e-mail queued for ${c.target}.` : `${c.target} accepted the test message.`)
        : toast.error('The test message was not accepted.', r.error ?? undefined),
  });

  const edit = (d: Draft) => {
    save.reset();
    setDraft(d);
  };
  const urlError = draft && !draft.id && draft.type !== 'email' && draft.to ? validateWebhookUrl(draft.to.trim(), environment) : null;
  const ready = draft && draft.name.trim() && (draft.id || draft.to.trim()) && !urlError && (draft.all || draft.kinds.length > 0);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (draft && ready) save.mutate(draft);
  };
  const items = q.data?.data ?? [];

  return (
    <Section
      title="Where alerts are sent"
      id="alert-channels"
      actions={
        canManage && (
          <Button size="sm" onClick={() => edit(NEW)}>
            Add channel
          </Button>
        )
      }
    >
      <QueryState
        query={q}
        isEmpty={items.length === 0}
        empty={
          <EmptyState title="No alert channels">
            {environment === 'live'
              ? 'Until you add one, live alerts are e-mailed to the owners of this account when this server can send e-mail.'
              : 'Test alerts are only shown on this page until you add a channel.'}
          </EmptyState>
        }
      >
        <Table
          caption="Alert channels"
          captionHidden
          rows={items}
          rowKey={(c) => c.id}
          columns={[
            { header: 'Name', cell: (c) => <>{c.name}<br /><span className="small muted break">{typeLabel(c.type)} · {c.target}</span></> },
            { header: 'Alerts', cell: (c) => (c.alerts.includes('*') ? 'All' : c.alerts.map(kindLabel).join(', ')) },
            {
              header: 'Status',
              cell: (c) => (
                <>
                  <StatusBadge status={c.status} />
                  {c.last_error && <span className="small block">Last message failed {formatDateTime(c.last_error_at)}: {c.last_error}</span>}
                </>
              ),
            },
            { header: 'Last sent', cell: (c) => formatDateTime(c.last_sent_at), priority: 'low' },
            {
              header: <span className="sr-only">Actions</span>,
              cell: (c) =>
                canManage && (
                  <div className="row-actions">
                    <Button size="sm" aria-label={`Send a test to ${c.name}`} loading={test.isPending && test.variables?.id === c.id} onClick={() => test.mutate(c)}>
                      Test
                    </Button>
                    <Button
                      size="sm"
                      aria-label={`Edit ${c.name}`}
                      onClick={() => edit({ id: c.id, type: c.type, name: c.name, to: c.target, all: c.alerts.includes('*'), kinds: c.alerts.filter((k) => k !== '*') })}
                    >
                      Edit
                    </Button>
                    <Button size="sm" aria-label={`${c.status === 'paused' ? 'Resume' : 'Pause'} ${c.name}`} onClick={() => setStatus.mutate(c)}>
                      {c.status === 'paused' ? 'Resume' : 'Pause'}
                    </Button>
                    <Button size="sm" variant="danger" aria-label={`Delete ${c.name}`} onClick={() => setRemoving(c)}>
                      Delete
                    </Button>
                  </div>
                ),
            },
          ]}
        />
      </QueryState>

      <Dialog open={draft !== null} onClose={() => setDraft(null)} title={draft?.id ? 'Edit alert channel' : 'Add alert channel'} busy={save.isPending}>
        {draft && (
          <form onSubmit={submit} className="form">
            {!draft.id && <SelectField label="Send to" value={draft.type} onChange={(e) => setDraft({ ...draft, type: e.target.value, to: '' })} options={TYPES} />}
            <TextField label="Name" placeholder="Payments team" maxLength={100} value={draft.name} onChange={(e) => setDraft({ ...draft, name: e.target.value })} required autoFocus />
            {!draft.id &&
              (draft.type === 'email' ? (
                <TextField label="E-mail address" type="email" value={draft.to} onChange={(e) => setDraft({ ...draft, to: e.target.value })} required />
              ) : (
                <TextField
                  label="URL"
                  type="url"
                  hint={`${URL_HINTS[draft.type]} It is stored encrypted and not shown again.`}
                  value={draft.to}
                  onChange={(e) => setDraft({ ...draft, to: e.target.value })}
                  error={urlError}
                  autoComplete="off"
                  required
                />
              ))}
            <CheckboxField label="Every alert" checked={draft.all} onChange={(e) => setDraft({ ...draft, all: e.target.checked })} />
            {!draft.all && <CheckboxGroup legend="Alerts to send" options={KINDS} value={draft.kinds} onChange={(kinds) => setDraft({ ...draft, kinds })} />}
            {save.isError && <p className="form-error" role="alert">{save.error.message}</p>}
            <div className="form-actions">
              <Button onClick={() => setDraft(null)}>Cancel</Button>
              <Button type="submit" variant="primary" loading={save.isPending} disabled={!ready}>
                Save channel
              </Button>
            </div>
          </form>
        )}
      </Dialog>
      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        title="Delete alert channel"
        confirmLabel="Delete channel"
        onConfirm={() => remove.mutateAsync(removing!.id)}
        effect={
          <p>
            No more alerts are sent to <strong>{removing?.name}</strong>.
            {environment === 'live' && items.length === 1 && ' It is the only channel, so live alerts go to the account owners by e-mail again.'}
          </p>
        }
      />
      <SecretOnceDialog
        open={secret !== null}
        onClose={() => setSecret(null)}
        title="Alert signing secret"
        secret={secret}
        description="Use this secret to verify the PayMesh-Signature header of the alert messages."
      />
    </Section>
  );
}

export default function AlertsPage() {
  const [status, setStatus] = useState('open');
  const list = useCursorList<Alert>(['alerts', 'list', { status }], (c) => alerts.list({ ...c, status: status || undefined }));
  return (
    <>
      <PageHeader title="Alerts" subtitle="Problems PayMesh noticed. An alert ends by itself when the problem is gone." />
      <div className="filters__form filters__form--inline" role="search" aria-label="Alert filters">
        <SelectField
          label="Show"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          options={[
            { value: 'open', label: 'Open' },
            { value: 'ended', label: 'Ended (last 90 days)' },
            { value: '', label: 'All' },
          ]}
        />
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title={status === 'open' ? 'No open alerts' : 'No alerts'}>PayMesh checks every minute.</EmptyState>}>
        <Table
          caption="Alerts"
          captionHidden
          rows={list.items}
          rowKey={(a) => a.id}
          columns={[
            { header: 'Alert', cell: (a) => <><strong>{kindLabel(a.kind)}</strong><br /><span className="small">{a.summary}</span></> },
            {
              header: 'Status',
              cell: (a) =>
                a.status === 'open' ? <Badge tone={a.severity === 'critical' ? 'danger' : 'warning'}>{humanize(a.severity)}</Badge> : <Badge>Ended</Badge>,
            },
            { header: 'Started', cell: (a) => formatDateTime(a.opened_at) },
            { header: 'Ended', cell: (a) => formatDateTime(a.ended_at), priority: 'low' },
            { header: <span className="sr-only">Details</span>, cell: (a) => <Link to={pathOf(a.url)} aria-label={`Open: ${a.summary}`}>Open</Link> },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
      <Channels />
    </>
  );
}

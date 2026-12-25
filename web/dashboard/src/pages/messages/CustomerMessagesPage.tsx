import { useState } from 'react';
import type { FormEvent } from 'react';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { messages } from '../../api/endpoints';
import type { MessageEndpoint } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { CheckboxGroup, SelectField, TextField } from '../../components/Field';
import { PageHeader, SecretOnceDialog, Section } from '../../components/Misc';
import { EmptyState, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { useToast } from '../../components/Toasts';
import { formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { validateWebhookUrl } from '../webhooks/WebhooksList';

/** The message kinds an endpoint can ask for (internal/messages Kinds; MessageEndpointCreateRequest.kinds). */
export const MESSAGE_KINDS = [
  { value: 'payment_link', label: 'Payment links', noun: 'Payment link' },
  { value: 'payment_link_reminder', label: 'Payment link reminders', noun: 'Payment link reminder' },
  { value: 'subscription_approval', label: 'Subscription approval', noun: 'Subscription approval' },
  { value: 'subscription_started', label: 'Subscription started', noun: 'Subscription started' },
  { value: 'subscription_payment_failed', label: 'Subscription payment failed', noun: 'Subscription payment failed' },
  { value: 'subscription_cancelled', label: 'Subscription cancelled', noun: 'Subscription cancelled' },
  { value: 'subscription_continues', label: 'Subscription continues', noun: 'Subscription continues' },
  { value: 'subscription_price_change', label: 'Subscription price change', noun: 'Subscription price change' },
  { value: 'receipt', label: 'Receipts', noun: 'Receipt' },
] as const;
const ALL_KINDS: string[] = MESSAGE_KINDS.map((k) => k.value);
const kindNoun = (kind: string) => (kind === 'test' ? 'Test message' : (MESSAGE_KINDS.find((k) => k.value === kind)?.noun ?? humanize(kind)));
const kindLabel = (kind: string) => MESSAGE_KINDS.find((k) => k.value === kind)?.label ?? humanize(kind);

type Channel = 'sms' | 'whatsapp';
const CHANNELS: { value: Channel; label: string }[] = [
  { value: 'sms', label: 'SMS' },
  { value: 'whatsapp', label: 'WhatsApp' },
];
const channelLabel = (c: string) => CHANNELS.find((x) => x.value === c)?.label ?? humanize(c);

/** The server's rule for a test number: international format. */
const E164 = /^\+[1-9][0-9]{6,14}$/;
const cleanPhone = (v: string) => v.replace(/[\s()-]/g, '');

const PAGE = 20;

interface Draft {
  id?: string;
  channel: Channel;
  url: string;
  kinds: string[];
}

function Endpoints() {
  // Sending a test takes webhooks:write; adding, changing or deleting an endpoint also takes
  // customers:read_pii and mandates:write, since it receives full phone numbers and subscription
  // manage links (internal/messages requireManage).
  const canTest = useCan('webhooks:manage');
  const canPII = useCan('customers:read_pii');
  const canMandates = useCan('mandates:manage');
  const canManage = canTest && canPII && canMandates;
  const { environment } = useSession();
  const toast = useToast();
  const q = useQuery({ queryKey: ['messages', 'endpoints'], queryFn: messages.endpoints });
  const [draft, setDraft] = useState<Draft | null>(null);
  const [secret, setSecret] = useState<string | null>(null);
  const [removing, setRemoving] = useState<MessageEndpoint | null>(null);
  const [testing, setTesting] = useState<MessageEndpoint | null>(null);
  const [phone, setPhone] = useState('');
  const invalidate = [['messages']];
  const items = q.data?.data ?? [];
  const free = CHANNELS.filter((c) => !items.some((e) => e.channel === c.value));

  const save = useApiMutation({
    fn: (d: Draft, key) =>
      d.id ? messages.updateEndpoint(d.id, { kinds: d.kinds }, key) : messages.createEndpoint({ url: d.url.trim(), channel: d.channel, kinds: d.kinds }, key),
    invalidate,
    silentError: true,
    successMessage: 'Message endpoint saved.',
    onSuccess: (ep, d) => {
      setDraft(null);
      if (ep.secret) setSecret(ep.secret);
      else if (!d.id) toast.error('The connection dropped before the signing secret arrived, and it cannot be shown again. Delete this endpoint and add it again.');
    },
  });
  const setStatus = useApiMutation({
    fn: (e: MessageEndpoint, key) => messages.updateEndpoint(e.id, { status: e.status === 'paused' ? 'active' : 'paused' }, key),
    invalidate,
    successMessage: (e) => (e.status === 'paused' ? 'Message endpoint paused.' : 'Message endpoint resumed.'),
  });
  const remove = useApiMutation({
    fn: (id: string, key) => messages.removeEndpoint(id, key),
    invalidate,
    silentError: true,
    successMessage: 'Message endpoint deleted.',
  });
  const test = useApiMutation({
    fn: (v: { endpoint: MessageEndpoint; to: string }, key) => messages.testEndpoint(v.endpoint.id, v.to, key),
    invalidate,
    silentError: true,
    onSuccess: (r, v) => {
      setTesting(null);
      if (r.delivered) toast.success(`Your ${channelLabel(v.endpoint.channel)} endpoint accepted the test message for ${v.to}.`);
      else toast.error('Your endpoint did not accept the test message.', r.error || undefined);
    },
  });

  const open = (d: Draft) => {
    save.reset();
    setDraft(d);
  };
  const openTest = (e: MessageEndpoint) => {
    test.reset();
    setPhone('');
    setTesting(e);
  };
  const urlError = draft && !draft.id && draft.url ? validateWebhookUrl(draft.url.trim(), environment) : null;
  const ready = draft && (draft.id || (draft.url.trim() && !urlError)) && draft.kinds.length > 0;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (draft && ready) save.mutate(draft);
  };
  const to = cleanPhone(phone);
  const phoneError = phone && !E164.test(to) ? 'Enter the number in international format, such as +919800000000' : null;
  const sendTest = (e: FormEvent) => {
    e.preventDefault();
    if (testing && E164.test(to)) test.mutate({ endpoint: testing, to });
  };

  return (
    <Section
      title="Message endpoints"
      id="message-endpoints"
      actions={
        canManage &&
        free.length > 0 && (
          <Button size="sm" onClick={() => open({ channel: free[0]!.value, url: '', kinds: ALL_KINDS })}>
            Add endpoint
          </Button>
        )
      }
    >
      <QueryState
        query={q}
        isEmpty={items.length === 0}
        empty={<EmptyState title="No message endpoints">Add an SMS or WhatsApp endpoint to send payment links, subscription notices and receipts to customers' phones.</EmptyState>}
      >
        <Table
          caption="Message endpoints"
          captionHidden
          rows={items}
          rowKey={(e) => e.id}
          columns={[
            { header: 'Channel', cell: (e) => <>{channelLabel(e.channel)}<br /><span className="small muted break">{e.target}</span></> },
            { header: 'Messages', cell: (e) => (ALL_KINDS.every((k) => e.kinds.includes(k)) ? 'All' : e.kinds.map(kindLabel).join(', ')) },
            {
              header: 'Status',
              cell: (e) => (
                <>
                  <StatusBadge status={e.status} />
                  {e.last_error && <span className="small block">Last message failed {formatDateTime(e.last_error_at)}: {e.last_error}</span>}
                </>
              ),
            },
            { header: 'Last sent', cell: (e) => formatDateTime(e.last_sent_at), priority: 'low' },
            {
              header: <span className="sr-only">Actions</span>,
              cell: (e) =>
                canTest && (
                  <div className="row-actions">
                    <Button size="sm" aria-label={`Send a test ${channelLabel(e.channel)} message`} disabled={e.status !== 'active'} onClick={() => openTest(e)}>
                      Test
                    </Button>
                    {canManage && (
                      <>
                        <Button size="sm" aria-label={`Edit the ${channelLabel(e.channel)} endpoint`} onClick={() => open({ id: e.id, channel: e.channel as Channel, url: e.target, kinds: e.kinds })}>
                          Edit
                        </Button>
                        <Button size="sm" aria-label={`${e.status === 'paused' ? 'Resume' : 'Pause'} the ${channelLabel(e.channel)} endpoint`} onClick={() => setStatus.mutate(e)}>
                          {e.status === 'paused' ? 'Resume' : 'Pause'}
                        </Button>
                        <Button size="sm" variant="danger" aria-label={`Delete the ${channelLabel(e.channel)} endpoint`} onClick={() => setRemoving(e)}>
                          Delete
                        </Button>
                      </>
                    )}
                  </div>
                ),
            },
          ]}
        />
      </QueryState>

      <Dialog
        open={draft !== null}
        onClose={() => setDraft(null)}
        title={draft?.id ? `Edit ${channelLabel(draft.channel)} endpoint` : 'Add message endpoint'}
        busy={save.isPending}
        error={save.error}
      >
        {draft && (
          <form onSubmit={submit} className="form">
            {!draft.id && (
              <>
                <SelectField
                  label="Channel"
                  value={draft.channel}
                  onChange={(e) => setDraft({ ...draft, channel: e.target.value as Channel })}
                  options={free}
                  hint="One endpoint per channel."
                />
                <TextField
                  label="Endpoint URL"
                  type="url"
                  placeholder="https://example.com/paymesh/messages"
                  hint="Your HTTPS address that sends the message with your provider. It is stored encrypted and not shown again."
                  value={draft.url}
                  onChange={(e) => setDraft({ ...draft, url: e.target.value })}
                  error={urlError}
                  autoComplete="off"
                  required
                  autoFocus
                />
              </>
            )}
            <CheckboxGroup
              legend="Messages to send"
              hint="Sent to the customer's phone number when they have one."
              options={MESSAGE_KINDS}
              value={draft.kinds}
              onChange={(kinds) => setDraft({ ...draft, kinds: ALL_KINDS.filter((k) => kinds.includes(k)) })}
            />
            <div className="form-actions">
              <Button onClick={() => setDraft(null)}>Cancel</Button>
              <Button type="submit" variant="primary" loading={save.isPending} disabled={!ready}>
                Save endpoint
              </Button>
            </div>
          </form>
        )}
      </Dialog>

      <Dialog open={testing !== null} onClose={() => setTesting(null)} title={`Send a test ${testing ? channelLabel(testing.channel) : ''} message`} busy={test.isPending} error={test.error}>
        <form onSubmit={sendTest} className="form">
          <TextField
            label="Phone number"
            type="tel"
            placeholder="+919800000000"
            hint="PayMesh sends a message of kind test to your endpoint now. At most 20 an hour."
            value={phone}
            onChange={(e) => setPhone(e.target.value)}
            error={phoneError}
            autoComplete="off"
            required
            autoFocus
          />
          <div className="form-actions">
            <Button onClick={() => setTesting(null)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={test.isPending} disabled={!E164.test(to)}>
              Send test
            </Button>
          </div>
        </form>
      </Dialog>

      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        title="Delete message endpoint"
        confirmLabel="Delete endpoint"
        onConfirm={() => remove.mutateAsync(removing!.id)}
        effect={
          <p>
            No more {removing ? channelLabel(removing.channel) : ''} messages are sent to <strong>{removing?.target}</strong>. Messages still waiting for it are given up.
          </p>
        }
      />
      <SecretOnceDialog
        open={secret !== null}
        onClose={() => setSecret(null)}
        title="Message signing secret"
        secret={secret}
        description="Use this secret to verify the PayMesh-Signature header of each message, as for webhooks."
      />
    </Section>
  );
}

function RecentMessages() {
  const [status, setStatus] = useState('');
  const q = useInfiniteQuery({
    queryKey: ['messages', 'list', { status }],
    queryFn: ({ pageParam }) => messages.list({ limit: PAGE, starting_after: pageParam, status: status || undefined }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => (last.has_more ? (last.next_cursor ?? last.data[last.data.length - 1]?.id) : undefined),
  });
  const rows = q.data?.pages.flatMap((p) => p.data) ?? [];
  return (
    <Section title="Recent messages" id="customer-messages">
      <div className="filters__form filters__form--inline" role="search" aria-label="Message filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          options={[
            { value: '', label: 'All' },
            { value: 'queued', label: 'Waiting to send' },
            { value: 'sent', label: 'Sent' },
            { value: 'failed', label: 'Failed' },
          ]}
        />
      </div>
      <QueryState query={q} isEmpty={rows.length === 0} empty={<EmptyState title={status ? `No ${status === 'queued' ? 'waiting' : status} messages` : 'No messages yet'} />}>
        <Table
          caption="Customer messages, newest first"
          captionHidden
          rows={rows}
          rowKey={(m) => m.id}
          columns={[
            { header: 'Message', cell: (m) => kindNoun(m.kind) },
            { header: 'Channel', cell: (m) => channelLabel(m.channel) },
            { header: 'To', cell: (m) => <span className="mono">{m.to}</span> },
            { header: 'Status', cell: (m) => <StatusBadge status={m.status} label={m.status === 'queued' ? 'Waiting' : undefined} /> },
            { header: 'Last error', cell: (m) => m.last_error ?? '—', priority: 'low' },
            { header: 'Time', cell: (m) => formatDateTime(m.created_at) },
          ]}
        />
        {q.hasNextPage && (
          <div className="form-actions">
            <Button size="sm" onClick={() => void q.fetchNextPage()} loading={q.isFetchingNextPage}>
              Load more
            </Button>
          </div>
        )}
      </QueryState>
    </Section>
  );
}

export default function CustomerMessagesPage() {
  return (
    <>
      <PageHeader
        title="Customer messages"
        subtitle="PayMesh sends each SMS or WhatsApp message to your endpoint, which sends it with your own provider and templates."
      />
      <Endpoints />
      <RecentMessages />
    </>
  );
}

import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useNavigate, useParams } from 'react-router-dom';
import { events as eventsApi, webhooks } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { WebhookDelivery, WebhookEndpoint } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { Callout, DescriptionList, Mono, PageHeader, SecretOnceDialog, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { useToast } from '../../components/Toasts';
import { formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { ALL_EVENT_TYPES, EventPicker } from './EventPicker';

const DELIVERY_STATUSES = ['pending', 'succeeded', 'failed', 'dead'];

export default function WebhookDetail() {
  const { id = '' } = useParams();
  const navigate = useNavigate();
  const toast = useToast();
  const canManage = useCan('webhooks:manage');
  const q = useQuery({ queryKey: ['webhooks', 'detail', id], queryFn: () => webhooks.get(id) });
  const [dialog, setDialog] = useState<null | 'rotate' | 'delete' | 'pause' | 'test' | 'events'>(null);
  const [secret, setSecret] = useState<string | null>(null);
  const [overlap, setOverlap] = useState('24');
  const [testType, setTestType] = useState('payment.succeeded');
  const [eventsDraft, setEventsDraft] = useState<string[]>([]);
  const [status, setStatus] = useState('');
  const [redeliver, setRedeliver] = useState<WebhookDelivery | null>(null);

  useEffect(() => {
    if (q.data) setEventsDraft(q.data.events);
  }, [q.data]);

  const deliveries = useCursorList<WebhookDelivery>(
    ['webhooks', 'deliveries', id, { status }],
    (c) => webhooks.deliveries(id, { ...c, status: status || undefined }),
    { enabled: q.isSuccess },
  );

  const inv = [['webhooks']];
  const rotate = useApiMutation({
    fn: (h: number, key) => webhooks.rotateSecret(id, h, key),
    invalidate: inv,
    silentError: true,
    successMessage: 'Secret rotated.',
    onSuccess: (ep: WebhookEndpoint) =>
      ep.secret ? setSecret(ep.secret) : toast.error('The connection dropped before the new secret arrived, and it cannot be shown again. Rotate the secret once more.'),
  });
  const remove = useApiMutation({
    fn: (_: void, key) => webhooks.remove(id, key),
    invalidate: inv,
    silentError: true,
    successMessage: 'Endpoint deleted.',
    onSuccess: () => navigate('/webhooks'),
  });
  const pause = useApiMutation({
    fn: (paused: boolean, key) => webhooks.setPaused(id, paused, key),
    invalidate: inv,
    silentError: true,
    successMessage: (ep: WebhookEndpoint) => `Endpoint ${ep.status}.`,
  });
  const test = useApiMutation({
    fn: (t: string, key) => webhooks.test(id, t, key),
    invalidate: [['webhooks', 'deliveries', id]],
    silentError: true,
    successMessage: (d) => `Test event queued (${humanize(d.status)}).`,
  });
  const updateEvents = useApiMutation({
    fn: (ev: string[], key) => webhooks.update(id, { events: ev }, key),
    invalidate: inv,
    silentError: true,
    successMessage: 'Subscriptions updated.',
  });
  const doRedeliver = useApiMutation({
    fn: (d: WebhookDelivery, key) => eventsApi.redeliver(d.event_id, id, key),
    invalidate: [['webhooks', 'deliveries', id]],
    silentError: true,
    successMessage: 'Redelivery queued.',
  });

  if (q.isPending) return <Loading label="Loading endpoint…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const ep = q.data;
  const paused = ep.status === 'paused';
  // 'disabled' is set only by PayMesh (07 §7.2.3); resume re-enables it like a paused endpoint.
  const disabled = ep.status === 'disabled';
  const stopped = paused || disabled;
  const overlapHours = Number(overlap);
  const overlapValid = /^\d+$/.test(overlap) && overlapHours <= 168;

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/webhooks', label: 'Webhooks' }}
        title={<><span className="mono break">{ep.url}</span> <StatusBadge status={ep.status} /></>}
        subtitle={<Mono>{ep.id}</Mono>}
        actions={
          canManage && (
            <>
              <Button onClick={() => setDialog('test')}>Send test event</Button>
              <Button onClick={() => setDialog('pause')}>{disabled ? 'Re-enable' : paused ? 'Resume' : 'Pause'}</Button>
              <Button onClick={() => setDialog('rotate')}>Rotate secret</Button>
              <Button variant="danger" onClick={() => setDialog('delete')}>
                Delete
              </Button>
            </>
          )
        }
      />
      {disabled && (
        <Callout tone="danger">
          <p>
            <strong>PayMesh disabled this endpoint automatically</strong>
            {ep.disabled_reason ? `: ${ep.disabled_reason}.` : '.'}
            {ep.failing_since && ` Deliveries have been failing since ${formatDateTime(ep.failing_since)}.`} No events are sent to
            it, and undelivered events were moved to the dead-letter queue. Fix the endpoint, re-enable it, then redeliver the
            dead-lettered events below.
          </p>
        </Callout>
      )}
      <Section
        title="Endpoint"
        id="wh-summary"
        actions={
          canManage && (
            <Button size="sm" onClick={() => setDialog('events')}>
              Edit subscriptions
            </Button>
          )
        }
      >
        <DescriptionList
          items={[
            ['Events', ep.events.map((e) => <code key={e} className="tag">{e}</code>)],
            ['API version', ep.api_version],
            ['Description', ep.description ?? '—'],
            ['Last successful delivery', ep.last_success_at ? formatDateTime(ep.last_success_at) : '—'],
            ep.failing_since ? ['Failing since', formatDateTime(ep.failing_since)] : null,
            ['Created', formatDateTime(ep.created_at)],
          ]}
        />
      </Section>

      <Section title="Deliveries" id="wh-deliveries">
        <div className="filters__form filters__form--inline">
          <SelectField
            label="Status"
            value={status}
            onChange={(e) => setStatus(e.target.value)}
            placeholder="Any status"
            options={DELIVERY_STATUSES.map((s) => ({ value: s, label: s === 'dead' ? 'Dead (DLQ)' : humanize(s) }))}
          />
        </div>
        <QueryState query={deliveries} isEmpty={deliveries.items.length === 0} empty={<EmptyState title="No deliveries" />}>
          <Table
            caption="Webhook deliveries"
            captionHidden
            rows={deliveries.items}
            rowKey={(d) => d.id}
            columns={[
              { header: 'Event', cell: (d) => <><code>{d.event_type}</code><br /><Link to={`/developers/events/${d.event_id}`} className="mono small">{d.event_id}</Link></> },
              { header: 'Status', cell: (d) => <StatusBadge status={d.status} label={d.status === 'dead' ? 'Dead (DLQ)' : undefined} /> },
              { header: 'Attempts', align: 'right', cell: (d) => d.attempt_count },
              {
                header: 'Last response',
                cell: (d) => (
                  <span className="small">
                    {d.last_status_code ? `HTTP ${d.last_status_code}` : '—'}
                    {d.last_error ? ` · ${d.last_error}` : ''}
                    {d.last_response_excerpt ? <><br /><code>{d.last_response_excerpt.slice(0, 120)}</code></> : null}
                  </span>
                ),
              },
              { header: 'Next attempt', cell: (d) => formatDateTime(d.next_attempt_at), priority: 'low' },
              { header: 'Delivered', cell: (d) => formatDateTime(d.delivered_at), priority: 'low' },
              {
                header: <span className="sr-only">Actions</span>,
                cell: (d) =>
                  canManage && d.status !== 'pending' ? (
                    <Button size="sm" onClick={() => setRedeliver(d)}>
                      Redeliver
                    </Button>
                  ) : null,
              },
            ]}
          />
          <Pagination
            page={deliveries.page}
            hasPrev={deliveries.hasPrev}
            hasNext={deliveries.hasNext}
            onPrev={deliveries.prev}
            onNext={deliveries.next}
            isFetching={deliveries.isFetching}
          />
        </QueryState>
      </Section>

      <ConfirmDialog
        open={dialog === 'rotate'}
        onClose={() => setDialog(null)}
        title="Rotate signing secret"
        confirmLabel="Rotate secret"
        confirmDisabled={!overlapValid}
        onConfirm={() => rotate.mutateAsync(overlapHours)}
        effect={
          <p>
            A new <code>whsec_</code> secret is generated and shown once. During the overlap, each request carries two <code>v1=</code> signatures
            (old and new) so you can deploy the new secret; after <strong>{overlapValid ? overlapHours : '…'} hours</strong> only the new secret signs.
          </p>
        }
      >
        <TextField
          label="Overlap (hours)"
          inputMode="numeric"
          value={overlap}
          onChange={(e) => setOverlap(e.target.value)}
          error={overlapValid ? null : 'Enter 0–168 hours'}
        />
      </ConfirmDialog>
      <ConfirmDialog
        open={dialog === 'delete'}
        onClose={() => setDialog(null)}
        title="Delete webhook endpoint"
        confirmLabel="Delete endpoint"
        onConfirm={() => remove.mutateAsync()}
        effect={<p>PayMesh stops sending events to <strong className="break">{ep.url}</strong> immediately, including pending retries. This cannot be undone.</p>}
      />
      <ConfirmDialog
        open={dialog === 'pause'}
        onClose={() => setDialog(null)}
        title={disabled ? 'Re-enable endpoint' : paused ? 'Resume endpoint' : 'Pause endpoint'}
        tone={stopped ? 'primary' : 'danger'}
        confirmLabel={disabled ? 'Re-enable deliveries' : paused ? 'Resume deliveries' : 'Pause deliveries'}
        onConfirm={() => pause.mutateAsync(!stopped)}
        effect={
          <p>
            {disabled
              ? 'New events are sent to this endpoint again. Events dead-lettered while it was disabled are not resent automatically: redeliver them from the deliveries list.'
              : paused
                ? 'Queued events are delivered again, oldest first, and new events are sent as they happen.'
                : 'New events are queued but not sent until you resume. Queued events still expire into the dead-letter queue after the retry window.'}
          </p>
        }
      />
      <ConfirmDialog
        open={dialog === 'test'}
        onClose={() => setDialog(null)}
        title="Send test event"
        tone="primary"
        confirmLabel="Send test event"
        onConfirm={() => test.mutateAsync(testType)}
        effect={<p>A signed test event with sample data (livemode false) is sent to this endpoint. It does not affect any real object.</p>}
      >
        <SelectField label="Event type" value={testType} onChange={(e) => setTestType(e.target.value)} options={ALL_EVENT_TYPES} />
      </ConfirmDialog>
      <ConfirmDialog
        open={redeliver !== null}
        onClose={() => setRedeliver(null)}
        title="Redeliver event"
        tone="primary"
        confirmLabel="Redeliver"
        onConfirm={() => doRedeliver.mutateAsync(redeliver!)}
        effect={
          <p>
            Event <code>{redeliver?.event_id}</code> ({redeliver?.event_type}) is sent again to this endpoint with the same event ID. Your handler
            should deduplicate on the event ID.
          </p>
        }
      />
      <Dialog
        open={dialog === 'events'}
        onClose={() => setDialog(null)}
        title="Edit subscriptions"
        size="lg"
        busy={updateEvents.isPending}
        footer={
          <>
            <Button onClick={() => setDialog(null)}>Cancel</Button>
            <Button
              variant="primary"
              disabled={eventsDraft.length === 0}
              loading={updateEvents.isPending}
              onClick={async () => {
                try {
                  await updateEvents.mutateAsync(eventsDraft);
                  setDialog(null);
                } catch {
                  /* error shown below */
                }
              }}
            >
              Save subscriptions
            </Button>
          </>
        }
      >
        <EventPicker value={eventsDraft} onChange={setEventsDraft} />
        {updateEvents.isError && <p className="form-error" role="alert">{updateEvents.error.message}</p>}
        {eventsDraft.length > 0 && <p className="small"><Badge tone="info">Selected</Badge> {eventsDraft.join(', ')}</p>}
      </Dialog>
      <SecretOnceDialog
        open={secret !== null}
        onClose={() => setSecret(null)}
        title="New webhook signing secret"
        secret={secret}
        description="Deploy this secret to your webhook handler before the overlap period ends."
      />
    </>
  );
}

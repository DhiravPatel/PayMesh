import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { events, webhooks } from '../../api/endpoints';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { SelectField } from '../../components/Field';
import { DescriptionList, JsonViewer, Mono, PageHeader, Section } from '../../components/Misc';
import { ErrorState, Loading } from '../../components/States';
import { formatDateTime } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { matchesPattern } from '../webhooks/EventPicker';

const OBJECT_ROUTES: Record<string, string> = {
  payment: '/payments/',
  refund: '/refunds/',
  dispute: '/disputes/',
  mandate: '/mandates/',
  subscription: '/subscriptions/',
  customer: '/customers/',
  provider_connection: '/providers/',
  reconciliation_run: '/reconciliation/',
  settlement: '/payouts/',
};

export default function EventDetail() {
  const { id = '' } = useParams();
  const canManage = useCan('webhooks:manage');
  const q = useQuery({ queryKey: ['events', 'detail', id], queryFn: () => events.get(id) });
  const endpoints = useQuery({ queryKey: ['webhooks', 'list', 'all'], queryFn: () => webhooks.list({ limit: 100 }), enabled: canManage });
  const [endpointId, setEndpointId] = useState('');
  const [confirm, setConfirm] = useState(false);
  const redeliver = useApiMutation({
    fn: (ep: string, key) => events.redeliver(id, ep, key),
    invalidate: [['webhooks']],
    silentError: true,
    successMessage: 'Redelivery queued.',
  });

  if (q.isPending) return <Loading label="Loading event…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const e = q.data;
  const obj = e.data?.object ?? {};
  const objType = typeof obj.object === 'string' ? obj.object : '';
  const objId = typeof obj.id === 'string' ? obj.id : '';
  const route = OBJECT_ROUTES[objType];
  const subscribed = (endpoints.data?.data ?? []).filter((w) => w.events.some((p) => matchesPattern(p, e.type)));

  return (
    <>
      <PageHeader breadcrumb={{ to: '/developers/events', label: 'Events' }} title={<code>{e.type}</code>} subtitle={<Mono>{e.id}</Mono>} />
      <Section title="Event" id="evt-summary">
        <DescriptionList
          items={[
            ['Object', objId ? (route ? <Link to={`${route}${objId}`} className="mono">{objId}</Link> : <Mono>{objId}</Mono>) : '—'],
            ['API version', e.api_version],
            ['Sequence', e.sequence],
            ['Live mode', e.livemode ? 'Yes' : 'No'],
            ['Created', formatDateTime(e.created_at)],
          ]}
        />
      </Section>
      {canManage && (
        <Section title="Redeliver" id="evt-redeliver">
          <div className="filters__form filters__form--inline">
            <SelectField
              label="Endpoint"
              value={endpointId}
              onChange={(ev) => setEndpointId(ev.target.value)}
              placeholder={endpoints.isPending ? 'Loading…' : !endpoints.data ? 'Endpoints could not be loaded' : subscribed.length ? 'Choose an endpoint' : 'No endpoint subscribes to this event'}
              options={subscribed.map((w) => ({ value: w.id, label: w.url }))}
            />
            <Button disabled={!endpointId} onClick={() => setConfirm(true)}>
              Redeliver
            </Button>
          </div>
        </Section>
      )}
      <Section title="Payload" id="evt-json">
        <JsonViewer value={e} label="Event JSON" />
      </Section>
      <ConfirmDialog
        open={confirm}
        onClose={() => setConfirm(false)}
        title="Redeliver event"
        tone="primary"
        confirmLabel="Redeliver"
        onConfirm={() => redeliver.mutateAsync(endpointId)}
        effect={<p>The event is sent again with the same event ID to the selected endpoint. Handlers should deduplicate on the event ID.</p>}
      />
    </>
  );
}

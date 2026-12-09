import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { webhooks } from '../../api/endpoints';
import type { WebhookEndpointInput } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { WebhookEndpoint } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { TextField } from '../../components/Field';
import { PageHeader, SecretOnceDialog } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { useToast } from '../../components/Toasts';
import { formatDateTime } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useSession } from '../../lib/session';
import { useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { EventPicker } from './EventPicker';

function isLoopbackHost(host: string): boolean {
  const h = host.replace(/^\[|\]$/g, '').toLowerCase();
  return h === 'localhost' || h.endsWith('.localhost') || h === '::1' || /^127\.\d+\.\d+\.\d+$/.test(h);
}

/**
 * Mirrors the server's rule (internal/webhooks validateURL): https, except that test-mode
 * endpoints on localhost may use http (the server also requires the operator's
 * PAYMESH_WEBHOOK_ALLOW_PRIVATE_NETWORKS opt-in, as `paymesh sandbox start` sets).
 */
export function validateWebhookUrl(url: string, environment: 'test' | 'live' = 'live'): string | null {
  try {
    const u = new URL(url);
    if (u.protocol === 'http:' && environment === 'test' && isLoopbackHost(u.hostname)) return null;
    if (u.protocol !== 'https:') return environment === 'test' ? 'The URL must use https:// (http:// only for localhost)' : 'The URL must use https://';
    return null;
  } catch {
    return 'Enter a full URL, e.g. https://example.com/webhooks/paymesh';
  }
}

export default function WebhooksList() {
  const canManage = useCan('webhooks:manage');
  const { environment } = useSession();
  const navigate = useNavigate();
  const toast = useToast();
  const tenant = useTenant();
  const list = useCursorList<WebhookEndpoint>(['webhooks', 'list'], (c) => webhooks.list(c));
  const [creating, setCreating] = useState(false);
  const [secret, setSecret] = useState<{ id: string; secret: string } | null>(null);
  const [url, setUrl] = useState('');
  const [description, setDescription] = useState('');
  const [events, setEvents] = useState<string[]>(['payment.*', 'refund.*']);
  const [apiVersion, setApiVersion] = useState('');
  const urlError = url ? validateWebhookUrl(url, environment) : null;

  const create = useApiMutation({
    fn: (body: WebhookEndpointInput, key) => webhooks.create(body, key),
    invalidate: [['webhooks']],
    silentError: true,
    successMessage: 'Webhook endpoint created.',
    onSuccess: (ep) => {
      setCreating(false);
      setUrl('');
      setDescription('');
      if (ep.secret) setSecret({ id: ep.id, secret: ep.secret });
      else {
        toast.error('The connection dropped before the signing secret arrived, and it cannot be shown again. Rotate the secret to get a new one.');
        navigate(`/webhooks/${ep.id}`);
      }
    },
  });

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (urlError || events.length === 0) return;
    create.mutate({
      url: url.trim(),
      events,
      ...(description.trim() ? { description: description.trim() } : {}),
      ...(apiVersion.trim() ? { api_version: apiVersion.trim() } : {}),
    });
  };

  return (
    <>
      <PageHeader
        title="Webhooks"
        subtitle="Endpoints that receive signed PayMesh events (PayMesh-Signature, v1 HMAC-SHA256)."
        actions={
          canManage && (
            <Button variant="primary" onClick={() => setCreating(true)}>
              Add endpoint
            </Button>
          )
        }
      />
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No webhook endpoints">Add an endpoint to receive payment events. For an app on your own machine, run <code className="mono">paymesh listen --forward-to http://localhost:3000/webhooks</code> instead.</EmptyState>}>
        <Table
          caption="Webhook endpoints"
          captionHidden
          rows={list.items}
          rowKey={(w) => w.id}
          columns={[
            { header: 'URL', cell: (w) => <Link to={`/webhooks/${w.id}`} className="mono">{w.url}</Link> },
            {
              header: 'Status',
              cell: (w) => (
                <>
                  <StatusBadge status={w.status} />
                  {w.status === 'disabled' && w.disabled_reason && <span className="small block">{w.disabled_reason}</span>}
                </>
              ),
            },
            { header: 'Events', cell: (w) => (w.events.length > 3 ? `${w.events.slice(0, 3).join(', ')} +${w.events.length - 3}` : w.events.join(', ')) },
            { header: 'API version', cell: (w) => w.api_version, priority: 'low' },
            { header: 'Created', cell: (w) => formatDateTime(w.created_at), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>

      <Dialog open={creating} onClose={() => setCreating(false)} title="Add webhook endpoint" size="lg" busy={create.isPending} error={create.error}>
        <form onSubmit={submit} className="form">
          <TextField label="Endpoint URL" type="url" placeholder="https://example.com/webhooks/paymesh" value={url} onChange={(e) => setUrl(e.target.value)} error={urlError} required autoFocus />
          <TextField label="Description (optional)" value={description} onChange={(e) => setDescription(e.target.value)} />
          <TextField
            label="API version (optional)"
            hint={`Events are rendered in this version. Defaults to the account version${tenant.data ? ` (${tenant.data.api_version})` : ''}.`}
            placeholder={tenant.data?.api_version ?? '2026-12-01'}
            value={apiVersion}
            onChange={(e) => setApiVersion(e.target.value)}
          />
          <EventPicker value={events} onChange={setEvents} />
          <div className="form-actions">
            <Button onClick={() => setCreating(false)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={create.isPending} disabled={!url || Boolean(urlError) || events.length === 0}>
              Create endpoint
            </Button>
          </div>
        </form>
      </Dialog>

      <SecretOnceDialog
        open={secret !== null}
        onClose={() => {
          const id = secret?.id;
          setSecret(null);
          if (id) navigate(`/webhooks/${id}`);
        }}
        title="Webhook signing secret"
        secret={secret?.secret}
        description="Use this secret to verify the PayMesh-Signature header of every webhook request."
      />
    </>
  );
}

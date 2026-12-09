import { useState } from 'react';
import type { FormEvent } from 'react';
import { apiKeys } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { ApiKey, CreateApiKeyRequest } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { CheckboxGroup, SelectField, TextAreaField, TextField } from '../../components/Field';
import { Callout, Mono, SecretOnceDialog } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { useToast } from '../../components/Toasts';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { amountHelp, formatMoney, parseMajorToMinor } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { useDays, useTenant } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';

export const SCOPES = [
  'payments:read', 'payments:write', 'checkout:write', 'payment_links:*', 'refunds:read', 'refunds:write', 'customers:read',
  'customers:*', 'mandates:*', 'disputes:*', 'connections:read', 'connections:write', 'routing:read', 'routing:write',
  'risk:*', 'webhooks:*', 'reconciliation:*', 'analytics:read', 'events:read', 'exports:write', 'request_logs:read',
  'audit:read', 'sandbox:write',
];

/** Parses one IP/CIDR per line or comma; returns invalid entries separately. */
export function parseIpList(text: string): { ips: string[]; invalid: string[] } {
  const items = text.split(/[\s,]+/).map((s) => s.trim()).filter(Boolean);
  const re = /^(\d{1,3}(\.\d{1,3}){3}(\/\d{1,2})?|[0-9a-fA-F:]+(\/\d{1,3})?)$/;
  return { ips: items.filter((i) => re.test(i)), invalid: items.filter((i) => !re.test(i)) };
}

export function ApiKeysTab() {
  const { environment } = useSession();
  const canManage = useCan('api_keys:manage');
  const list = useCursorList<ApiKey>(['api_keys', 'list'], (c) => apiKeys.list(c));
  const [creating, setCreating] = useState(false);
  const [secret, setSecret] = useState<string | null>(null);
  const [rolling, setRolling] = useState<ApiKey | null>(null);
  const [revoking, setRevoking] = useState<ApiKey | null>(null);
  const [overlap, setOverlap] = useState('24');
  const emptyForm = { name: '', kind: 'restricted' as 'secret' | 'restricted' | 'publishable', scopes: ['payments:read'], ips: '', expires: '', refundLimit: '' };
  const [form, setForm] = useState(emptyForm);
  const ipParse = parseIpList(form.ips);
  const days = useDays();
  const toast = useToast();
  // A repeated request is answered without the secret.
  const showSecret = (k: ApiKey) => (k.secret ? setSecret(k.secret) : toast.error(`The connection dropped before the secret of “${k.name}” arrived, and it cannot be shown again. Roll this key to get a new one, or revoke it.`));
  const currency = useTenant().data?.default_currency ?? '';
  // Daily refund limit (09 §9.3): entered in the tenant's default currency, sent in minor units.
  const canRefund = form.kind !== 'publishable';
  const refundLimit = canRefund && form.refundLimit.trim() && currency ? parseMajorToMinor(form.refundLimit, currency) : undefined;
  const refundLimitInvalid = refundLimit === null;

  const create = useApiMutation({
    fn: (body: CreateApiKeyRequest, key) => apiKeys.create(body, key),
    invalidate: [['api_keys']],
    silentError: true,
    successMessage: 'API key created.',
    onSuccess: (k) => {
      setCreating(false);
      setForm(emptyForm);
      showSecret(k);
    },
  });
  const roll = useApiMutation({
    fn: (v: { id: string; hours: number }, key) => apiKeys.roll(v.id, v.hours, key),
    invalidate: [['api_keys']],
    silentError: true,
    successMessage: 'Key rolled.',
    onSuccess: showSecret,
  });
  const revoke = useApiMutation({
    fn: (id: string, key) => apiKeys.revoke(id, key),
    invalidate: [['api_keys']],
    silentError: true,
    successMessage: 'Key revoked.',
  });

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!form.name.trim() || ipParse.invalid.length || refundLimitInvalid) return;
    create.mutate({
      name: form.name.trim(),
      environment,
      kind: form.kind,
      scopes: form.kind === 'restricted' ? form.scopes : [],
      ip_allowlist: ipParse.ips,
      ...(form.expires ? { expires_at: days.end(form.expires) } : {}),
      ...(refundLimit != null ? { daily_refund_limit: refundLimit } : {}),
    });
  };
  const hours = Number(overlap);
  const overlapValid = /^\d+$/.test(overlap) && hours <= 168;

  return (
    <>
      <div className="toolbar">
        <p className="muted">Keys for <strong>{environment}</strong> mode. Secrets are shown once.</p>
        {canManage && (
          <Button variant="primary" onClick={() => setCreating(true)}>
            Create API key
          </Button>
        )}
      </div>
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No API keys" />}>
        <Table
          caption="API keys"
          captionHidden
          rows={list.items}
          rowKey={(k) => k.id}
          columns={[
            { header: 'Name', cell: (k) => k.name },
            { header: 'Key', cell: (k) => <Mono>{k.prefix}…</Mono> },
            { header: 'Type', cell: (k) => humanize(k.kind) },
            {
              header: 'Status',
              cell: (k) => (
                <>
                  <StatusBadge status={k.status} />
                  {k.status === 'expiring' && <div className="muted">Works until {formatDateTime(k.revoked_at)}</div>}
                </>
              ),
            },
            { header: 'Scopes', cell: (k) => (k.kind === 'restricted' ? k.scopes.join(', ') : k.kind === 'secret' ? 'Full access' : 'Checkout only'), priority: 'low' },
            { header: 'IP allowlist', cell: (k) => (k.ip_allowlist.length ? k.ip_allowlist.join(', ') : 'Any'), priority: 'low' },
            {
              header: 'Refund limit per 24 hours',
              cell: (k) => (k.kind === 'publishable' ? '—' : k.daily_refund_limit != null ? formatMoney(k.daily_refund_limit, currency) : 'None'),
              priority: 'low',
            },
            { header: 'Last used', cell: (k) => formatDateTime(k.last_used_at) },
            { header: 'Expires', cell: (k) => formatDateTime(k.expires_at), priority: 'low' },
            {
              header: <span className="sr-only">Actions</span>,
              cell: (k) =>
                canManage && (k.status === 'active' || k.status === 'expiring') ? (
                  <span className="btn-group">
                    {k.status === 'active' && (
                      <Button size="sm" onClick={() => setRolling(k)}>
                        Roll
                      </Button>
                    )}
                    <Button size="sm" variant="danger" onClick={() => setRevoking(k)}>
                      Revoke
                    </Button>
                  </span>
                ) : null,
            },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>

      <Dialog open={creating} onClose={() => setCreating(false)} title={`Create ${environment} API key`} size="lg" busy={create.isPending} error={create.error}>
        <form className="form" onSubmit={submit}>
          {environment === 'live' && <Callout tone="warning">Live keys can move real money. Creating one requires recent re-authentication.</Callout>}
          <TextField label="Name" value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} required autoFocus />
          <SelectField
            label="Type"
            value={form.kind}
            onChange={(e) => setForm({ ...form, kind: e.target.value as typeof form.kind })}
            options={[
              { value: 'restricted', label: 'Restricted (rk_) — only selected scopes' },
              { value: 'secret', label: 'Secret (sk_) — full access' },
              { value: 'publishable', label: 'Publishable (pk_) — browser checkout only' },
            ]}
          />
          {form.kind === 'restricted' && <CheckboxGroup legend="Scopes" options={SCOPES} value={form.scopes} onChange={(scopes) => setForm({ ...form, scopes })} />}
          <TextAreaField
            label="IP allowlist (optional)"
            hint="One IPv4/IPv6 address or CIDR per line. Empty allows any IP."
            rows={3}
            className="mono-input"
            value={form.ips}
            onChange={(e) => setForm({ ...form, ips: e.target.value })}
            error={ipParse.invalid.length ? `Not an IP or CIDR: ${ipParse.invalid.join(', ')}` : null}
          />
          <TextField label="Expires on (optional)" type="date" hint={days.hint} value={form.expires} onChange={(e) => setForm({ ...form, expires: e.target.value })} />
          {canRefund && (
            <TextField
              label={`Daily refund limit (optional${currency ? `, ${currency}` : ''})`}
              inputMode="decimal"
              value={form.refundLimit}
              onChange={(e) => setForm({ ...form, refundLimit: e.target.value })}
              error={refundLimitInvalid ? amountHelp(currency) : null}
              hint="The most this key may refund in any 24 hours, all its refunds in a currency added up. Empty means no limit. It cannot be changed later."
            />
          )}
          <div className="form-actions">
            <Button onClick={() => setCreating(false)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={create.isPending} disabled={!form.name.trim() || ipParse.invalid.length > 0 || refundLimitInvalid || (form.kind === 'restricted' && form.scopes.length === 0)}>
              Create key
            </Button>
          </div>
        </form>
      </Dialog>

      <ConfirmDialog
        open={rolling !== null}
        onClose={() => setRolling(null)}
        title={`Roll key “${rolling?.name ?? ''}”`}
        confirmLabel="Roll key"
        confirmDisabled={!overlapValid}
        onConfirm={() => roll.mutateAsync({ id: rolling!.id, hours })}
        effect={
          <p>
            A new secret is created and shown once. The current key <Mono>{rolling?.prefix}…</Mono> keeps working for{' '}
            <strong>{overlapValid ? hours : '…'} hours</strong>, then stops. {hours === 0 && <Badge tone="danger">The old key stops immediately.</Badge>}
          </p>
        }
      >
        <TextField label="Keep the old key for (hours, 0–168)" inputMode="numeric" value={overlap} onChange={(e) => setOverlap(e.target.value)} error={overlapValid ? null : 'Enter 0–168'} />
      </ConfirmDialog>
      <ConfirmDialog
        open={revoking !== null}
        onClose={() => setRevoking(null)}
        title={`Revoke key “${revoking?.name ?? ''}”`}
        confirmLabel="Revoke key"
        onConfirm={() => revoke.mutateAsync(revoking!.id)}
        effect={<p>Requests using <Mono>{revoking?.prefix}…</Mono> are rejected immediately with 401. This cannot be undone.</p>}
      />
      <SecretOnceDialog open={secret !== null} onClose={() => setSecret(null)} title="Your new API key" secret={secret} description="Store this key in your server’s secret manager. Never put secret or restricted keys in browser code." />
    </>
  );
}

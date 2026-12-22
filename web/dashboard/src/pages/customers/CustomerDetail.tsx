import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { customerPortal, customers, mandates, payments, subscriptions, virtualAccounts } from '../../api/endpoints';
import type { CustomerPortalSession, PaymentMethodToken } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { DescriptionList, JsonViewer, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize } from '../../lib/format';
import { useCan } from '../../lib/permissions';
import { useApiMutation } from '../../lib/useApiMutation';
import { useConnections } from '../../lib/queries';
import { CreateMandate } from '../mandates/CreateMandate';
import { CreateSubscription } from '../subscriptions/CreateSubscription';
import { formatAddress } from '../../lib/invoices';
import { CustomerDataExportDialog } from './CustomerDataExportDialog';
import { CustomerPortalDialog } from './CustomerPortalDialog';
import { CustomerTaxDialog } from './CustomerTaxDialog';
import { VAStatusBadge, maskAccount, titleOf, useCanWriteVA } from '../vaccounts/virtualAccount';

export function maskedMethod(m: PaymentMethodToken): string {
  if (m.card) {
    const exp = m.card.exp_month && m.card.exp_year ? ` · exp ${String(m.card.exp_month).padStart(2, '0')}/${m.card.exp_year}` : '';
    return `${humanize(m.card.brand ?? 'card')} •••• ${m.card.last4 ?? '????'}${exp}${m.card.issuer_country ? ` · ${m.card.issuer_country}` : ''}`;
  }
  if (m.upi) return `UPI ${m.upi.vpa_masked ?? m.upi.payer_vpa_masked ?? ''}`.trim();
  return humanize(m.type);
}

export default function CustomerDetail() {
  const { id = '' } = useParams();
  const conns = useConnections();
  const [removing, setRemoving] = useState<PaymentMethodToken | null>(null);
  const [revoking, setRevoking] = useState<CustomerPortalSession | null>(null);
  const [creating, setCreating] = useState(false);
  const canManage = useCan('customers:manage');
  const canMandate = useCan('mandates:manage');
  const canPii = useCan('customers:read_pii');
  const canExportData = useCan('customers:export_data');
  const canOpenVA = useCanWriteVA();
  const [showPii, setShowPii] = useState(false);
  const [editing, setEditing] = useState({ key: 0, open: false }); // a new key each time: the dialog starts from the saved values
  const [portal, setPortal] = useState({ key: 0, open: false }); // a new key each time: a link is shown only once
  const [exporting, setExporting] = useState({ key: 0, open: false });
  const q = useQuery({ queryKey: ['customers', 'detail', id, showPii], queryFn: () => customers.get(id, showPii), placeholderData: (prev) => prev });
  const methods = useQuery({ queryKey: ['customers', 'methods', id], queryFn: () => customers.paymentMethods(id), enabled: q.isSuccess });
  const links = useQuery({
    queryKey: ['customers', 'portal-links', id],
    queryFn: () => customerPortal.list({ customer: id, status: 'open', limit: 20 }),
    enabled: q.isSuccess && !q.data?.anonymised,
  });
  const revoke = useApiMutation({
    fn: (cps: string, key) => customerPortal.expire(cps, key),
    invalidate: [['customers', 'portal-links', id]],
    silentError: true,
    successMessage: 'Portal link expired.',
  });
  const [subscribing, setSubscribing] = useState(false);
  const subs = useQuery({ queryKey: ['subscriptions', 'by-customer', id], queryFn: () => subscriptions.list({ customer_id: id, limit: 50 }), enabled: q.isSuccess });
  const mds = useQuery({ queryKey: ['mandates', 'by-customer', id], queryFn: () => mandates.list({ customer_id: id, limit: 50 }), enabled: q.isSuccess });
  const pays = useQuery({ queryKey: ['payments', 'by-customer', id], queryFn: () => payments.list({ customer_id: id, limit: 10 }), enabled: q.isSuccess });
  const vas = useQuery({
    queryKey: ['virtual_accounts', 'by-customer', id],
    queryFn: () => virtualAccounts.list({ customer_id: id, limit: 10 }),
    enabled: q.isSuccess,
  });
  const remove = useApiMutation({
    fn: (pmt: string, key) => customers.deletePaymentMethod(id, pmt, key),
    invalidate: [['customers', 'methods', id]],
    silentError: true,
    successMessage: 'Saved payment method removed.',
  });

  if (q.isPending) return <Loading label="Loading customer…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} />;
  const c = q.data;

  return (
    <>
      <PageHeader breadcrumb={{ to: '/customers', label: 'Customers' }} title={c.anonymised ? 'Anonymised customer' : (c.name ?? c.id)} subtitle={<Mono>{c.id}</Mono>} />
      <Section
        title="Customer"
        id="customer-summary"
        actions={
          <>
            {canPii && !c.anonymised && (
              <Button size="sm" aria-pressed={showPii} loading={q.isPlaceholderData} onClick={() => setShowPii(!showPii)}>
                {showPii ? 'Hide personal data' : 'Show personal data'}
              </Button>
            )}
            {canManage && !c.anonymised && (
              <Button size="sm" onClick={() => setEditing({ key: Date.now(), open: true })}>
                Edit tax details
              </Button>
            )}
            {canManage && !c.anonymised && (
              <Button size="sm" onClick={() => setPortal({ key: Date.now(), open: true })}>
                Open customer portal
              </Button>
            )}
            {canExportData && (
              <Button size="sm" onClick={() => setExporting({ key: Date.now(), open: true })}>
                Export customer data
              </Button>
            )}
          </>
        }
      >
        {!showPii && !c.anonymised && <p className="muted small">Contact and tax details are masked.{canPii ? ' Showing them is recorded in the audit log.' : ''}</p>}
        <DescriptionList
          items={[
            ['Name', c.name ?? '—'],
            ['Email', c.email ?? '—'],
            ['Phone', c.phone ?? '—'],
            ['Reference', c.reference ?? '—'],
            ['GSTIN or tax number', c.tax_id ?? '—'],
            ['Billing address', formatAddress(c.address)],
            ['Anonymised', c.anonymised ? 'Yes' : 'No'],
            ['Created', formatDateTime(c.created_at)],
          ]}
        />
        {Object.keys(c.metadata ?? {}).length > 0 && <JsonViewer value={c.metadata} label="Metadata" collapsed />}
      </Section>

      <Section title="Saved payment methods (masked)" id="customer-methods">
        <QueryState query={methods} isEmpty={(methods.data?.data.length ?? 0) === 0} empty={<EmptyState title="No saved methods" />}>
          <Table
            caption="Saved payment methods"
            captionHidden
            rows={methods.data?.data ?? []}
            rowKey={(m) => m.id}
            columns={[
              { header: 'Method', cell: (m) => maskedMethod(m) },
              { header: 'Token', cell: (m) => <Mono>{m.id}</Mono>, priority: 'low' },
              { header: 'Connection', cell: (m) => conns.name(m.connection_id) },
              {
                header: 'Portability',
                cell: (m) =>
                  m.portable ? <Badge tone="success">Portable</Badge> : <Badge tone="info">Only on its connection</Badge>,
              },
              { header: 'Token kind', cell: (m) => humanize(m.provider_token_kind), priority: 'low' },
              {
                header: <span className="sr-only">Actions</span>,
                cell: (m) =>
                  canManage && (
                    <Button size="sm" variant="danger" onClick={() => setRemoving(m)}>
                      Remove
                    </Button>
                  ),
              },
            ]}
          />
        </QueryState>
      </Section>

      {!c.anonymised && (
        <Section title="Open portal links" id="customer-portal-links">
          <QueryState
            query={links}
            isEmpty={(links.data?.data.length ?? 0) === 0}
            empty={<EmptyState title="No open portal links">Links you create with “Open customer portal” are listed here until they expire.</EmptyState>}
          >
            <Table
              caption="Open portal links"
              captionHidden
              rows={links.data?.data ?? []}
              rowKey={(s) => s.id}
              columns={[
                { header: 'Link', cell: (s) => <Mono>{s.id}</Mono> },
                { header: 'Created', cell: (s) => formatDateTime(s.created_at) },
                { header: 'Works until', cell: (s) => formatDateTime(s.expires_at) },
                { header: 'Last opened', cell: (s) => (s.last_used_at ? formatDateTime(s.last_used_at) : 'Not yet') },
                {
                  header: 'Customer can',
                  cell: (s) => (s.allow_details_update ? 'Update their details' : 'View and remove methods'),
                  priority: 'low',
                },
                {
                  header: <span className="sr-only">Actions</span>,
                  cell: (s) =>
                    canManage && (
                      <Button size="sm" variant="danger" onClick={() => setRevoking(s)}>
                        Expire<span className="sr-only"> link {s.id}</span>
                      </Button>
                    ),
                },
              ]}
            />
            {links.data?.has_more && <p className="muted small">Showing the 20 newest open links.</p>}
          </QueryState>
        </Section>
      )}

      <Section
        title="Subscriptions"
        id="customer-subscriptions"
        actions={
          canMandate &&
          !c.anonymised && (
            <Button size="sm" onClick={() => setSubscribing(true)}>
              Create subscription
            </Button>
          )
        }
      >
        <QueryState query={subs} isEmpty={(subs.data?.data.length ?? 0) === 0} empty={<EmptyState title="No subscriptions" />}>
          <Table
            caption="Subscriptions"
            captionHidden
            rows={subs.data?.data ?? []}
            rowKey={(s) => s.id}
            columns={[
              { header: 'Plan', cell: (s) => <Link to={`/subscriptions/${s.id}`}>{s.plan_name}</Link> },
              { header: 'Status', cell: (s) => <StatusBadge status={s.status} /> },
              { header: 'Amount', align: 'right', cell: (s) => <Money amount={s.amount} currency={s.currency} /> },
              { header: 'Next billing', cell: (s) => formatDateTime(s.next_billing_at) },
            ]}
          />
        </QueryState>
      </Section>

      <Section
        title="Mandates"
        id="customer-mandates"
        actions={
          canMandate &&
          !c.anonymised && (
            <Button size="sm" onClick={() => setCreating(true)}>
              Set up recurring payments
            </Button>
          )
        }
      >
        <QueryState query={mds} isEmpty={(mds.data?.data.length ?? 0) === 0} empty={<EmptyState title="No mandates" />}>
          <Table
            caption="Mandates"
            captionHidden
            rows={mds.data?.data ?? []}
            rowKey={(m) => m.id}
            columns={[
              { header: 'Mandate', cell: (m) => <Link to={`/mandates/${m.id}`} className="mono">{m.id}</Link> },
              { header: 'Status', cell: (m) => <StatusBadge status={m.status} /> },
              { header: 'Max amount', align: 'right', cell: (m) => <Money amount={m.max_amount} currency={m.currency} /> },
              { header: 'Frequency', cell: (m) => humanize(m.frequency) },
            ]}
          />
        </QueryState>
      </Section>

      <Section
        title="Virtual accounts"
        id="customer-virtual-accounts"
        actions={
          <>
            {vas.data?.has_more && <Link to={`/virtual-accounts?customer_id=${encodeURIComponent(id)}`}>All virtual accounts</Link>}
            {canOpenVA && !c.anonymised && (
              <Link to={`/virtual-accounts/new?customer_id=${encodeURIComponent(id)}`} className="btn btn--secondary btn--sm">
                Open a virtual account
              </Link>
            )}
          </>
        }
      >
        <QueryState
          query={vas}
          isEmpty={(vas.data?.data.length ?? 0) === 0}
          empty={<EmptyState title="No virtual accounts">An account number for this customer’s bank transfers, matched to them automatically.</EmptyState>}
        >
          <Table
            caption="Virtual accounts"
            captionHidden
            rows={vas.data?.data ?? []}
            rowKey={(a) => a.id}
            columns={[
              { header: 'Account', cell: (a) => <Link to={`/virtual-accounts/${a.id}`}>{titleOf(a)}</Link> },
              { header: 'Status', cell: (a) => <VAStatusBadge status={a.status} /> },
              {
                header: 'Pay to',
                cell: (a) => <Mono>{[a.bank_account ? maskAccount(a.bank_account.account_number) : null, a.vpa ?? null].filter(Boolean).join(' · ') || '—'}</Mono>,
              },
              { header: 'Received', align: 'right', cell: (a) => <Money amount={a.amount_received} currency={a.currency} /> },
            ]}
          />
        </QueryState>
      </Section>

      <Section title="Recent payments" id="customer-payments" actions={<Link to={`/payments?customer_id=${encodeURIComponent(id)}`}>All payments</Link>}>
        <QueryState query={pays} isEmpty={(pays.data?.data.length ?? 0) === 0} empty={<EmptyState title="No payments" />}>
          <Table
            caption="Recent payments"
            captionHidden
            rows={pays.data?.data ?? []}
            rowKey={(p) => p.id}
            columns={[
              { header: 'Payment', cell: (p) => <Link to={`/payments/${p.id}`} className="mono">{p.id}</Link> },
              { header: 'Amount', align: 'right', cell: (p) => <Money amount={p.amount} currency={p.currency} /> },
              { header: 'Status', cell: (p) => <StatusBadge status={p.status} /> },
              { header: 'Created', cell: (p) => formatDateTime(p.created_at) },
            ]}
          />
        </QueryState>
      </Section>

      <CustomerTaxDialog key={editing.key} open={editing.open} onClose={() => setEditing((e) => ({ ...e, open: false }))} customer={c} full={showPii} />
      <CustomerPortalDialog key={`portal-${portal.key}`} open={portal.open} onClose={() => setPortal((p) => ({ ...p, open: false }))} customerId={id} />
      <CustomerDataExportDialog
        key={`export-${exporting.key}`}
        open={exporting.open}
        onClose={() => setExporting((x) => ({ ...x, open: false }))}
        customerId={id}
      />
      <CreateSubscription open={subscribing} onClose={() => setSubscribing(false)} customerId={id} />
      <CreateMandate open={creating} onClose={() => setCreating(false)} customerId={id} />
      <ConfirmDialog
        open={revoking !== null}
        onClose={() => setRevoking(null)}
        title="Expire portal link"
        confirmLabel="Expire link"
        onConfirm={() => revoke.mutateAsync(revoking!.id)}
        effect={
          <p>
            The link <strong className="mono">{revoking?.id}</strong> stops working at once. Anyone who has it, including the customer, sees
            that the link has expired. Create a new link when the customer needs one.
          </p>
        }
      />
      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        title="Remove saved payment method"
        confirmLabel="Remove method"
        onConfirm={() => remove.mutateAsync(removing!.id)}
        effect={
          <p>
            <strong>{removing ? maskedMethod(removing) : ''}</strong> will be detached from this customer and can no longer be used for
            future payments or mandates. Past payments are not affected.
          </p>
        }
      />
    </>
  );
}

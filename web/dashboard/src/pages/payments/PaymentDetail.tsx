import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useParams } from 'react-router-dom';
import { payments, refunds, routing } from '../../api/endpoints';
import type { Payment, PaymentAttempt, TimelineEntry } from '../../api/types';
import { Badge, StatusBadge, UncertainBadge } from '../../components/Badge';
import { Callout, DescriptionList, JsonViewer, Money, Mono, PageHeader, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { Tabs } from '../../components/Tabs';
import { formatDateTime, formatTimeMs, humanize } from '../../lib/format';
import { useConnections } from '../../lib/queries';
import { DecisionView } from '../routing/DecisionView';
import { PaymentInvoice } from '../invoices/PaymentInvoice';
import { PaymentActions } from './PaymentActions';
import { AttemptTimeline, explainFailoverReason } from './Timeline';
import { bankTransferOf } from '../vaccounts/virtualAccount';
import { PaymentTransfers } from '../transfers/PaymentTransfers';

function methodSummary(p: Payment): string {
  const m = p.payment_method;
  if (!m) return '—';
  const parts = [humanize(m.type)];
  if (m.upi?.flow) parts.push(m.upi.flow);
  if (m.upi?.payer_vpa_masked) parts.push(m.upi.payer_vpa_masked);
  const card = m.details?.card;
  if (card?.brand) parts.push(card.brand);
  if (card?.last4) parts.push(`•••• ${card.last4}`);
  if (m.netbanking?.bank_code) parts.push(m.netbanking.bank_code);
  if (m.wallet?.provider) parts.push(m.wallet.provider);
  const transfer = bankTransferOf(p);
  if (transfer?.mode) parts.push(transfer.mode);
  return parts.join(' · ');
}

function reached(v: PaymentAttempt['reached_provider'] | PaymentAttempt['reached_customer']): string {
  if (v === true || v === 'yes') return 'Yes';
  if (v === false || v === 'no') return 'No';
  if (v === 'maybe') return 'Maybe (unknown)';
  return String(v ?? '—');
}

export default function PaymentDetail() {
  const { id = '' } = useParams();
  const [tab, setTab] = useState('timeline');
  const conns = useConnections();
  const q = useQuery({ queryKey: ['payments', 'detail', id], queryFn: () => payments.get(id) });
  const timeline = useQuery({ queryKey: ['payments', 'timeline', id], queryFn: () => payments.timeline(id), enabled: q.isSuccess });
  const decisions = useQuery({
    queryKey: ['payments', 'decisions', id],
    queryFn: () => routing.decisions(id),
    enabled: q.isSuccess && tab === 'routing',
  });
  const refundList = useQuery({
    queryKey: ['refunds', 'by-payment', id],
    queryFn: () => refunds.list({ payment_id: id, limit: 100 }),
    enabled: q.isSuccess && tab === 'refunds',
  });

  if (q.isPending) return <Loading label="Loading payment…" />;
  if (!q.data) return <ErrorState error={q.error} onRetry={() => void q.refetch()} title="Could not load payment" />;
  const p = q.data;
  const attempts = [...(p.attempts ?? [])].sort((a, b) => a.sequence - b.sequence);
  const transfer = bankTransferOf(p);
  const eventEntries: TimelineEntry[] = (timeline.data?.entries ?? []).filter(
    (e) => e.kind === 'event' || e.kind === 'webhook_delivery' || e.kind === 'inbound_webhook',
  );

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/payments', label: 'Payments' }}
        title={
          <>
            <Money amount={p.amount} currency={p.currency} /> <StatusBadge status={p.status} />
          </>
        }
        subtitle={
          <>
            <Mono>{p.id}</Mono> · order {p.order_id}
            {p.simulated ? ' · simulated (sandbox)' : ''}
          </>
        }
        actions={<PaymentActions payment={p} />}
      />

      {p.outcome_uncertain && (
        <Callout tone="warning">
          <UncertainBadge /> PayMesh could not yet confirm the provider outcome. It will not fail over while money might have moved;
          it is resolving the outcome by status inquiry. Use “Sync with provider” to check now.
        </Callout>
      )}
      {p.late_success && (
        <Callout tone="warning">
          This payment succeeded <strong>after</strong> it had been marked failed, expired or cancelled (late success). Check
          whether the order should be fulfilled or refunded.
        </Callout>
      )}

      {p.capture_failed && (
        <Callout tone="warning">
          The provider reported that a capture <strong>did not go through</strong>, so the money has not arrived. The
          payment’s events show the reason. Check the provider’s dashboard before you ship the order.
        </Callout>
      )}
      {p.duplicate_detected && (
        <Callout tone="warning">
          The customer was <strong>charged twice</strong>. Refund the duplicate charge with “Refund”, or in the provider’s
          dashboard if the provider cannot refund a single charge of an order.
        </Callout>
      )}

      <Section title="Summary" id="pay-summary">
        <DescriptionList
          items={[
            ['Amount', <Money key="a" amount={p.amount} currency={p.currency} />],
            ['Captured', <Money key="c" amount={p.amount_captured} currency={p.currency} />],
            p.capture_method === 'manual' ? ['Capturable', <Money key="cc" amount={p.amount_capturable} currency={p.currency} />] : null,
            ['Refunded', <Money key="r" amount={p.amount_refunded} currency={p.currency} />],
            ['Refund pending', <Money key="rp" amount={p.amount_refund_pending} currency={p.currency} />],
            ['Method', methodSummary(p)],
            transfer ? ['Transfer mode', transfer.mode ?? '—'] : null,
            transfer ? ['Payer’s account', transfer.payer_account_last4 ? <Mono key="pa">•••• {transfer.payer_account_last4}</Mono> : 'Not sent by the bank'] : null,
            transfer ? ['Payer’s IFSC', transfer.payer_ifsc ? <Mono key="pi">{transfer.payer_ifsc}</Mono> : 'Not sent by the bank'] : null,
            ['Capture method', humanize(p.capture_method)],
            ['Connection', p.connection_id ? <Link to={`/providers/${p.connection_id}`}>{conns.name(p.connection_id)}</Link> : '—'],
            ['Provider', p.provider ?? '—'],
            p.failure_code ? ['Failure', `${p.failure_code}${p.failure_message ? ` — ${p.failure_message}` : ''}`] : null,
            p.customer_id ? ['Customer', <Link key="cu" to={`/customers/${p.customer_id}`}>{p.customer_id}</Link>] : null,
            p.mandate_id ? ['Mandate', <Link key="m" to={`/mandates/${p.mandate_id}`}>{p.mandate_id}</Link>] : null,
            p.checkout_session_id ? ['Checkout session', <Mono key="cs">{p.checkout_session_id}</Mono>] : null,
            p.qr_code_id ? ['UPI QR code', <Link key="qr" to={`/qr-codes/${p.qr_code_id}`} className="mono">{p.qr_code_id}</Link>] : null,
            p.virtual_account_id
              ? ['Virtual account', <Link key="va" to={`/virtual-accounts/${p.virtual_account_id}`} className="mono">{p.virtual_account_id}</Link>]
              : null,
            p.description ? ['Description', p.description] : null,
            ['Created', formatDateTime(p.created_at)],
            ['Updated', formatDateTime(p.updated_at)],
            p.expires_at ? ['Expires', formatDateTime(p.expires_at)] : null,
          ]}
        />
        {Object.keys(p.metadata ?? {}).length > 0 && <JsonViewer value={p.metadata} label="Metadata" collapsed />}
      </Section>

      {p.status === 'succeeded' && p.amount_captured > 0 && <PaymentInvoice payment={p} />}
      {p.status === 'succeeded' && p.amount_captured > 0 && <PaymentTransfers payment={p} />}

      <Tabs
        label="Payment details"
        value={tab}
        onChange={setTab}
        items={[
          {
            id: 'timeline',
            label: 'Timeline',
            content: (
              <QueryState
                query={timeline}
                isEmpty={(timeline.data?.entries.length ?? 0) === 0}
                empty={<EmptyState title="No timeline entries yet" />}
              >
                <p className="muted small">Times are UTC (HH:MM:SS.mmm). Expand an entry to see the raw, redacted details.</p>
                <AttemptTimeline entries={timeline.data?.entries ?? []} attempts={attempts} />
              </QueryState>
            ),
          },
          {
            id: 'attempts',
            label: `Attempts (${attempts.length})`,
            content:
              attempts.length === 0 ? (
                <EmptyState title="No attempts">The payment has not been sent to a provider yet.</EmptyState>
              ) : (
                <Table
                  caption="Attempts"
                  captionHidden
                  rows={attempts}
                  rowKey={(a) => a.id}
                  columns={[
                    { header: '#', cell: (a) => a.sequence, align: 'right' },
                    { header: 'Attempt', cell: (a) => <Mono>{a.id}</Mono> },
                    { header: 'Connection', cell: (a) => `${conns.name(a.connection_id)} (${a.provider})` },
                    { header: 'Status', cell: (a) => <StatusBadge status={a.status} /> },
                    { header: 'Reached provider', cell: (a) => reached(a.reached_provider) },
                    { header: 'Reached customer', cell: (a) => reached(a.reached_customer) },
                    {
                      header: 'Failure / failover',
                      cell: (a) => (
                        <>
                          {a.failure_code && (
                            <div>
                              {a.failure_code}
                              {a.failure_category ? ` (${humanize(a.failure_category)})` : ''}
                            </div>
                          )}
                          {a.failover_reason && <div className="small">Failed over because {explainFailoverReason(a.failover_reason)}.</div>}
                          {a.reattempt_reason === 'authentication_required' && (
                            <div className="small">Re-attempted on the same connection with 3-D Secure (not a failover).</div>
                          )}
                          {a.three_ds_requested && !a.reattempt_reason && <div className="small">3-D Secure requested.</div>}
                          {!a.failure_code && !a.failover_reason && !a.reattempt_reason && !a.three_ds_requested && '—'}
                        </>
                      ),
                    },
                    {
                      header: 'References',
                      priority: 'low',
                      cell: (a) => (
                        <span className="small">
                          ref {a.provider_reference}
                          {a.provider_payment_id ? ` · provider ${a.provider_payment_id}` : ''}
                          {a.utr ? ` · UTR ${a.utr}` : ''}
                          {a.rrn ? ` · RRN ${a.rrn}` : ''}
                          {a.arn ? ` · ARN ${a.arn}` : ''}
                        </span>
                      ),
                    },
                    {
                      header: 'Sent / completed',
                      priority: 'low',
                      cell: (a) => (
                        <span className="small mono">
                          {a.request_sent_at ? formatTimeMs(a.request_sent_at) : '—'} / {a.completed_at ? formatTimeMs(a.completed_at) : '—'}
                        </span>
                      ),
                    },
                  ]}
                />
              ),
          },
          {
            id: 'routing',
            label: 'Routing',
            content: (
              <QueryState
                query={decisions}
                isEmpty={(decisions.data?.data.length ?? 0) === 0}
                empty={<EmptyState title="No routing decisions recorded" />}
              >
                {(decisions.data?.data ?? []).map((d, i) => (
                  <Section key={d.id ?? i} title={`Decision ${i + 1}${d.id ? ` (${d.id})` : ''}`} id={`dec-${i}`}>
                    <DecisionView decision={d} currency={p.currency} />
                  </Section>
                ))}
              </QueryState>
            ),
          },
          {
            id: 'events',
            label: 'Events & webhooks',
            content: (
              <QueryState query={timeline} isEmpty={eventEntries.length === 0} empty={<EmptyState title="No events yet" />}>
                <Table
                  caption="Events and webhook deliveries"
                  captionHidden
                  rows={eventEntries}
                  rowKey={(e, i) => `${e.at}-${i}`}
                  columns={[
                    { header: 'Time (UTC)', cell: (e) => <span className="mono">{formatTimeMs(e.at)}</span> },
                    { header: 'Kind', cell: (e) => humanize(e.kind) },
                    { header: 'Description', cell: (e) => e.message },
                    {
                      header: 'Event',
                      cell: (e) =>
                        typeof e.details?.event_id === 'string' ? (
                          <Link to={`/developers/events/${e.details.event_id}`} className="mono">
                            {e.details.event_id}
                          </Link>
                        ) : (
                          '—'
                        ),
                    },
                  ]}
                />
              </QueryState>
            ),
          },
          {
            id: 'refunds',
            label: 'Refunds',
            content: (
              <QueryState
                query={refundList}
                isEmpty={(refundList.data?.data.length ?? 0) === 0}
                empty={<EmptyState title="No refunds for this payment" />}
              >
                <Table
                  caption="Refunds for this payment"
                  captionHidden
                  rows={refundList.data?.data ?? []}
                  rowKey={(r) => r.id}
                  columns={[
                    { header: 'Refund', cell: (r) => <Link to={`/refunds/${r.id}`} className="mono">{r.id}</Link> },
                    { header: 'Amount', align: 'right', cell: (r) => <Money amount={r.amount} currency={r.currency} /> },
                    { header: 'Status', cell: (r) => <StatusBadge status={r.status} /> },
                    { header: 'Origin', cell: (r) => (r.origin === 'merchant' ? 'Merchant' : <Badge tone="info">{humanize(r.origin)}</Badge>) },
                    { header: 'Created', cell: (r) => formatDateTime(r.created_at) },
                  ]}
                />
              </QueryState>
            ),
          },
        ]}
      />
    </>
  );
}

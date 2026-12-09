import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { payments } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { Payment, PaymentListFilters } from '../../api/types';
import { StatusBadge, UncertainBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { FirstPayment } from '../../components/FirstPayment';
import { CheckboxField, SelectField, TextField } from '../../components/Field';
import { Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { dayStart, formatDateTime, humanize } from '../../lib/format';
import { amountHelp, parseMajorToMinor } from '../../lib/money';
import { CURRENCIES, METHODS, PAYMENT_STATUSES, useConnections, useDays, useTenant } from '../../lib/queries';

const FILTER_KEYS = [
  'status',
  'order_id',
  'customer_id',
  'provider',
  'connection_id',
  'payment_method_type',
  'currency',
  'created_from',
  'created_to',
  'amount_min',
  'amount_max',
  'outcome_uncertain',
] as const;
type FilterKey = (typeof FILTER_KEYS)[number];
type Filters = Record<FilterKey, string>;

const ID_ROUTES: [string, string][] = [
  ['pay_', '/payments/'],
  ['plink_', '/payment-links/'],
  ['rfd_', '/refunds/'],
  ['inv_', '/invoices/'],
  ['cus_', '/customers/'],
  ['mdt_', '/mandates/'],
  ['sub_', '/subscriptions/'],
  ['dsp_', '/disputes/'],
  ['evt_', '/developers/events/'],
  ['conn_', '/providers/'],
  ['rtp_', '/routing/'],
  ['rcn_', '/reconciliation/'],
  ['stl_', '/payouts/'],
  ['whe_', '/webhooks/'],
];

function readFilters(params: URLSearchParams): Filters {
  return Object.fromEntries(FILTER_KEYS.map((k) => [k, params.get(k) ?? ''])) as Filters;
}

/** Converts UI filters into the API's query parameters (04 §4.3.4). */
export function toApiFilters(f: Filters, fallbackCurrency: string, tz = 'UTC'): { query: PaymentListFilters; errors: Partial<Filters> } {
  const errors: Partial<Filters> = {};
  const cur = f.currency || fallbackCurrency;
  const q: PaymentListFilters = {
    status: f.status || undefined,
    order_id: f.order_id || undefined,
    customer_id: f.customer_id || undefined,
    provider: f.provider || undefined,
    connection_id: f.connection_id || undefined,
    payment_method_type: f.payment_method_type || undefined,
    currency: f.currency || undefined,
    'created[gte]': dayStart(f.created_from, tz),
    'created[lt]': dayStart(f.created_to, tz, 1),
    outcome_uncertain: f.outcome_uncertain === 'true' ? 'true' : undefined,
  };
  if (f.amount_min) {
    const v = parseMajorToMinor(f.amount_min, cur);
    if (v === null) errors.amount_min = amountHelp(cur);
    else q['amount[gte]'] = String(v);
  }
  if (f.amount_max) {
    const v = parseMajorToMinor(f.amount_max, cur);
    if (v === null) errors.amount_max = amountHelp(cur);
    else q['amount[lte]'] = String(v);
  }
  return { query: q, errors };
}

export default function PaymentsList() {
  const [params, setParams] = useSearchParams();
  const navigate = useNavigate();
  const applied = readFilters(params);
  const [draft, setDraft] = useState<Filters>(applied);
  const [search, setSearch] = useState('');
  const conns = useConnections();
  const tenant = useTenant();
  const days = useDays();
  const fallbackCurrency = tenant.data?.default_currency ?? 'INR';
  const { query, errors } = toApiFilters(applied, fallbackCurrency, days.tz);
  const hasErrors = Object.keys(errors).length > 0;

  const list = useCursorList<Payment>(['payments', 'list', query], (c) => payments.list({ ...query, ...c }), {
    enabled: !hasErrors && (days.ready || !(applied.created_from || applied.created_to)),
  });

  const set = (k: FilterKey, v: string) => setDraft((d) => ({ ...d, [k]: v }));

  const apply = (e: FormEvent) => {
    e.preventDefault();
    const next = new URLSearchParams();
    for (const k of FILTER_KEYS) if (draft[k]) next.set(k, draft[k]);
    setParams(next);
  };

  const clear = () => {
    setDraft(readFilters(new URLSearchParams()));
    setParams(new URLSearchParams());
  };

  const onSearch = (e: FormEvent) => {
    e.preventDefault();
    const s = search.trim();
    if (!s) return;
    const route = ID_ROUTES.find(([prefix]) => s.startsWith(prefix));
    if (route) {
      navigate(`${route[1]}${encodeURIComponent(s)}`);
      return;
    }
    // Otherwise treat it as a merchant order ID (indexed lookup).
    const next = new URLSearchParams();
    next.set('order_id', s);
    setDraft({ ...readFilters(new URLSearchParams()), order_id: s });
    setParams(next);
  };

  const activeCount = FILTER_KEYS.filter((k) => applied[k]).length;

  return (
    <>
      <PageHeader title="Payments" subtitle="Search and filter payments. Amounts are PayMesh records, not bank settlement." />

      <form className="searchbar" role="search" onSubmit={onSearch} aria-label="Search payments by ID">
        <TextField
          label="Search by PayMesh ID or order ID"
          placeholder="pay_…, rfd_…, inv_…, cus_… or an order ID"
          value={search}
          onChange={(e) => setSearch(e.target.value)}
        />
        <Button type="submit" variant="primary">
          Search
        </Button>
      </form>

      <details className="filters" open={activeCount > 0}>
        <summary>Filters{activeCount > 0 ? ` (${activeCount} active)` : ''}</summary>
        <form onSubmit={apply} className="filters__form" aria-label="Payment filters">
          <SelectField
            label="Status"
            value={draft.status}
            onChange={(e) => set('status', e.target.value)}
            placeholder="Any status"
            options={PAYMENT_STATUSES.map((s) => ({ value: s, label: humanize(s) }))}
          />
          <TextField label="Order ID" value={draft.order_id} onChange={(e) => set('order_id', e.target.value)} />
          <TextField label="Customer ID" placeholder="cus_…" value={draft.customer_id} onChange={(e) => set('customer_id', e.target.value)} />
          <TextField label="Provider" placeholder="e.g. razorpay" value={draft.provider} onChange={(e) => set('provider', e.target.value)} />
          <SelectField
            label="Connection"
            value={draft.connection_id}
            onChange={(e) => set('connection_id', e.target.value)}
            placeholder="Any connection"
            options={conns.options}
          />
          <SelectField
            label="Method"
            value={draft.payment_method_type}
            onChange={(e) => set('payment_method_type', e.target.value)}
            placeholder="Any method"
            options={METHODS.map((m) => ({ value: m, label: humanize(m) }))}
          />
          <SelectField
            label="Currency"
            value={draft.currency}
            onChange={(e) => set('currency', e.target.value)}
            placeholder="Any currency"
            options={CURRENCIES}
          />
          <TextField label="Created from" hint={days.hint} type="date" value={draft.created_from} onChange={(e) => set('created_from', e.target.value)} />
          <TextField label="Created to (inclusive)" hint={days.hint} type="date" value={draft.created_to} onChange={(e) => set('created_to', e.target.value)} />
          <TextField
            label="Amount from"
            hint={`Major units of ${draft.currency || fallbackCurrency}`}
            inputMode="decimal"
            value={draft.amount_min}
            error={errors.amount_min}
            onChange={(e) => set('amount_min', e.target.value)}
          />
          <TextField
            label="Amount to"
            hint={`Major units of ${draft.currency || fallbackCurrency}`}
            inputMode="decimal"
            value={draft.amount_max}
            error={errors.amount_max}
            onChange={(e) => set('amount_max', e.target.value)}
          />
          <CheckboxField
            label="Only outcome uncertain"
            checked={draft.outcome_uncertain === 'true'}
            onChange={(e) => set('outcome_uncertain', e.target.checked ? 'true' : '')}
          />
          <div className="form-actions">
            <Button onClick={clear}>Clear</Button>
            <Button type="submit" variant="primary">
              Apply filters
            </Button>
          </div>
        </form>
      </details>

      {!hasErrors && (
        <QueryState
          query={list}
          isEmpty={list.items.length === 0}
          empty={
            <EmptyState title={activeCount ? 'No payments match these filters' : 'No payments yet'}>
              {activeCount ? 'Try widening the filters.' : <FirstPayment />}
            </EmptyState>
          }
        >
          <Table
            caption="Payments"
            captionHidden
            rows={list.items}
            rowKey={(p) => p.id}
            columns={[
              { header: 'Payment', cell: (p) => <Link to={`/payments/${p.id}`} className="mono">{p.id}</Link> },
              { header: 'Amount', align: 'right', cell: (p) => <Money amount={p.amount} currency={p.currency} /> },
              {
                header: 'Status',
                cell: (p) => (
                  <span className="badge-stack">
                    <StatusBadge status={p.status} />
                    {p.outcome_uncertain && <UncertainBadge />}
                  </span>
                ),
              },
              { header: 'Order ID', cell: (p) => p.order_id },
              { header: 'Method', cell: (p) => humanize(p.payment_method?.type), priority: 'low' },
              { header: 'Connection', cell: (p) => (p.connection_id ? conns.name(p.connection_id) : '—'), priority: 'low' },
              { header: 'Created', cell: (p) => formatDateTime(p.created_at) },
            ]}
          />
          <Pagination
            page={list.page}
            hasPrev={list.hasPrev}
            hasNext={list.hasNext}
            onPrev={list.prev}
            onNext={list.next}
            isFetching={list.isFetching}
          />
        </QueryState>
      )}
    </>
  );
}

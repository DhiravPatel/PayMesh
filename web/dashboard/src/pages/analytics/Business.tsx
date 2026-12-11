import { useState } from 'react';
import type { ReactNode } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { analytics } from '../../api/endpoints';
import type {
  AnalyticsBreakdownDimension,
  AnalyticsBreakdownRow,
  AnalyticsCustomers,
  AnalyticsFunnel,
  AnalyticsFunnelStep,
  AnalyticsInterval,
  AnalyticsRevenue,
  AnalyticsTopCustomer,
} from '../../api/types';
import { SelectField } from '../../components/Field';
import { GroupedBarChart } from '../../components/GroupedBarChart';
import type { GlyphName } from '../../components/Icon';
import { Metric } from '../../components/Metric';
import { Section } from '../../components/Misc';
import { EmptyState, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatDate, formatPercent } from '../../lib/format';
import { formatMoney, formatMoneyCompact } from '../../lib/money';
import { BREAKDOWN_DIMENSIONS, FUNNEL_STEPS, isFailureDimension, keyLabel, periodLabels } from './labels';
import { autoInterval, previousLabel } from './range';

/** What every business section asks for: the page's range and currency. */
export interface BusinessFilter {
  /** RFC 3339: the first day's start and the last day's end in the account's time zone. */
  from?: string;
  to?: string;
  /** Empty: the account's default currency. */
  currency: string;
  /** Days in the range, both ends included. */
  days: number;
  enabled: boolean;
}

const q = (f: BusinessFilter) => ({ from: f.from, to: f.to, currency: f.currency || undefined });

// ---------------------------------------------------------------------------
// Changes against the previous period
// ---------------------------------------------------------------------------

/**
 * The change of a figure against the period before: an arrow and a percentage (amounts and
 * counts, a fraction) or percentage points (rates, a difference); "—" when there is nothing to
 * compare with.
 */
export function Change({ value, points = false, digits = 1, against }: { value: number | null | undefined; points?: boolean; digits?: number; against: string }) {
  if (value === null || value === undefined || !Number.isFinite(value)) {
    return (
      <span className="delta">
        <span aria-hidden="true">—</span>
        <span className="sr-only">No comparison with {against}</span>
      </span>
    );
  }
  const pct = value * 100;
  const shown = Math.abs(pct).toFixed(digits);
  const dir = Number(shown) === 0 ? 'flat' : pct > 0 ? 'up' : 'down';
  return (
    <span className={`delta delta--${dir}`}>
      <span aria-hidden="true" className="delta__arrow">
        {dir === 'up' ? '▲' : dir === 'down' ? '▼' : '■'}
      </span>
      <span className="sr-only">{dir === 'up' ? 'Up' : dir === 'down' ? 'Down' : 'No change'} </span>
      {points ? `${shown} pp` : `${shown}%`}
      <span className="delta__against"> vs {against}</span>
    </span>
  );
}

interface Kpi {
  label: string;
  icon: GlyphName;
  value: string;
  change: number | null;
  points?: boolean;
  digits?: number;
}

function kpis(r: AnalyticsRevenue): Kpi[] {
  const c = r.current;
  const money = (v: number) => formatMoney(v, r.currency);
  return [
    { label: 'Gross volume', icon: 'volume', value: money(c.gross_volume), change: r.change.gross_volume },
    { label: 'Net volume', icon: 'payouts', value: money(c.net_volume), change: r.change.net_volume },
    { label: 'Succeeded payments', icon: 'payments', value: formatCount(c.succeeded), change: r.change.succeeded },
    { label: 'Success rate', icon: 'rate', value: formatPercent(c.success_rate), change: r.change.success_rate, points: true },
    { label: 'Average order value', icon: 'invoices', value: money(c.average_order_value), change: r.change.average_order_value },
    { label: 'Refund rate', icon: 'refunds', value: formatPercent(c.refund_rate, 2), change: r.change.refund_rate, points: true, digits: 2 },
    { label: 'Dispute rate', icon: 'disputes', value: formatPercent(c.dispute_rate, 2), change: r.change.dispute_rate, points: true, digits: 2 },
    { label: 'Paying customers', icon: 'customers', value: formatCount(c.customers), change: r.change.customers },
  ];
}

// ---------------------------------------------------------------------------
// Revenue: KPI cards and the chart
// ---------------------------------------------------------------------------

const REVENUE_SERIES = [
  { key: 'gross', label: 'Gross volume', className: 'chart__seg--ink' },
  { key: 'net', label: 'Net volume', className: 'chart__seg--mid' },
  { key: 'refunds', label: 'Refunds', className: 'chart__seg--light' },
];

const INTERVALS: { value: AnalyticsInterval; label: string; noun: string }[] = [
  { value: 'day', label: 'Daily', noun: 'day' },
  { value: 'week', label: 'Weekly', noun: 'week' },
  { value: 'month', label: 'Monthly', noun: 'month' },
];

export function RevenueSections({ filter }: { filter: BusinessFilter }) {
  const [picked, setPicked] = useState<AnalyticsInterval | ''>('');
  const auto = autoInterval(filter.days);
  const interval = picked || auto;
  const query = useQuery({
    queryKey: ['analytics', 'revenue', q(filter), interval],
    queryFn: () => analytics.revenue({ ...q(filter), interval }),
    enabled: filter.enabled,
    placeholderData: keepPreviousData,
  });
  const r = query.data;
  const against = previousLabel(filter.days);
  const noun = INTERVALS.find((i) => i.value === (r?.interval ?? interval))!.noun;
  const labels = periodLabels(r?.interval ?? interval, r?.timezone ?? 'UTC');
  const empty = !!r && r.current.payments === 0 && r.current.refunds === 0 && r.current.disputes === 0 && r.previous.payments === 0;

  return (
    <QueryState query={query} loadingLabel="Loading revenue…">
      {r && (
        <>
          <div className="metrics metrics--4" role="list" aria-label={`Key figures in ${r.currency}`}>
            {kpis(r).map((k) => (
              <div role="listitem" key={k.label}>
                <Metric label={k.label} icon={k.icon} value={k.value} note={<Change value={k.change} points={k.points} digits={k.digits} against={against} />} />
              </div>
            ))}
          </div>
          <p className="small muted analytics__label">{r.label}</p>
          <Section
            title="Revenue over time"
            id="an-revenue"
            actions={
              <SelectField
                label="Period length"
                value={picked}
                onChange={(e) => setPicked(e.target.value as AnalyticsInterval | '')}
                placeholder={`Automatic (${INTERVALS.find((i) => i.value === auto)!.label.toLowerCase()})`}
                options={INTERVALS.map(({ value, label }) => ({ value, label }))}
              />
            }
          >
            {empty ? (
              <EmptyState title={`No payments in ${r.currency} in this period`}>Choose a longer range or another currency.</EmptyState>
            ) : (
              <GroupedBarChart
                title={`Gross volume, net volume and refunds per ${noun} (${r.currency})`}
                points={r.periods.map((p) => ({ t: p.start, values: { gross: p.gross_volume, net: p.net_volume, refunds: p.refunded_amount } }))}
                series={REVENUE_SERIES}
                formatValue={(v) => formatMoney(Math.round(v), r.currency)}
                formatTick={(v) => formatMoneyCompact(Math.round(v), r.currency)}
                formatTime={labels.full}
                formatLabel={labels.short}
                tableLabel="revenue by period"
              />
            )}
          </Section>
        </>
      )}
    </QueryState>
  );
}

// ---------------------------------------------------------------------------
// Breakdown
// ---------------------------------------------------------------------------

/** A share as a bar beside its figure (the figure carries the value). */
function Share({ value }: { value: number }) {
  return (
    <span className="meter">
      <span className="meter__track" aria-hidden="true">
        <span className="meter__fill" style={{ width: `${Math.max(0, Math.min(1, value)) * 100}%` }} />
      </span>
      <span>{formatPercent(value)}</span>
    </span>
  );
}

type BreakdownLine = AnalyticsBreakdownRow & { isOther?: boolean };

export function BreakdownSection({ filter }: { filter: BusinessFilter }) {
  const [dimension, setDimension] = useState<Exclude<AnalyticsBreakdownDimension, 'weekday_hour'>>('method');
  const query = useQuery({
    queryKey: ['analytics', 'breakdown', q(filter), dimension],
    queryFn: () => analytics.breakdown({ ...q(filter), dimension }),
    enabled: filter.enabled,
    placeholderData: keepPreviousData,
  });
  const b = query.data;
  const failures = isFailureDimension(dimension);
  const dim = BREAKDOWN_DIMENSIONS.find((d) => d.value === dimension)!;
  // A previous dimension's rows stay on screen while the next load: label them by their own dimension.
  const shownDim = b?.dimension ?? dimension;
  const rows: BreakdownLine[] = b ? [...b.rows, ...(b.other ? [{ ...b.other, isOther: true }] : [])] : [];
  const currency = b?.currency ?? '';
  const money = (v: number) => formatMoney(v, currency);
  const label = (r: BreakdownLine) => {
    const text = keyLabel(shownDim, r, r.isOther);
    return shownDim === 'failure_code' && r.key && !r.isOther ? (
      <>
        {text}
        <code className="mono small block">{r.key}</code>
      </>
    ) : (
      text
    );
  };

  return (
    <Section
      title={failures ? 'Top failure reasons' : 'Breakdown'}
      id="an-breakdown"
      actions={
        <SelectField
          label="Split payments by"
          value={dimension}
          onChange={(e) => setDimension(e.target.value as typeof dimension)}
          options={BREAKDOWN_DIMENSIONS.map(({ value, label }) => ({ value, label }))}
        />
      }
    >
      <QueryState
        query={query}
        isEmpty={rows.every((r) => r.payments === 0)}
        empty={<EmptyState title={failures ? 'No failed payments in this period' : 'No payments in this period'} />}
      >
        <Table
          caption={failures ? `Failed payments by ${dim.label.toLowerCase()} (${currency})` : `Payments by ${dim.label.toLowerCase()} (${currency})`}
          captionHidden
          rows={rows}
          rowKey={(r) => (r.isOther ? '\u0000other' : r.key)}
          columns={
            failures
              ? [
                  { header: dim.column, cell: label },
                  { header: 'Failed payments', align: 'right', cell: (r) => formatCount(r.failed) },
                  { header: 'Share of failures', align: 'right', cell: (r) => <Share value={r.payment_share} /> },
                  { header: 'Failed amount', align: 'right', cell: (r) => money(r.failed_amount) },
                ]
              : [
                  { header: dim.column, cell: label },
                  { header: 'Payments', align: 'right', cell: (r) => formatCount(r.payments) },
                  { header: 'Success rate', align: 'right', cell: (r) => formatPercent(r.success_rate) },
                  { header: 'Gross volume', align: 'right', cell: (r) => money(r.gross_volume) },
                  { header: 'Volume share', align: 'right', cell: (r) => <Share value={r.volume_share} /> },
                  { header: 'Average order', align: 'right', cell: (r) => money(r.average_order_value), priority: 'low' },
                  { header: 'Failed amount', align: 'right', cell: (r) => money(r.failed_amount), priority: 'low' },
                ]
          }
        />
      </QueryState>
    </Section>
  );
}

// ---------------------------------------------------------------------------
// Customers
// ---------------------------------------------------------------------------

function Stat({ label, value, note }: { label: string; value: ReactNode; note?: ReactNode }) {
  return (
    <div className="stat">
      <dt className="stat__label">{label}</dt>
      <dd className="stat__value">{value}</dd>
      {note && <dd className="stat__note">{note}</dd>}
    </div>
  );
}

function customerStats(c: AnalyticsCustomers) {
  const money = (v: number) => formatMoney(v, c.currency);
  const total = c.guest_volume + c.customer_volume;
  return [
    { label: 'Paying customers', value: formatCount(c.paying_customers), note: `${formatCount(c.customers_created)} customer records created` },
    { label: 'New customers', value: formatCount(c.new_customers), note: 'First payment in this period' },
    { label: 'Returning customers', value: formatCount(c.returning_customers), note: 'Had paid before' },
    { label: 'Repeat rate', value: formatPercent(c.repeat_rate), note: `${formatCount(c.repeat_customers)} paid more than once` },
    { label: 'Revenue per customer', value: money(c.revenue_per_customer), note: `${c.payments_per_customer.toFixed(1)} payments per customer` },
    { label: 'Average lifetime value', value: money(c.average_lifetime_value), note: 'All their payments to date' },
    { label: 'Guest share', value: formatPercent(total > 0 ? c.guest_volume / total : null), note: `${formatCount(c.guest_payments)} payments without a customer` },
  ];
}

export function CustomersSection({ filter }: { filter: BusinessFilter }) {
  const query = useQuery({
    queryKey: ['analytics', 'customers', q(filter)],
    queryFn: () => analytics.customers({ ...q(filter), limit: 10 }),
    enabled: filter.enabled,
    placeholderData: keepPreviousData,
  });
  const c = query.data;
  return (
    <Section title="Customers" id="an-customers">
      <QueryState
        query={query}
        isEmpty={!!c && c.paying_customers === 0 && c.guest_payments === 0}
        empty={<EmptyState title={`No paying customers in ${c?.currency ?? 'this currency'} in this period`} />}
      >
        {c && (
          <>
            <dl className="stat-grid" aria-label={`Customers in ${c.currency}`}>
              {customerStats(c).map((s) => (
                <Stat key={s.label} {...s} />
              ))}
            </dl>
            <h3 className="analytics__subhead">Top customers</h3>
            {c.top_customers.length === 0 ? (
              <p className="muted">No payments from saved customers in this period: every payment was a guest payment.</p>
            ) : (
              <Table
                caption={`Top customers by what they paid in this period (${c.currency})`}
                captionHidden
                rows={c.top_customers}
                rowKey={(t) => t.customer_id}
                columns={[
                  {
                    header: 'Customer',
                    cell: (t: AnalyticsTopCustomer) => (
                      <>
                        <Link to={`/customers/${t.customer_id}`}>{t.reference || t.customer_id}</Link>
                        {t.reference && <span className="mono small block muted">{t.customer_id}</span>}
                      </>
                    ),
                  },
                  { header: 'Payments', align: 'right', cell: (t) => formatCount(t.payments) },
                  { header: 'Paid in period', align: 'right', cell: (t) => formatMoney(t.gross_volume, c.currency) },
                  { header: 'Lifetime value', align: 'right', cell: (t) => formatMoney(t.lifetime_value, c.currency) },
                  { header: 'First paid', cell: (t) => formatDate(t.first_paid_at), priority: 'low' },
                  { header: 'Last paid', cell: (t) => formatDate(t.last_paid_at) },
                ]}
              />
            )}
          </>
        )}
      </QueryState>
    </Section>
  );
}

// ---------------------------------------------------------------------------
// Funnels
// ---------------------------------------------------------------------------

function Funnel({ title, kind, steps, noun, children }: { title: string; kind: keyof typeof FUNNEL_STEPS; steps: AnalyticsFunnelStep[]; noun: string; children?: ReactNode }) {
  const names = FUNNEL_STEPS[kind];
  const id = `an-funnel-${kind}`;
  return (
    <section className="funnel" aria-labelledby={id}>
      <h3 id={id} className="analytics__subhead">
        {title}
      </h3>
      {(steps[0]?.count ?? 0) === 0 ? (
        <p className="muted">No {noun} in this period.</p>
      ) : (
        <ol className="funnel__steps">
          {steps.map((s) => (
            <li key={s.step} className="funnel__step">
              <span className="funnel__name">{names[s.step] ?? s.step}</span>
              <span className="funnel__figures">
                <strong>{formatCount(s.count)}</strong> <span className="muted">· {formatPercent(s.rate)}</span>
              </span>
              <span className="funnel__track" aria-hidden="true">
                <span className="funnel__fill" style={{ width: `${Math.max(0, Math.min(1, s.rate)) * 100}%` }} />
              </span>
            </li>
          ))}
        </ol>
      )}
      {children}
    </section>
  );
}

function FunnelNotes({ items }: { items: [string, number, string?][] }) {
  return (
    <dl className="funnel__notes">
      {items.map(([label, n, hint]) => (
        <div key={label} className="funnel__note">
          <dt>
            {label}
            {hint && <span className="small muted block">{hint}</span>}
          </dt>
          <dd>{formatCount(n)}</dd>
        </div>
      ))}
    </dl>
  );
}

export function FunnelSection({ filter }: { filter: BusinessFilter }) {
  const query = useQuery({
    queryKey: ['analytics', 'funnel', { from: filter.from, to: filter.to }],
    queryFn: () => analytics.funnel({ from: filter.from, to: filter.to }),
    enabled: filter.enabled,
    placeholderData: keepPreviousData,
  });
  const f: AnalyticsFunnel | undefined = query.data;
  return (
    <Section title="Conversion" id="an-funnel">
      <p className="small muted">Counts of every currency. Each rate is the step over the first step.</p>
      <QueryState query={query} loadingLabel="Loading conversion…">
        {f && (
          <div className="grid-3 funnels">
            <Funnel title="Checkout" kind="checkout" steps={f.checkout} noun="checkout sessions">
              <FunnelNotes items={[['Closed without a payment', f.checkout_closed, 'Expired or cancelled']]} />
            </Funnel>
            <Funnel title="Payments" kind="payments" steps={f.payments} noun="payments">
              <FunnelNotes
                items={[
                  ['Saved by retries/failover', f.recovered_by_retry, 'Succeeded after more than one attempt'],
                  ['Failed', f.failed],
                  ['Abandoned', f.abandoned, 'Expired or cancelled'],
                  ['Still pending', f.pending],
                ]}
              />
            </Funnel>
            <Funnel title="Payment links" kind="payment_links" steps={f.payment_links} noun="payment links" />
          </div>
        )}
      </QueryState>
    </Section>
  );
}

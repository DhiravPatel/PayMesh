import { useState } from 'react';
import { keepPreviousData, useInfiniteQuery, useQuery } from '@tanstack/react-query';
import { analytics } from '../../api/endpoints';
import type { MrrMovement, MrrMovementKind, SubscriptionMetrics, SubscriptionMetricsInterval, SubscriptionMetricsPeriod } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { SelectField } from '../../components/Field';
import { LineChart } from '../../components/LineChart';
import { Metric } from '../../components/Metric';
import { Callout, IdLink, PageHeader, Section } from '../../components/Misc';
import { StackedBarChart } from '../../components/StackedBarChart';
import { EmptyState, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatDateTime, formatPercent, humanize } from '../../lib/format';
import { formatMoney, formatMoneyCompact } from '../../lib/money';
import { CURRENCIES, useTenant } from '../../lib/queries';

/** The kinds of MRR movement, gains first (the API's MrrMovementKind). */
export const MRR_KINDS: readonly MrrMovementKind[] = ['new', 'expansion', 'reactivation', 'contraction', 'churn'];
const LOSSES: readonly MrrMovementKind[] = ['contraction', 'churn'];
const SERIES = MRR_KINDS.map((k) => ({ key: k, label: humanize(k), className: `chart__seg--${k}` }));

const INTERVALS: { value: SubscriptionMetricsInterval; label: string; noun: string }[] = [
  { value: 'month', label: 'Monthly', noun: 'month' },
  { value: 'week', label: 'Weekly', noun: 'week' },
  { value: 'day', label: 'Daily', noun: 'day' },
];

const PAGE = 20;

/** Formats a date in the account's time zone (falls back to the browser's for an unknown zone). */
function inZone(t: string, tz: string, opts: Intl.DateTimeFormatOptions): string {
  try {
    return new Date(t).toLocaleDateString(undefined, { ...opts, timeZone: tz });
  } catch {
    return new Date(t).toLocaleDateString(undefined, opts);
  }
}

/** Full and short labels of a period that starts at t. */
function periodLabels(interval: SubscriptionMetricsInterval, tz: string) {
  if (interval === 'month') {
    return { full: (t: string) => inZone(t, tz, { month: 'long', year: 'numeric' }), short: (t: string) => inZone(t, tz, { month: 'short', year: '2-digit' }) };
  }
  const day = (t: string) => inZone(t, tz, { month: 'short', day: 'numeric' });
  if (interval === 'week') return { full: (t: string) => `Week of ${inZone(t, tz, { month: 'short', day: 'numeric', year: 'numeric' })}`, short: day };
  return { full: (t: string) => inZone(t, tz, { month: 'short', day: 'numeric', year: 'numeric' }), short: day };
}

/** An amount in minor units; losses in red, gains with a plus when signed. */
function Amount({ value, currency, signed = false }: { value: number; currency: string; signed?: boolean }) {
  const text = formatMoney(value, currency);
  return <span className={`money${value < 0 ? ' amount--negative' : ''}`}>{signed && value > 0 ? `+${text}` : text}</span>;
}

function hasHistory(m: SubscriptionMetrics): boolean {
  return m.current.mrr > 0 || m.periods.some((p) => p.mrr_start !== 0 || p.mrr_end !== 0 || p.net_new !== 0 || p.churn !== 0);
}

function Movements({ currency }: { currency: string }) {
  const [kind, setKind] = useState<MrrMovementKind | ''>('');
  const q = useInfiniteQuery({
    queryKey: ['analytics', 'mrr-movements', { currency, kind }],
    queryFn: ({ pageParam }) => analytics.mrrMovements({ limit: PAGE, starting_after: pageParam, currency, kind: kind || undefined }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (last) => (last.has_more ? (last.next_cursor ?? last.data[last.data.length - 1]?.id) : undefined),
  });
  const rows = q.data?.pages.flatMap((p) => p.data) ?? [];
  return (
    <Section title="Recent movements" id="rev-movements">
      <div className="filters__form filters__form--inline" role="search" aria-label="Movement filters">
        <SelectField
          label="Kind"
          value={kind}
          onChange={(e) => setKind(e.target.value as MrrMovementKind | '')}
          placeholder="All kinds"
          options={MRR_KINDS.map((k) => ({ value: k, label: humanize(k) }))}
        />
      </div>
      <QueryState
        query={q}
        isEmpty={rows.length === 0}
        empty={<EmptyState title={kind ? `No ${humanize(kind).toLowerCase()} movements in ${currency}` : `No movements in ${currency}`} />}
      >
        <Table
          caption={`MRR movements in ${currency}, newest first`}
          captionHidden
          rows={rows}
          rowKey={(m) => m.id}
          columns={[
            { header: 'Kind', cell: (m: MrrMovement) => <Badge tone={LOSSES.includes(m.kind) ? 'danger' : 'neutral'}>{humanize(m.kind)}</Badge> },
            { header: 'Change', align: 'right', cell: (m: MrrMovement) => <Amount value={m.mrr_delta} currency={m.currency} signed /> },
            { header: 'MRR after', align: 'right', cell: (m: MrrMovement) => <Amount value={m.mrr_after} currency={m.currency} />, priority: 'low' },
            { header: 'Subscription', cell: (m: MrrMovement) => <IdLink to={`/subscriptions/${m.subscription_id}`} id={m.subscription_id} /> },
            { header: 'Status after', cell: (m: MrrMovement) => <StatusBadge status={m.status} />, priority: 'low' },
            { header: 'Date', cell: (m: MrrMovement) => formatDateTime(m.occurred_at) },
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

function PeriodTable({ m, label }: { m: SubscriptionMetrics; label: (t: string) => string }) {
  const c = m.currency;
  const money = (pick: (p: SubscriptionMetricsPeriod) => number, signed = false) => (p: SubscriptionMetricsPeriod) => <Amount value={pick(p)} currency={c} signed={signed} />;
  return (
    <Table
      caption={`MRR by ${INTERVALS.find((i) => i.value === m.interval)?.noun ?? 'period'} in ${c}, newest first`}
      captionHidden
      rows={[...m.periods].reverse()}
      rowKey={(p) => p.start}
      columns={[
        { header: 'Period', cell: (p) => label(p.start) },
        { header: 'MRR start', align: 'right', cell: money((p) => p.mrr_start), priority: 'low' },
        { header: 'New', align: 'right', cell: money((p) => p.new, true) },
        { header: 'Expansion', align: 'right', cell: money((p) => p.expansion, true) },
        { header: 'Reactivation', align: 'right', cell: money((p) => p.reactivation, true) },
        { header: 'Contraction', align: 'right', cell: money((p) => p.contraction, true) },
        { header: 'Churn', align: 'right', cell: money((p) => p.churn, true) },
        { header: 'Net new', align: 'right', cell: money((p) => p.net_new, true) },
        { header: 'MRR end', align: 'right', cell: money((p) => p.mrr_end) },
        {
          header: 'Subscriptions',
          align: 'right',
          cell: (p) => (
            <>
              {formatCount(p.subscriptions_end)}
              <div className="muted small">
                +{formatCount(p.new_subscriptions)} / −{formatCount(p.churned_subscriptions)}
              </div>
            </>
          ),
        },
        { header: 'Subscription churn', align: 'right', cell: (p) => formatPercent(p.subscription_churn_rate, 1) },
        { header: 'Revenue churn', align: 'right', cell: (p) => formatPercent(p.revenue_churn_rate, 1) },
      ]}
    />
  );
}

export default function Revenue() {
  const tenant = useTenant();
  const [interval, setBucket] = useState<SubscriptionMetricsInterval>('month');
  const [currency, setCurrency] = useState('');
  const q = useQuery({
    queryKey: ['analytics', 'subscriptions', { interval, currency }],
    queryFn: () => analytics.subscriptions({ interval, currency: currency || undefined }),
    placeholderData: keepPreviousData,
  });
  const m = q.data;
  const def = tenant.data?.default_currency;
  const noun = INTERVALS.find((i) => i.value === interval)!.noun;
  const labels = periodLabels(m?.interval ?? interval, m?.timezone ?? 'UTC');

  return (
    <>
      <PageHeader
        title="Revenue"
        subtitle="Monthly recurring revenue from subscriptions and how it moves: new, expansion, reactivation, contraction and churn."
        breadcrumb={{ to: '/subscriptions', label: 'Subscriptions' }}
      />
      <div className="filters__form filters__form--inline" aria-label="Revenue view">
        <div className="field">
          <span className="field__label" id="rev-interval">
            Interval
          </span>
          <div className="btn-group" role="group" aria-labelledby="rev-interval">
            {INTERVALS.map((i) => (
              <Button key={i.value} size="sm" variant={interval === i.value ? 'primary' : 'secondary'} aria-pressed={interval === i.value} onClick={() => setBucket(i.value)}>
                {i.label}
              </Button>
            ))}
          </div>
        </div>
        <SelectField
          label="Currency"
          value={currency}
          onChange={(e) => setCurrency(e.target.value)}
          placeholder={def ? `Account default (${def})` : 'Account default'}
          options={Array.from(new Set([...CURRENCIES, ...(def ? [def] : []), ...(m ? [m.currency] : [])]))}
        />
      </div>

      <QueryState query={q} loadingLabel="Loading revenue…">
        {m && (
          <>
            <div className="metrics metrics--4" role="list" aria-label="Subscription revenue now">
              <div role="listitem">
                <Metric label="MRR" icon="volume" note="Monthly recurring revenue, now" value={formatMoney(m.current.mrr, m.currency)} />
              </div>
              <div role="listitem">
                <Metric label="ARR" icon="analytics" note="MRR × 12" value={formatMoney(m.current.arr, m.currency)} />
              </div>
              <div role="listitem">
                <Metric
                  label="Active subscriptions"
                  icon="subscriptions"
                  note={`${formatCount(m.current.customers)} customer${m.current.customers === 1 ? '' : 's'} · counted in MRR`}
                  value={formatCount(m.current.subscriptions)}
                />
              </div>
              <div role="listitem">
                <Metric label="ARPU" icon="customers" note="MRR per customer" value={formatMoney(m.current.arpu, m.currency)} />
              </div>
            </div>

            <Callout tone="info">
              <p>
                <strong>What counts in MRR.</strong> A subscription counts from its first billed period (not during a trial or while it waits for
                approval) while it is active or past due, at the price of its next payment after any coupon discount, normalised to a month (weekly ×
                52/12, quarterly ÷ 3, half-yearly ÷ 6, yearly ÷ 12). One-off prorated differences do not count. Figures are in {m.currency} only:
                amounts in different currencies are never added together. Periods follow the account&apos;s time zone ({m.timezone}).
              </p>
              <p>
                History starts when this server was upgraded to the PayMesh version that tracks MRR: subscriptions that counted then start with one
                “new” movement at their first charge, and earlier changes are not shown.
              </p>
            </Callout>

            {!hasHistory(m) ? (
              <Section title="MRR over time" id="rev-trend">
                <EmptyState title={`No subscription revenue in ${m.currency} yet`}>
                  A subscription starts counting at its first billed period. Choose another currency if you bill subscriptions in more than one.
                </EmptyState>
              </Section>
            ) : (
              <>
                <div className="grid-2">
                  <Section title="MRR over time" id="rev-trend">
                    <LineChart
                      title={`MRR at the end of each ${noun} (${m.currency})`}
                      points={m.periods.map((p) => ({ t: p.start, value: p.mrr_end }))}
                      formatValue={(v) => formatMoney(Math.round(v), m.currency)}
                      formatTick={(v) => formatMoneyCompact(Math.round(v), m.currency)}
                      formatTime={labels.short}
                      yMin={0}
                    />
                  </Section>
                  <Section title="MRR movements" id="rev-movements-chart">
                    <StackedBarChart
                      title={`Movements per ${noun} (${m.currency}): gains above zero, losses below`}
                      points={m.periods.map((p) => ({ t: p.start, values: { new: p.new, expansion: p.expansion, reactivation: p.reactivation, contraction: p.contraction, churn: p.churn } }))}
                      series={SERIES}
                      formatValue={(v) => formatMoney(Math.round(v), m.currency)}
                      formatTick={(v) => formatMoneyCompact(Math.round(v), m.currency)}
                      formatTime={labels.full}
                      formatLabel={labels.short}
                    />
                  </Section>
                </div>
                <Section title={`By ${noun}`} id="rev-periods">
                  <PeriodTable m={m} label={labels.full} />
                </Section>
              </>
            )}

            <Movements currency={m.currency} />
          </>
        )}
      </QueryState>
    </>
  );
}

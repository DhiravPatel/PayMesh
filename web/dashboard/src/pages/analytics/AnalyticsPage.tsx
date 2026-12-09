import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { analytics } from '../../api/endpoints';
import type { AnalyticsSummaryRow } from '../../api/types';
import { Badge } from '../../components/Badge';
import { SelectField, TextField } from '../../components/Field';
import { LineChart } from '../../components/LineChart';
import { Callout, Money, PageHeader, Section } from '../../components/Misc';
import { EmptyState, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatMs, formatPercent, formatRateWithCi, humanize, formatDateTime } from '../../lib/format';
import { useConnections, useDays, useTenant } from '../../lib/queries';

const METRICS = [
  { value: 'success_rate', label: 'Attempt success rate', format: (v: number) => formatPercent(v), yMin: 0, yMax: 1 },
  { value: 'volume', label: 'Payments (count)', format: (v: number) => formatCount(v) },
  { value: 'latency_p95', label: 'Provider latency p95', format: (v: number) => formatMs(v) },
  { value: 'unknown_rate', label: 'Unknown outcome rate', format: (v: number) => formatPercent(v, 2), yMin: 0 },
];

/** The date in a time zone, as YYYY-MM-DD. */
function isoDate(d: Date, tz: string): string {
  return new Intl.DateTimeFormat('en-CA', { timeZone: tz, year: 'numeric', month: '2-digit', day: '2-digit' }).format(d);
}

/** "x% (lo–hi)" with the 95% Wilson interval, or "Not enough data" (spec 14.3.2). */
export function SuccessRateCell({ row }: { row: AnalyticsSummaryRow }) {
  if (!row.enough_data) {
    return (
      <span>
        <Badge tone="neutral">Not enough data</Badge> <span className="small muted">(n={formatCount(row.attempts)})</span>
      </span>
    );
  }
  return <span>{formatRateWithCi(row.success_rate, row.success_rate_ci)}</span>;
}

export default function AnalyticsPage() {
  const conns = useConnections();
  const tenant = useTenant();
  const days = useDays();
  const today = new Date();
  const [picked, setPicked] = useState<{ from?: string; to?: string }>({});
  const from = picked.from ?? isoDate(new Date(today.getTime() - 7 * 86_400_000), days.tz);
  const to = picked.to ?? isoDate(today, days.tz);
  const setFrom = (v: string) => setPicked({ ...picked, from: v });
  const setTo = (v: string) => setPicked({ ...picked, to: v });
  const [groupBy, setGroupBy] = useState('connection,method');
  const [metric, setMetric] = useState('success_rate');
  const [interval, setBucket] = useState('day');
  const [seriesConn, setSeriesConn] = useState('');
  // The account's days, as the API counts them.
  const range = { from: days.start(from), to: days.end(to) };

  const summary = useQuery({
    queryKey: ['analytics', 'summary', range, groupBy],
    queryFn: () => analytics.summary({ ...range, group_by: groupBy }),
    enabled: days.ready,
  });
  const series = useQuery({
    queryKey: ['analytics', 'timeseries', range, metric, interval, seriesConn],
    queryFn: () => analytics.timeseries({ metric, interval, ...range, connection_id: seriesConn || undefined }),
    enabled: days.ready,
  });
  const m = METRICS.find((x) => x.value === metric)!;
  const fallbackCurrency = tenant.data?.default_currency;
  const rows = summary.data?.rows ?? [];

  return (
    <>
      <PageHeader title="Analytics" subtitle="Provider comparison, success rates, latency and estimated cost — PayMesh records, not bank settlement." />
      <div className="filters__form filters__form--inline" aria-label="Analytics period">
        <TextField label="From" hint={days.hint} type="date" value={from} max={to} onChange={(e) => setFrom(e.target.value)} />
        <TextField label="To" hint={days.hint} type="date" value={to} min={from} onChange={(e) => setTo(e.target.value)} />
        <SelectField
          label="Group by"
          value={groupBy}
          onChange={(e) => setGroupBy(e.target.value)}
          options={[
            { value: 'connection,method', label: 'Connection and method' },
            { value: 'connection', label: 'Connection' },
            { value: 'method', label: 'Method' },
          ]}
        />
      </div>
      {(summary.data?.counted_until ?? series.data?.counted_until) && (
        <Callout tone="warning">
          PayMesh is still counting earlier payments into days in your time zone, after an update. Figures after{' '}
          {formatDateTime(summary.data?.counted_until ?? series.data?.counted_until)} are not complete yet.
        </Callout>
      )}

      <Section title="Provider comparison" id="an-compare">
        <Callout tone="info">
          Success rates show the 95% Wilson interval. Rows with fewer than 100 attempts or heavily overlapping intervals show “Not enough data”.
          Compare providers within the same method: routing sends different traffic to different providers. All figures are PayMesh records, not
          bank settlement.
        </Callout>
        <QueryState query={summary} isEmpty={rows.length === 0} empty={<EmptyState title="No attempts in this period" />}>
          <Table
            caption="Provider comparison (PayMesh records)"
            rows={rows}
            rowKey={(r, i) => `${r.connection_id ?? ''}-${r.method ?? ''}-${i}`}
            columns={[
              ...(groupBy.includes('connection')
                ? [{ header: 'Connection', cell: (r: AnalyticsSummaryRow) => (r.connection_id ? `${conns.name(r.connection_id)}${r.provider ? ` (${r.provider})` : ''}` : (r.provider ?? '—')) }]
                : []),
              ...(groupBy.includes('method') ? [{ header: 'Method', cell: (r: AnalyticsSummaryRow) => humanize(r.method) }] : []),
              { header: 'Attempts', align: 'right' as const, cell: (r: AnalyticsSummaryRow) => formatCount(r.attempts) },
              { header: 'Succeeded / failed / abandoned', align: 'right' as const, cell: (r: AnalyticsSummaryRow) => `${formatCount(r.succeeded)} / ${formatCount(r.failed)} / ${formatCount(r.abandoned)}` },
              { header: 'Success rate (95% CI)', cell: (r: AnalyticsSummaryRow) => <SuccessRateCell row={r} /> },
              { header: 'Latency p50 / p95', align: 'right' as const, cell: (r: AnalyticsSummaryRow) => `${formatMs(r.latency_p50_ms)} / ${formatMs(r.latency_p95_ms)}` },
              {
                header: 'Amount succeeded',
                align: 'right' as const,
                cell: (r: AnalyticsSummaryRow) => (r.currency ?? fallbackCurrency ? <Money amount={r.amount_succeeded} currency={r.currency ?? fallbackCurrency} /> : formatCount(r.amount_succeeded)),
              },
              {
                header: (
                  <>
                    Estimated fees<span className="small block">estimated from your configured fee schedules</span>
                  </>
                ),
                align: 'right' as const,
                cell: (r: AnalyticsSummaryRow) => (r.currency ?? fallbackCurrency ? <Money amount={r.estimated_fees} currency={r.currency ?? fallbackCurrency} /> : formatCount(r.estimated_fees)),
              },
            ]}
          />
        </QueryState>
      </Section>

      <Section title="Trend" id="an-trend">
        <div className="filters__form filters__form--inline">
          <SelectField label="Metric" value={metric} onChange={(e) => setMetric(e.target.value)} options={METRICS.map(({ value, label }) => ({ value, label }))} />
          <SelectField label="Interval" value={interval} onChange={(e) => setBucket(e.target.value)} options={[{ value: 'hour', label: 'Hourly' }, { value: 'day', label: 'Daily' }]} />
          <SelectField label="Connection" value={seriesConn} onChange={(e) => setSeriesConn(e.target.value)} placeholder="All connections" options={conns.options} />
        </div>
        <QueryState query={series} isEmpty={(series.data?.points.length ?? 0) === 0} empty={<EmptyState title="No data points in this period" />}>
          <LineChart
            title={`${m.label} (${interval === 'hour' ? 'hourly' : 'daily'}) — PayMesh records`}
            points={series.data?.points ?? []}
            formatValue={m.format}
            formatTime={(t) =>
              new Date(t).toLocaleString(undefined, interval === 'hour' ? { month: 'short', day: '2-digit', hour: '2-digit' } : { month: 'short', day: '2-digit', timeZone: days.tz })
            }
            yMin={m.yMin}
            yMax={m.yMax}
          />
        </QueryState>
      </Section>
    </>
  );
}

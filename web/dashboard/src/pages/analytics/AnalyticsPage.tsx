import { useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { analytics } from '../../api/endpoints';
import type { AnalyticsSummaryRow } from '../../api/types';
import { Badge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { SelectField, TextField } from '../../components/Field';
import { LineChart } from '../../components/LineChart';
import { Callout, Money, PageHeader, Section } from '../../components/Misc';
import { EmptyState, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatMs, formatPercent, formatRateWithCi, humanize, formatDateTime } from '../../lib/format';
import { CURRENCIES, useConnections, useDays, useTenant } from '../../lib/queries';
import { BreakdownSection, CustomersSection, FunnelSection, RevenueSections } from './Business';
import type { BusinessFilter } from './Business';
import { HeatmapSection } from './Heatmap';
import { RANGES, presetDays, rangeError, spanDays } from './range';
import type { RangeKey } from './range';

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
  const today = isoDate(new Date(), days.tz);
  const [rangeKey, setRangeKey] = useState<RangeKey>('30d');
  const [custom, setCustom] = useState<{ from: string; to: string }>({ from: '', to: '' });
  const { from, to } = rangeKey === 'custom' ? custom : presetDays(rangeKey, today);
  const chooseRange = (key: RangeKey) => {
    // Custom starts from the range on screen.
    if (key === 'custom' && rangeKey !== 'custom') setCustom({ from, to });
    setRangeKey(key);
  };
  const invalid = rangeKey === 'custom' ? rangeError(from, to) : null;
  const [currency, setCurrency] = useState('');
  const [groupBy, setGroupBy] = useState('connection,method');
  const [metric, setMetric] = useState('success_rate');
  const [interval, setBucket] = useState('day');
  const [seriesConn, setSeriesConn] = useState('');
  // The account's days, as the API counts them.
  const range = { from: days.start(from), to: days.end(to) };
  const enabled = days.ready && !invalid;
  const filter: BusinessFilter = { ...range, currency, days: spanDays(from, to), enabled };
  const def = tenant.data?.default_currency;

  const summary = useQuery({
    queryKey: ['analytics', 'summary', range, groupBy],
    queryFn: () => analytics.summary({ ...range, group_by: groupBy }),
    enabled,
  });
  const series = useQuery({
    queryKey: ['analytics', 'timeseries', range, metric, interval, seriesConn],
    queryFn: () => analytics.timeseries({ metric, interval, ...range, connection_id: seriesConn || undefined }),
    enabled,
  });
  const m = METRICS.find((x) => x.value === metric)!;
  const fallbackCurrency = tenant.data?.default_currency;
  const rows = summary.data?.rows ?? [];

  return (
    <>
      <PageHeader
        title="Analytics"
        subtitle="Revenue, customers, conversion and provider comparison — PayMesh records, not bank settlement."
      />
      <div className="filters__form filters__form--inline analytics__filters" role="group" aria-label="Analytics period and currency">
        <div className="field">
          <span className="field__label" id="an-range">
            Period
          </span>
          <div className="btn-group" role="group" aria-labelledby="an-range">
            {RANGES.map((r) => (
              <Button key={r.value} size="sm" variant={rangeKey === r.value ? 'primary' : 'secondary'} aria-pressed={rangeKey === r.value} onClick={() => chooseRange(r.value)}>
                {r.label}
              </Button>
            ))}
          </div>
        </div>
        {rangeKey === 'custom' && (
          <>
            <TextField
              label="From"
              hint={days.hint}
              type="date"
              value={from}
              max={to || undefined}
              onChange={(e) => setCustom({ ...custom, from: e.target.value })}
              error={invalid ?? undefined}
            />
            <TextField label="To" hint={days.hint} type="date" value={to} min={from || undefined} onChange={(e) => setCustom({ ...custom, to: e.target.value })} />
          </>
        )}
        <SelectField
          label="Currency"
          value={currency}
          onChange={(e) => setCurrency(e.target.value)}
          placeholder={def ? `Account default (${def})` : 'Account default'}
          options={Array.from(new Set([...CURRENCIES, ...(def ? [def] : [])]))}
        />
      </div>
      {(summary.data?.counted_until ?? series.data?.counted_until) && (
        <Callout tone="warning">
          PayMesh is still counting earlier payments into days in your time zone, after an update. Figures after{' '}
          {formatDateTime(summary.data?.counted_until ?? series.data?.counted_until)} are not complete yet.
        </Callout>
      )}

      {invalid ? (
        <EmptyState title="Choose a range to see analytics">{invalid}</EmptyState>
      ) : (
        <>
          <RevenueSections filter={filter} />
          <BreakdownSection filter={filter} />
          <HeatmapSection filter={filter} />
          <CustomersSection filter={filter} />
          <FunnelSection filter={filter} />

          <Section
            title="Provider comparison"
            id="an-compare"
            actions={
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
            }
          >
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
      )}
    </>
  );
}

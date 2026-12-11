import { useId, useState } from 'react';
import { Button } from './Button';

export interface GroupedSeries {
  key: string;
  label: string;
  /** Fill class (chart__seg--ink, --mid, --light): black and greys only. */
  className: string;
}

export interface GroupedPoint {
  t: string;
  values: Record<string, number>;
}

/** The next round number at or above n (1, 2, 2.5, 5 × a power of ten); 0 stays 0. */
function niceCeil(n: number): number {
  if (n <= 0) return 0;
  const pow = 10 ** Math.floor(Math.log10(n));
  const f = n / pow;
  const m = f <= 1 ? 1 : f <= 2 ? 2 : f <= 2.5 ? 2.5 : f <= 5 ? 5 : 10;
  return m * pow;
}

/**
 * Accessible SVG bar chart of equal time buckets with the series side by side in each bucket
 * (negative values below the zero line). role="img" with a text summary, a legend, a title on
 * every bar and bucket, and a data table to show instead (WCAG 1.1.1 / 1.4.1).
 */
export function GroupedBarChart({
  title,
  points,
  series,
  formatValue,
  formatTick = formatValue,
  formatTime,
  formatLabel = formatTime,
  tableLabel = 'data table',
  height = 240,
}: {
  title: string;
  points: GroupedPoint[];
  series: GroupedSeries[];
  formatValue: (v: number) => string;
  /** Short value label on the y axis. */
  formatTick?: (v: number) => string;
  /** Full bucket label, used in the summary, the titles and the table. */
  formatTime: (t: string) => string;
  /** Short bucket label under the axis. */
  formatLabel?: (t: string) => string;
  /** What the table toggle shows ("Show <tableLabel>"). */
  tableLabel?: string;
  height?: number;
}) {
  const id = useId();
  const [showTable, setShowTable] = useState(false);
  const width = 640;
  const all = points.flatMap((p) => series.map((s) => p.values[s.key] ?? 0));
  let top = niceCeil(Math.max(0, ...all));
  const bottom = niceCeil(Math.max(0, ...all.map((v) => -v)));
  if (top === 0 && bottom === 0) top = 1;
  const ticks = [top, top / 2, 0, -bottom / 2, -bottom].filter((t, i, list) => list.indexOf(t) === i && (t !== 0 || i === 2));
  const labelWidth = Math.max(...ticks.map((t) => formatTick(t).length));
  const pad = { top: 12, right: 6, bottom: 28, left: Math.max(40, 14 + labelWidth * 8) };
  const innerW = width - pad.left - pad.right;
  const innerH = height - pad.top - pad.bottom;
  const y = (v: number) => pad.top + ((top - v) / (top + bottom)) * innerH;
  const band = innerW / Math.max(1, points.length);
  const group = Math.min(series.length * 14, band * 0.78);
  const barW = group / Math.max(1, series.length);
  const labelEvery = Math.max(1, Math.ceil(points.length / 6));

  const bucketTitle = (p: GroupedPoint) => `${formatTime(p.t)}: ` + series.map((s) => `${s.label} ${formatValue(p.values[s.key] ?? 0)}`).join(', ');
  const totals = series.map((s) => `${s.label} ${formatValue(points.reduce((sum, p) => sum + (p.values[s.key] ?? 0), 0))}`).join(', ');
  const summary =
    points.length === 0
      ? 'No data points in this period.'
      : `${points.length} periods from ${formatTime(points[0]!.t)} to ${formatTime(points[points.length - 1]!.t)}. Totals: ${totals}.`;

  return (
    <figure className="chart">
      <figcaption id={`${id}-title`} className="chart__title">
        {title}
      </figcaption>
      <ul className="chart__legend" aria-label="Legend">
        {series.map((s) => (
          <li key={s.key}>
            <svg width="10" height="10" aria-hidden="true" className="chart__swatch">
              <rect width="10" height="10" rx="2" className={s.className} />
            </svg>
            {s.label}
          </li>
        ))}
      </ul>
      <svg viewBox={`0 0 ${width} ${height}`} role="img" aria-labelledby={`${id}-title ${id}-desc`} className="chart__svg" preserveAspectRatio="xMidYMid meet">
        <desc id={`${id}-desc`}>{summary}</desc>
        {ticks.map((t) => (
          <g key={t}>
            <line x1={pad.left} x2={width - pad.right} y1={y(t)} y2={y(t)} className={t === 0 ? 'chart__zero' : 'chart__grid'} />
            <text x={pad.left - 8} y={y(t)} className="chart__tick" textAnchor="end" dominantBaseline="middle">
              {formatTick(t)}
            </text>
          </g>
        ))}
        {points.map((p, i) => {
          const cx = pad.left + band * (i + 0.5);
          return (
            <g key={p.t}>
              <rect x={cx - band / 2} y={pad.top} width={band} height={innerH} className="chart__hit">
                <title>{bucketTitle(p)}</title>
              </rect>
              {series.map((s, si) => {
                const v = p.values[s.key] ?? 0;
                if (v === 0) return null;
                const y0 = y(Math.max(0, v));
                const h = Math.max(1.5, Math.abs(y(v) - y(0)));
                return (
                  <rect key={s.key} x={cx - group / 2 + si * barW + 0.5} y={y0} width={Math.max(1, barW - 1)} height={h} rx={1.5} className={`chart__seg ${s.className}`}>
                    <title>
                      {formatTime(p.t)} · {s.label}: {formatValue(v)}
                    </title>
                  </rect>
                );
              })}
              {i % labelEvery === 0 && (
                <text x={cx} y={height - 8} className="chart__tick" textAnchor="middle">
                  {formatLabel(p.t)}
                </text>
              )}
            </g>
          );
        })}
      </svg>
      <p className="sr-only">{summary}</p>
      <Button size="sm" variant="ghost" onClick={() => setShowTable((v) => !v)} aria-expanded={showTable}>
        {showTable ? `Hide ${tableLabel}` : `Show ${tableLabel}`}
      </Button>
      {showTable && (
        // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- scrollable region must be focusable
        <div className="table-wrap" role="region" aria-label={`${title} — data`} tabIndex={0}>
          <table className="table table--compact">
            <caption className="sr-only">{title} — data</caption>
            <thead>
              <tr>
                <th scope="col">Period</th>
                {series.map((s) => (
                  <th key={s.key} scope="col" className="align-right">
                    {s.label}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {points.map((p) => (
                <tr key={p.t}>
                  <th scope="row">{formatTime(p.t)}</th>
                  {series.map((s) => (
                    <td key={s.key} className="align-right">
                      {formatValue(p.values[s.key] ?? 0)}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </figure>
  );
}

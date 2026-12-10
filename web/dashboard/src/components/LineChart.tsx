import { useId, useState } from 'react';
import { Button } from './Button';

export interface ChartPoint {
  t: string;
  value: number;
  n?: number;
}

/**
 * Minimal accessible SVG line chart: role="img" with a text summary, visible axes, and a
 * toggleable data table alternative (WCAG 1.1.1 / 1.4.1).
 */
export function LineChart({
  title,
  points,
  formatValue,
  formatTick = formatValue,
  formatTime = (t) => new Date(t).toLocaleString(undefined, { month: 'short', day: '2-digit', hour: '2-digit' }),
  yMin,
  yMax,
  height = 220,
}: {
  title: string;
  points: ChartPoint[];
  formatValue: (v: number) => string;
  /** Short value label on the y axis (default: formatValue). */
  formatTick?: (v: number) => string;
  formatTime?: (t: string) => string;
  yMin?: number;
  yMax?: number;
  height?: number;
}) {
  const id = useId();
  const [showTable, setShowTable] = useState(false);
  const width = 640;
  const pad = { top: 12, right: 16, bottom: 28, left: 56 };
  const innerW = width - pad.left - pad.right;
  const innerH = height - pad.top - pad.bottom;

  const values = points.map((p) => p.value);
  const lo = yMin ?? (values.length ? Math.min(...values) : 0);
  const hiRaw = yMax ?? (values.length ? Math.max(...values) : 1);
  const hi = hiRaw === lo ? lo + 1 : hiRaw;
  const x = (i: number) => pad.left + (points.length <= 1 ? innerW / 2 : (i / (points.length - 1)) * innerW);
  const y = (v: number) => pad.top + innerH - ((v - lo) / (hi - lo)) * innerH;
  const ticks = [0, 0.25, 0.5, 0.75, 1].map((f) => lo + f * (hi - lo));
  const path = points.map((p, i) => `${i === 0 ? 'M' : 'L'}${x(i).toFixed(1)},${y(p.value).toFixed(1)}`).join(' ');
  // The same line closed down to the axis: a light fill under the curve.
  const base = (pad.top + innerH).toFixed(1);
  const area = points.length > 1 ? `${path} L${x(points.length - 1).toFixed(1)},${base} L${x(0).toFixed(1)},${base} Z` : '';

  const first = points[0];
  const last = points[points.length - 1];
  const summary =
    points.length === 0
      ? 'No data points in this period.'
      : `${points.length} points from ${formatTime(first!.t)} to ${formatTime(last!.t)}. ` +
        `Minimum ${formatValue(Math.min(...values))}, maximum ${formatValue(Math.max(...values))}, latest ${formatValue(last!.value)}.`;

  const labelEvery = Math.max(1, Math.ceil(points.length / 6));

  return (
    <figure className="chart">
      <figcaption id={`${id}-title`} className="chart__title">
        {title}
      </figcaption>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        role="img"
        aria-labelledby={`${id}-title ${id}-desc`}
        className="chart__svg"
        preserveAspectRatio="xMidYMid meet"
      >
        <desc id={`${id}-desc`}>{summary}</desc>
        {ticks.map((t, i) => (
          <g key={i}>
            <line x1={pad.left} x2={width - pad.right} y1={y(t)} y2={y(t)} className="chart__grid" />
            <text x={pad.left - 6} y={y(t)} className="chart__tick" textAnchor="end" dominantBaseline="middle">
              {formatTick(t)}
            </text>
          </g>
        ))}
        {points.map((p, i) =>
          i % labelEvery === 0 ? (
            <text key={p.t} x={x(i)} y={height - 8} className="chart__tick" textAnchor="middle">
              {formatTime(p.t)}
            </text>
          ) : null,
        )}
        {area && <path d={area} className="chart__area" />}
        {points.length > 0 && <path d={path} className="chart__line" fill="none" />}
        {points.map((p, i) => (
          <circle key={p.t} cx={x(i)} cy={y(p.value)} r={3} className="chart__point">
            <title>
              {formatTime(p.t)}: {formatValue(p.value)}
              {p.n !== undefined ? ` (n=${p.n})` : ''}
            </title>
          </circle>
        ))}
      </svg>
      <p className="sr-only">{summary}</p>
      <Button size="sm" variant="ghost" onClick={() => setShowTable((s) => !s)} aria-expanded={showTable}>
        {showTable ? 'Hide data table' : 'Show data table'}
      </Button>
      {showTable && (
        <table className="table table--compact">
          <caption className="sr-only">{title} — data</caption>
          <thead>
            <tr>
              <th scope="col">Time</th>
              <th scope="col" className="align-right">
                Value
              </th>
              <th scope="col" className="align-right">
                Sample size
              </th>
            </tr>
          </thead>
          <tbody>
            {points.map((p) => (
              <tr key={p.t}>
                <td>{formatTime(p.t)}</td>
                <td className="align-right">{formatValue(p.value)}</td>
                <td className="align-right">{p.n ?? '—'}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </figure>
  );
}

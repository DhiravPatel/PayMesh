import { useId } from 'react';

export interface StackedSeries {
  key: string;
  label: string;
  /** Fill class (chart__seg--…): black and greys above zero, red below. */
  className: string;
}

export interface StackedPoint {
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
 * Accessible SVG bar chart of equal time buckets whose series stack up from zero when positive
 * and down from zero when negative (gains above the line, losses below). role="img" with a text
 * summary, a legend, and a title on every segment and bucket (WCAG 1.1.1 / 1.4.1).
 */
export function StackedBarChart({
  title,
  points,
  series,
  formatValue,
  formatTick = formatValue,
  formatTime,
  formatLabel = formatTime,
  height = 240,
}: {
  title: string;
  points: StackedPoint[];
  series: StackedSeries[];
  formatValue: (v: number) => string;
  /** Short value label on the y axis. */
  formatTick?: (v: number) => string;
  /** Full bucket label, used in the summary and the titles. */
  formatTime: (t: string) => string;
  /** Short bucket label under the axis. */
  formatLabel?: (t: string) => string;
  height?: number;
}) {
  const id = useId();
  const width = 640;
  const sums = points.map((p) => {
    let up = 0;
    let down = 0;
    for (const s of series) {
      const v = p.values[s.key] ?? 0;
      if (v > 0) up += v;
      else down += v;
    }
    return { up, down };
  });
  let top = niceCeil(Math.max(0, ...sums.map((s) => s.up)));
  const bottom = niceCeil(Math.max(0, ...sums.map((s) => -s.down)));
  if (top === 0 && bottom === 0) top = 1;
  const ticks = [top, top / 2, 0, -bottom / 2, -bottom].filter((t, i, all) => all.indexOf(t) === i && (t !== 0 || i === 2));
  const labelWidth = Math.max(...ticks.map((t) => formatTick(t).length));
  const pad = { top: 12, right: 6, bottom: 28, left: Math.max(40, 14 + labelWidth * 8) };
  const innerW = width - pad.left - pad.right;
  const innerH = height - pad.top - pad.bottom;
  const y = (v: number) => pad.top + ((top - v) / (top + bottom)) * innerH;
  const band = innerW / Math.max(1, points.length);
  const barW = Math.min(26, band * 0.64);
  const labelEvery = Math.max(1, Math.ceil(points.length / 6));

  const bucketTitle = (p: StackedPoint) =>
    `${formatTime(p.t)}: ` + series.map((s) => `${s.label} ${formatValue(p.values[s.key] ?? 0)}`).join(', ');
  const net = (i: number) => sums[i]!.up + sums[i]!.down;
  const summary =
    points.length === 0
      ? 'No data points in this period.'
      : `${points.length} periods from ${formatTime(points[0]!.t)} to ${formatTime(points[points.length - 1]!.t)}. ` +
        `Gains above zero: ${series.filter((s) => points.some((p) => (p.values[s.key] ?? 0) > 0)).map((s) => s.label).join(', ') || 'none'}; ` +
        `losses below zero: ${series.filter((s) => points.some((p) => (p.values[s.key] ?? 0) < 0)).map((s) => s.label).join(', ') || 'none'}. ` +
        `Latest period net ${formatValue(net(points.length - 1))}.`;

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
      <svg
        viewBox={`0 0 ${width} ${height}`}
        role="img"
        aria-labelledby={`${id}-title ${id}-desc`}
        className="chart__svg"
        preserveAspectRatio="xMidYMid meet"
      >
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
          let up = 0;
          let down = 0;
          return (
            <g key={p.t}>
              <rect x={cx - band / 2} y={pad.top} width={band} height={innerH} className="chart__hit">
                <title>{bucketTitle(p)}</title>
              </rect>
              {series.map((s) => {
                const v = p.values[s.key] ?? 0;
                if (v === 0) return null;
                const from = v > 0 ? up : down;
                const to = from + v;
                if (v > 0) up = to;
                else down = to;
                const y0 = y(Math.max(from, to));
                const h = Math.max(1.5, Math.abs(y(from) - y(to)));
                return (
                  <rect key={s.key} x={cx - barW / 2} y={y0} width={barW} height={h} rx={1.5} className={`chart__seg ${s.className}`}>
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
    </figure>
  );
}

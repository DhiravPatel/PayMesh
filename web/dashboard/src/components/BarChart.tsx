import { useId } from 'react';

export interface BarPoint {
  t: string;
  value: number;
}

/** The next "round" axis maximum at or above n, chosen so that half of it is a whole number. */
function niceCeil(n: number): number {
  if (n <= 2) return 2;
  if (n <= 4) return 4;
  const pow = 10 ** Math.floor(Math.log10(n));
  const f = n / pow;
  const m = f <= 1 ? 1 : f <= 2 ? 2 : f <= 4 ? 4 : f <= 5 ? 5 : 10;
  return m * pow;
}

/**
 * Accessible SVG bar chart for a short series of equal time buckets: role="img" with a text
 * summary, and every bar carries its own title (WCAG 1.1.1 / 1.4.1). Empty buckets are drawn as
 * short grey stubs so the axis reads as one continuous period.
 */
export function BarChart({
  title,
  points,
  formatValue,
  formatTime,
  formatTick = formatTime,
  height = 190,
}: {
  title: string;
  points: BarPoint[];
  formatValue: (v: number) => string;
  /** Full bucket label, used in the summary and the bar titles. */
  formatTime: (t: string) => string;
  /** Short bucket label under the axis. */
  formatTick?: (t: string) => string;
  height?: number;
}) {
  const id = useId();
  const width = 640;
  const values = points.map((p) => p.value);
  const top = niceCeil(Math.max(1, ...values));
  // Room for the widest axis label, including the larger label size used on narrow screens.
  const pad = { top: 12, right: 6, bottom: 28, left: Math.max(40, 14 + formatValue(top).length * 10) };
  const innerW = width - pad.left - pad.right;
  const innerH = height - pad.top - pad.bottom;
  const band = innerW / Math.max(1, points.length);
  const barW = Math.min(22, band * 0.64);
  const y = (v: number) => pad.top + innerH - (v / top) * innerH;
  const ticks = [0, top / 2, top];
  const labelEvery = Math.max(1, Math.ceil(points.length / 5));

  const total = values.reduce((s, v) => s + v, 0);
  const peak = points.reduce<BarPoint | null>((best, p) => (best === null || p.value > best.value ? p : best), null);
  const summary =
    points.length === 0
      ? 'No data points in this period.'
      : `${points.length} points from ${formatTime(points[0]!.t)} to ${formatTime(points[points.length - 1]!.t)}. ` +
        `Total ${formatValue(total)}` +
        (peak && peak.value > 0 ? `, highest ${formatValue(peak.value)} at ${formatTime(peak.t)}.` : '.');

  return (
    <figure className="chart">
      <figcaption id={`${id}-title`} className="sr-only">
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
        {ticks.map((t) => (
          <g key={t}>
            <line x1={pad.left} x2={width - pad.right} y1={y(t)} y2={y(t)} className="chart__grid" />
            <text x={pad.left - 8} y={y(t)} className="chart__tick" textAnchor="end" dominantBaseline="middle">
              {formatValue(t)}
            </text>
          </g>
        ))}
        {points.map((p, i) => {
          const cx = pad.left + band * (i + 0.5);
          const h = p.value > 0 ? Math.max(3, (p.value / top) * innerH) : 2;
          return (
            <g key={p.t}>
              <rect
                x={cx - barW / 2}
                y={pad.top + innerH - h}
                width={barW}
                height={h}
                rx={Math.min(3, h / 2)}
                className={p.value > 0 ? 'chart__bar' : 'chart__bar--empty'}
                style={p.value > 0 ? { animationDelay: `${i * 16}ms` } : undefined}
              >
                <title>
                  {formatTime(p.t)}: {formatValue(p.value)}
                </title>
              </rect>
              {i % labelEvery === 0 && (
                <text x={cx} y={height - 8} className="chart__tick" textAnchor="middle">
                  {formatTick(p.t)}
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

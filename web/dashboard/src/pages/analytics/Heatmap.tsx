import { useRef, useState } from 'react';
import type { KeyboardEvent } from 'react';
import { keepPreviousData, useQuery } from '@tanstack/react-query';
import { analytics } from '../../api/endpoints';
import type { AnalyticsBreakdownRow } from '../../api/types';
import { Section } from '../../components/Misc';
import { EmptyState, QueryState } from '../../components/States';
import { formatCount, formatPercent } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import type { BusinessFilter } from './Business';
import { WEEKDAYS, hourLabel } from './labels';

const HOURS = Array.from({ length: 24 }, (_, h) => h);

/** The fill of a cell: ink at an opacity that grows with the payments (the only accent is black). */
function shade(payments: number, max: number): string | undefined {
  if (payments <= 0 || max <= 0) return undefined;
  return `rgba(13, 13, 13, ${(0.1 + 0.9 * (payments / max)).toFixed(3)})`;
}

/**
 * Payments by weekday and hour in the account's time zone (weekday_hour keys "<1-7>-<0-23>",
 * Monday 1). A table: one row per weekday, one column per hour. Each cell is a button with the
 * figures as its name; arrow keys, Home and End move between cells (one tab stop), and the
 * focused or hovered cell shows a tooltip.
 */
export function HeatmapSection({ filter }: { filter: BusinessFilter }) {
  const query = useQuery({
    queryKey: ['analytics', 'breakdown', { from: filter.from, to: filter.to, currency: filter.currency || undefined }, 'weekday_hour'],
    queryFn: () => analytics.breakdown({ from: filter.from, to: filter.to, currency: filter.currency || undefined, dimension: 'weekday_hour' }),
    enabled: filter.enabled,
    placeholderData: keepPreviousData,
  });
  const data = query.data;
  const cells = new Map<string, AnalyticsBreakdownRow>((data?.rows ?? []).map((r) => [r.key, r]));
  const max = Math.max(0, ...(data?.rows ?? []).map((r) => r.payments));
  const [active, setActive] = useState<{ d: number; h: number }>({ d: 1, h: 9 });
  const [shown, setShown] = useState<{ d: number; h: number } | null>(null);
  const grid = useRef<HTMLTableElement>(null);

  const describe = (d: number, h: number) => {
    const r = cells.get(`${d}-${h}`);
    const n = r?.payments ?? 0;
    const parts = [`${WEEKDAYS[d - 1]}, ${hourLabel(h)}`, `${formatCount(n)} payment${n === 1 ? '' : 's'}`];
    if (r && n > 0) {
      parts.push(`${formatPercent(r.success_rate)} success rate`);
      parts.push(`${formatMoney(r.gross_volume, data?.currency)} gross`);
    }
    return parts.join(' · ');
  };

  const focusCell = (d: number, h: number) => {
    setActive({ d, h });
    setShown({ d, h });
    grid.current?.querySelector<HTMLButtonElement>(`[data-cell="${d}-${h}"]`)?.focus();
  };

  const onKey = (e: KeyboardEvent<HTMLButtonElement>, d: number, h: number) => {
    const moves: Record<string, [number, number]> = {
      ArrowLeft: [d, Math.max(0, h - 1)],
      ArrowRight: [d, Math.min(23, h + 1)],
      ArrowUp: [Math.max(1, d - 1), h],
      ArrowDown: [Math.min(7, d + 1), h],
      Home: [d, 0],
      End: [d, 23],
    };
    const to = moves[e.key];
    if (to) {
      e.preventDefault();
      focusCell(to[0], to[1]);
    } else if (e.key === 'Escape') {
      setShown(null);
    }
  };

  return (
    <Section title="When customers pay" id="an-heatmap">
      <p className="small muted">
        Payments by weekday and hour{data ? ` in ${data.timezone}` : ''}; darker cells had more. Hover over a cell or move with the arrow keys for its
        figures.
      </p>
      <QueryState query={query} isEmpty={max === 0} empty={<EmptyState title="No payments in this period" />}>
        {/* eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- scrollable region must be focusable */}
        <div className="table-wrap" role="region" aria-label="Payments by weekday and hour" tabIndex={0}>
          <table className="heatmap" ref={grid} onMouseLeave={() => setShown(null)}>
            <caption className="sr-only">Payments by weekday and hour{data ? ` (${data.currency}, ${data.timezone})` : ''}</caption>
            <thead>
              <tr>
                <td />
                {HOURS.map((h) => (
                  <th key={h} scope="col" className="heatmap__hour">
                    <span aria-hidden="true">{h % 3 === 0 ? String(h).padStart(2, '0') : ''}</span>
                    <span className="sr-only">{hourLabel(h)}</span>
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {WEEKDAYS.map((name, i) => {
                const d = i + 1;
                return (
                  <tr key={name}>
                    <th scope="row" className="heatmap__day">
                      <abbr title={name}>{name.slice(0, 3)}</abbr>
                    </th>
                    {HOURS.map((h) => {
                      const n = cells.get(`${d}-${h}`)?.payments ?? 0;
                      const isActive = active.d === d && active.h === h;
                      const isShown = shown?.d === d && shown?.h === h;
                      return (
                        <td key={h} className="heatmap__cell">
                          <button
                            type="button"
                            data-cell={`${d}-${h}`}
                            className={`heatmap__btn${n > 0 ? '' : ' heatmap__btn--empty'}`}
                            style={{ background: shade(n, max) }}
                            tabIndex={isActive ? 0 : -1}
                            aria-label={describe(d, h)}
                            onKeyDown={(e) => onKey(e, d, h)}
                            onFocus={() => {
                              setActive({ d, h });
                              setShown({ d, h });
                            }}
                            onBlur={() => setShown(null)}
                            onMouseEnter={() => setShown({ d, h })}
                          />
                          {isShown && (
                            <span aria-hidden="true" className={`heatmap__tip${h >= 18 ? ' heatmap__tip--left' : ''}${d <= 2 ? ' heatmap__tip--below' : ''}`}>
                              {describe(d, h)}
                            </span>
                          )}
                        </td>
                      );
                    })}
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
        <div className="heatmap__legend" aria-hidden="true">
          <span>Fewer</span>
          {[0.1, 0.32, 0.55, 0.77, 1].map((a) => (
            <span key={a} className="heatmap__swatch" style={{ background: `rgba(13, 13, 13, ${a})` }} />
          ))}
          <span>More ({formatCount(max)} at most)</span>
        </div>
      </QueryState>
    </Section>
  );
}

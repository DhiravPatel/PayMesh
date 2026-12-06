import type { ReactNode } from 'react';

export interface Column<T> {
  header: ReactNode;
  cell: (row: T) => ReactNode;
  align?: 'left' | 'right' | 'center';
  /** Hide on narrow screens. */
  priority?: 'low';
  key?: string;
}

/**
 * Semantic data table with caption and scoped headers. Wrapped in a focusable scroll region so
 * keyboard users can scroll wide tables at 360 px.
 */
export function Table<T>({
  columns,
  rows,
  rowKey,
  caption,
  captionHidden = false,
}: {
  columns: Column<T>[];
  rows: T[];
  rowKey: (row: T, index: number) => string;
  caption: string;
  captionHidden?: boolean;
}) {
  return (
    // eslint-disable-next-line jsx-a11y/no-noninteractive-tabindex -- scrollable region must be focusable
    <div className="table-wrap" role="region" aria-label={caption} tabIndex={0}>
      <table className="table">
        <caption className={captionHidden ? 'sr-only' : undefined}>{caption}</caption>
        <thead>
          <tr>
            {columns.map((c, i) => (
              <th
                key={c.key ?? i}
                scope="col"
                className={[c.align ? `align-${c.align}` : '', c.priority === 'low' ? 'col-low' : ''].join(' ').trim() || undefined}
              >
                {c.header}
              </th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((r, ri) => (
            <tr key={rowKey(r, ri)}>
              {columns.map((c, i) => (
                <td
                  key={c.key ?? i}
                  className={[c.align ? `align-${c.align}` : '', c.priority === 'low' ? 'col-low' : ''].join(' ').trim() || undefined}
                >
                  {c.cell(r)}
                </td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { transferStatements } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { TransferTotal } from '../../api/types';
import { Metric } from '../../components/Metric';
import { Money, Mono, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatCount, formatPeriod } from '../../lib/format';
import { formatMoney } from '../../lib/money';
import { PeriodPicker, usePeriod } from './PeriodPicker';

/** What every recipient received in a period. */
export default function TransferStatements() {
  const period = usePeriod();
  const q = period.range ?? { from: '', to: '' };
  const enabled = period.range !== null;
  const sums = useQuery({
    queryKey: ['transfers', 'totals', 'currency', q],
    queryFn: () => transferStatements.totals({ ...q, group_by: 'currency', limit: 100 }),
    enabled,
  });
  const list = useCursorList<TransferTotal>(['transfers', 'totals', 'recipient', q], (c) => transferStatements.totals({ ...q, ...c }), { enabled });

  return (
    <>
      <PageHeader
        breadcrumb={{ to: '/transfers', label: 'Transfers' }}
        title="Statements"
        subtitle="What reached each recipient in a period and what was taken back. A reversal counts in the period it was made, not in that of its transfer."
      />
      <PeriodPicker period={period} />
      {period.range && (
        <>
          {sums.data?.data.map((s) => (
            <div className="metrics" role="list" aria-label={`Totals in ${s.currency}`} key={s.currency}>
              <div role="listitem">
                <Metric label={`Transferred, ${s.currency}`} icon="split" note={`${formatCount(s.transfer_count)} transfers`} value={formatMoney(s.transferred, s.currency)} />
              </div>
              <div role="listitem">
                <Metric label={`Taken back, ${s.currency}`} icon="refunds" note={`${formatCount(s.reversal_count)} reversals`} value={formatMoney(s.reversed, s.currency)} />
              </div>
              <div role="listitem">
                <Metric label={`Net to recipients, ${s.currency}`} icon="volume" note={formatPeriod(period.range!.from, period.range!.to, period.tz)} value={formatMoney(s.net, s.currency)} />
              </div>
            </div>
          ))}
          <QueryState
            query={list}
            isEmpty={list.items.length === 0}
            empty={<EmptyState title="Nothing moved in this period">Transfers appear here once the provider has processed them.</EmptyState>}
          >
            <Table
              caption="Totals by recipient"
              captionHidden
              rows={list.items}
              rowKey={(t) => t.id}
              columns={[
                {
                  header: 'Recipient',
                  cell: (t) => (
                    <>
                      <Link to={`/transfers/recipients/${t.recipient_id}?from=${period.from}&to=${period.to}`}>{t.recipient_name || t.recipient_id}</Link>
                      {t.recipient_reference && (
                        <div className="muted">
                          <Mono>{t.recipient_reference}</Mono>
                        </div>
                      )}
                    </>
                  ),
                },
                { header: 'Transfers', align: 'right', cell: (t) => formatCount(t.transfer_count), priority: 'low' },
                { header: 'Transferred', align: 'right', cell: (t) => <Money amount={t.transferred} currency={t.currency} /> },
                { header: 'Taken back', align: 'right', cell: (t) => (t.reversed ? <Money amount={t.reversed} currency={t.currency} /> : '—') },
                { header: 'Net', align: 'right', cell: (t) => <Money amount={t.net} currency={t.currency} /> },
              ]}
            />
            <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
          </QueryState>
        </>
      )}
    </>
  );
}

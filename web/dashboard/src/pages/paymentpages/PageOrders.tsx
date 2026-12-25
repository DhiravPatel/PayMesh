import { useState } from 'react';
import { Link } from 'react-router-dom';
import { paymentPages } from '../../api/endpoints';
import { describeError } from '../../api/errors';
import { fetchUpTo, useCursorList } from '../../api/pagination';
import type { PaymentPage, PaymentPageOrder } from '../../api/types';
import { Badge, StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { SelectField } from '../../components/Field';
import { Money, Section } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { useToast } from '../../components/Toasts';
import { downloadCsv } from '../../lib/csv';
import type { Cell } from '../../lib/csv';
import { formatCount, formatDateTime } from '../../lib/format';
import { formatMoney, minorToDecimalString } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { RestockDialog, restockable } from './RestockDialog';

/** The most orders that one file can have. */
export const MAX_EXPORT = 5000;

const STATUS_LABELS: Record<string, string> = { paid: 'Paid', open: 'Not paid' };

/** "2 × Place (1 back in stock), 1 × Apron". */
export const itemsOf = (o: PaymentPageOrder) =>
  o.lines.map((l) => `${formatCount(l.quantity)} × ${l.name}${l.restocked ? ` (${formatCount(l.restocked)} back in stock)` : ''}`).join(', ');

/** The orders as a file, with a column for each question that was answered. `amount` is what was paid, after a discount. */
export function ordersTable(orders: PaymentPageOrder[]): Cell[][] {
  const questions = new Map<string, string>();
  for (const o of orders) for (const a of o.answers ?? []) if (!questions.has(a.key)) questions.set(a.key, a.label);
  const keys = [...questions.keys()];
  return [
    ['order', 'created_at', 'status', 'paid_at', 'amount', 'currency', 'discount_code', 'discount_amount', 'items', 'name', 'email', 'phone', 'payment_id', ...questions.values()],
    ...orders.map((o) => [
      o.id,
      o.created_at,
      o.status,
      o.paid_at,
      minorToDecimalString(o.amount, o.currency),
      o.currency,
      o.discount?.code,
      o.discount ? minorToDecimalString(o.discount.amount, o.currency) : undefined,
      itemsOf(o),
      o.customer?.name,
      o.customer?.email,
      o.customer?.phone,
      o.payment_id,
      ...keys.map((key) => o.answers?.find((a) => a.key === key)?.value),
    ]),
  ];
}

export function PageOrders({ page: p }: { page: PaymentPage }) {
  const toast = useToast();
  const canPii = useCan('customers:read_pii');
  const canManage = useCan('payment_links:manage');
  const [restocking, setRestocking] = useState<PaymentPageOrder | null>(null);
  const [status, setStatus] = useState('');
  const [wantPii, setWantPii] = useState(false);
  const showPii = wantPii && canPii;
  const [downloading, setDownloading] = useState(false);
  const filters = { payment_page_id: p.id, status: status || undefined };
  const list = useCursorList<PaymentPageOrder>(['payment_pages', 'orders', filters, showPii], (c) => paymentPages.orders({ ...filters, ...c }, showPii));

  const download = async () => {
    setDownloading(true);
    try {
      const { items, more } = await fetchUpTo(MAX_EXPORT, (c) => paymentPages.orders({ ...filters, ...c }, showPii));
      downloadCsv(`orders-${p.slug}.csv`, ordersTable(items));
      if (more) toast.info(`The file has the newest ${formatCount(MAX_EXPORT)} orders. There are more.`);
    } catch (e) {
      toast.error(describeError(e));
    } finally {
      setDownloading(false);
    }
  };

  return (
    <Section
      title="Orders"
      id="page-orders"
      actions={
        <>
          {canPii && (
            <Button size="sm" aria-pressed={showPii} loading={list.isPlaceholderData} onClick={() => setWantPii(!showPii)}>
              {showPii ? 'Hide customer details' : 'Show customer details'}
            </Button>
          )}
          <Button size="sm" onClick={() => void download()} loading={downloading}>
            Download CSV
          </Button>
        </>
      }
    >
      <p className="muted small">
        {showPii ? 'Customer details are shown, and the file has them too.' : `Customer details are masked, also in the file.${canPii ? ' Showing them is recorded in the audit log.' : ''}`} The
        file has at most {formatCount(MAX_EXPORT)} orders, the newest first.
      </p>
      <div className="filters__form filters__form--inline" role="search" aria-label="Order filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={Object.entries(STATUS_LABELS).map(([value, label]) => ({ value, label }))}
        />
      </div>
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          status ? (
            <EmptyState title="No orders with this status" />
          ) : (
            <EmptyState title="No orders yet">What customers order on this page appears here.</EmptyState>
          )
        }
      >
        <Table
          caption="Orders of this page"
          captionHidden
          rows={list.items}
          rowKey={(o) => o.id}
          columns={[
            { header: 'Date', cell: (o) => formatDateTime(o.created_at) },
            {
              header: 'Customer',
              cell: (o) => {
                const [first, ...rest] = [o.customer?.name, o.customer?.email, o.customer?.phone].filter(Boolean);
                return (
                  <>
                    {first ?? '—'}
                    {rest.map((v) => (
                      <div key={v} className="muted small">
                        {v}
                      </div>
                    ))}
                  </>
                );
              },
            },
            { header: 'Items', cell: itemsOf },
            ...(showPii
              ? [
                  {
                    header: 'Answers',
                    cell: (o: PaymentPageOrder) =>
                      o.answers?.length
                        ? o.answers.map((a) => (
                            <div key={a.key} className="small">
                              <span className="muted">{a.label}:</span> {a.value}
                            </div>
                          ))
                        : '—',
                  },
                ]
              : []),
            {
              header: 'Amount',
              align: 'right',
              cell: (o) => (
                <>
                  <Money amount={o.amount} currency={o.currency} />
                  {o.discount && (
                    <div className="muted small">
                      {formatMoney(o.discount.amount, o.currency)} off with <span className="mono">{o.discount.code}</span>
                    </div>
                  )}
                </>
              ),
            },
            { header: 'Status', cell: (o) => (o.status === 'open' ? <Badge>{STATUS_LABELS.open}</Badge> : <StatusBadge status={o.status} />) },
            {
              header: 'Payment',
              cell: (o) =>
                o.payment_id ? (
                  <Link to={`/payments/${o.payment_id}`} className="mono">
                    {o.payment_id}
                  </Link>
                ) : (
                  '—'
                ),
            },
            ...(canManage
              ? [
                  {
                    header: <span className="sr-only">Actions</span>,
                    cell: (o: PaymentPageOrder) =>
                      restockable(o).length > 0 && (
                        <Button size="sm" onClick={() => setRestocking(o)}>
                          Return to stock<span className="sr-only"> for order {o.id}</span>
                        </Button>
                      ),
                  },
                ]
              : []),
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>
      {restocking && <RestockDialog key={restocking.id} order={restocking} onClose={() => setRestocking(null)} />}
    </Section>
  );
}

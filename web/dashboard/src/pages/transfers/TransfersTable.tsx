import { Link } from 'react-router-dom';
import type { Transfer } from '../../api/types';
import { Money } from '../../components/Misc';
import { Table } from '../../components/Table';
import type { Column } from '../../components/Table';
import { formatDateTime } from '../../lib/format';
import { TransferStatusBadge, holdText } from './transfer';

/** Transfers in a table; the page of a payment or of a recipient leaves out its own column. */
export function TransfersTable({
  rows,
  recipientName,
  hide,
  caption = 'Transfers',
}: {
  rows: Transfer[];
  recipientName: (id: string) => string;
  hide?: 'payment' | 'recipient';
  caption?: string;
}) {
  const columns: (Column<Transfer> | null)[] = [
    { header: 'Transfer', cell: (t) => <Link to={`/transfers/${t.id}`} className="mono">{t.id}</Link> },
    hide === 'payment' ? null : { header: 'Payment', cell: (t) => <Link to={`/payments/${t.payment_id}`} className="mono">{t.payment_id}</Link> },
    hide === 'recipient' ? null : { header: 'Recipient', cell: (t) => <Link to={`/transfers/recipients/${t.recipient_id}`}>{recipientName(t.recipient_id)}</Link> },
    { header: 'Amount', align: 'right', cell: (t) => <Money amount={t.amount} currency={t.currency} /> },
    { header: 'Status', cell: (t) => <TransferStatusBadge status={t.status} /> },
    { header: 'Reversed', align: 'right', cell: (t) => (t.amount_reversed > 0 ? <Money amount={t.amount_reversed} currency={t.currency} /> : '—') },
    { header: 'On hold', cell: (t) => holdText(t), priority: 'low' },
    { header: 'Created', cell: (t) => formatDateTime(t.created_at), priority: 'low' },
  ];
  return <Table caption={caption} captionHidden rows={rows} rowKey={(t) => t.id} columns={columns.filter((c): c is Column<Transfer> => c !== null)} />;
}

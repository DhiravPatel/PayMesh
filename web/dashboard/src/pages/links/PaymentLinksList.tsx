import { useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { paymentLinks } from '../../api/endpoints';
import type { PaymentLinkInput } from '../../api/endpoints';
import { useCursorList } from '../../api/pagination';
import type { PaymentLink } from '../../api/types';
import { StatusBadge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, localInputToIso } from '../../lib/format';
import { amountHelp, formatMoney, parseMajorToMinor } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { CURRENCIES, useTenant } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';

export const usesOf = (l: PaymentLink) => (l.max_uses ? `${l.use_count} of ${l.max_uses}` : String(l.use_count));

const EMPTY = { amount: '', currency: '', description: '', email: '', maxUses: '', expires: '' };

export default function PaymentLinksList() {
  const canManage = useCan('payment_links:manage');
  const { environment } = useSession();
  const navigate = useNavigate();
  const tenant = useTenant();
  const list = useCursorList<PaymentLink>(['payment_links', 'list'], (c) => paymentLinks.list(c));
  const [creating, setCreating] = useState(false);
  const [f, setF] = useState(EMPTY);
  const set = (key: keyof typeof EMPTY) => (e: { target: { value: string } }) => setF({ ...f, [key]: e.target.value });

  const base = tenant.data?.default_currency ?? 'INR';
  const currency = f.currency || base;
  const amount = parseMajorToMinor(f.amount, currency);
  const amountError = f.amount && !amount ? amountHelp(currency) : null;
  const usesError = f.maxUses && !/^[1-9]\d{0,8}$/.test(f.maxUses) ? 'Enter a whole number, or leave it empty for no limit' : null;
  const expires = localInputToIso(f.expires);
  const expiresError = expires && new Date(expires).getTime() <= Date.now() ? 'Choose a time in the future' : null;

  const create = useApiMutation({
    fn: (body: PaymentLinkInput, key) => paymentLinks.create(body, key),
    invalidate: [['payment_links']],
    silentError: true,
    successMessage: 'Payment link created.',
    onSuccess: (l) => navigate(`/payment-links/${l.id}`),
  });

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!amount || usesError || expiresError) return;
    create.mutate({
      amount,
      currency,
      ...(f.description.trim() ? { description: f.description.trim() } : {}),
      ...(f.email.trim() ? { customer_notify: { email: f.email.trim() } } : {}),
      ...(f.maxUses ? { max_uses: Number(f.maxUses) } : {}),
      ...(expires ? { expires_at: expires } : {}),
    });
  };

  return (
    <>
      <PageHeader
        title="Payment links"
        subtitle="Take a payment without writing code: share the link or its QR code."
        actions={
          canManage && (
            <Button
              variant="primary"
              onClick={() => {
                setF(EMPTY);
                setCreating(true);
              }}
            >
              Create link
            </Button>
          )
        }
      />
      <QueryState query={list} isEmpty={list.items.length === 0} empty={<EmptyState title="No payment links">Create a link, then send it to your customer or print its QR code.</EmptyState>}>
        <Table
          caption="Payment links"
          captionHidden
          rows={list.items}
          rowKey={(l) => l.id}
          columns={[
            { header: 'Link', cell: (l) => <Link to={`/payment-links/${l.id}`}>{l.description || <span className="mono">{l.id}</span>}</Link> },
            { header: 'Amount', align: 'right', cell: (l) => <Money amount={l.amount} currency={l.currency} /> },
            { header: 'Status', cell: (l) => <StatusBadge status={l.status} /> },
            { header: 'Times paid', align: 'right', cell: usesOf },
            { header: 'Expires', cell: (l) => (l.expires_at ? formatDateTime(l.expires_at) : 'Never'), priority: 'low' },
            { header: 'Created', cell: (l) => formatDateTime(l.created_at), priority: 'low' },
          ]}
        />
        <Pagination page={list.page} hasPrev={list.hasPrev} hasNext={list.hasNext} onPrev={list.prev} onNext={list.next} isFetching={list.isFetching} />
      </QueryState>

      <Dialog open={creating} onClose={() => setCreating(false)} title="Create payment link" busy={create.isPending} error={create.error}>
        <form onSubmit={submit} className="form">
          <TextField label="Amount" inputMode="decimal" value={f.amount} onChange={set('amount')} error={amountError} hint={amount ? formatMoney(amount, currency) : undefined} required autoFocus />
          <SelectField label="Currency" value={currency} onChange={set('currency')} options={CURRENCIES.includes(base) ? CURRENCIES : [base, ...CURRENCIES]} />
          <TextField label="Description (optional)" hint="The customer sees this on the payment page." value={f.description} onChange={set('description')} maxLength={500} />
          <TextField
            label="Customer e-mail (optional)"
            type="email"
            hint={environment === 'live' ? 'The link is e-mailed to this address when this server can send e-mail.' : 'Test links are not e-mailed.'}
            value={f.email}
            onChange={set('email')}
          />
          <TextField label="Number of payments (optional)" inputMode="numeric" hint="The link closes after this many. Empty: no limit." value={f.maxUses} onChange={set('maxUses')} error={usesError} />
          <TextField label="Expires (optional)" type="datetime-local" value={f.expires} onChange={set('expires')} error={expiresError} />
          <div className="form-actions">
            <Button onClick={() => setCreating(false)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={create.isPending} disabled={!amount || Boolean(usesError || expiresError)}>
              Create payment link
            </Button>
          </div>
        </form>
      </Dialog>
    </>
  );
}

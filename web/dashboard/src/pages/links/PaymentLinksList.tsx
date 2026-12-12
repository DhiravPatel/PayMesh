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
import { CheckboxField, SelectField, TextField } from '../../components/Field';
import { Mono, Money, PageHeader } from '../../components/Misc';
import { EmptyState, Pagination, QueryState } from '../../components/States';
import { Table } from '../../components/Table';
import { formatDateTime, humanize, localInputToIso } from '../../lib/format';
import { amountHelp, formatMoney, parseMajorToMinor } from '../../lib/money';
import { useCan } from '../../lib/permissions';
import { CURRENCIES, useTenant } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import {
  ChoiceFields,
  LINK_REFERENCE,
  REFERENCE_HELP,
  ReminderFields,
  checkChoice,
  choiceRange,
  emptyChoice,
  isChoice,
  parseReminderDays,
  partialProgress,
} from './linkForm';

export const usesOf = (l: PaymentLink) => (l.max_uses ? `${l.use_count} of ${l.max_uses}` : String(l.use_count));

const EMPTY = { amount: '', currency: '', description: '', reference: '', email: '', maxUses: '', expires: '', minPartial: '', reminderDays: '' };
const STATUSES = ['active', 'inactive', 'expired', 'completed'];

export default function PaymentLinksList() {
  const canManage = useCan('payment_links:manage');
  const { environment } = useSession();
  const navigate = useNavigate();
  const tenant = useTenant();
  const [status, setStatus] = useState('');
  const [reference, setReference] = useState('');
  const filters = { status: status || undefined, reference: reference.trim() || undefined };
  const list = useCursorList<PaymentLink>(['payment_links', 'list', filters], (c) => paymentLinks.list({ ...filters, ...c }));
  const [creating, setCreating] = useState(false);
  const [f, setF] = useState(EMPTY);
  const [partial, setPartial] = useState(false);
  const [choice, setChoice] = useState(false); // the customer chooses the amount
  const [choiceDraft, setChoiceDraft] = useState(emptyChoice);
  const [beforeExpiry, setBeforeExpiry] = useState(false);
  const set = (key: keyof typeof EMPTY) => (e: { target: { value: string } }) => setF({ ...f, [key]: e.target.value });

  const base = tenant.data?.default_currency ?? 'INR';
  const currency = f.currency || base;
  const amount = parseMajorToMinor(f.amount, currency);
  const amountError = f.amount && !amount ? amountHelp(currency) : null;
  const usesError = !partial && f.maxUses && !/^[1-9]\d{0,8}$/.test(f.maxUses) ? 'Enter a whole number, or leave it empty for no limit' : null;
  const expires = localInputToIso(f.expires);
  const expiresError = expires && new Date(expires).getTime() <= Date.now() ? 'Choose a time in the future' : null;
  const referenceError = f.reference.trim() && !LINK_REFERENCE.test(f.reference.trim()) ? REFERENCE_HELP : null;
  const minPartial = partial && f.minPartial ? parseMajorToMinor(f.minPartial, currency) : null;
  const minPartialError =
    partial && f.minPartial ? (!minPartial ? amountHelp(currency) : amount && minPartial > amount ? 'At most the amount of the link' : null) : null;
  const email = f.email.trim();
  const days = email ? parseReminderDays(f.reminderDays) : undefined;
  const daysError = typeof days === 'string' ? days : null;
  const remindBefore = beforeExpiry && Boolean(email && expires);
  const bounds = checkChoice(choiceDraft, currency, amount);
  const choiceInvalid = choice && Object.values(bounds.errors).some(Boolean);
  const invalid = Boolean(usesError || expiresError || referenceError || minPartialError || daysError || choiceInvalid);

  const create = useApiMutation({
    fn: (body: PaymentLinkInput, key) => paymentLinks.create(body, key),
    invalidate: [['payment_links']],
    silentError: true,
    successMessage: 'Payment link created.',
    onSuccess: (l) => navigate(`/payment-links/${l.id}`),
  });

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!amount || invalid) return;
    create.mutate({
      amount,
      currency,
      ...(f.description.trim() ? { description: f.description.trim() } : {}),
      ...(f.reference.trim() ? { reference: f.reference.trim() } : {}),
      ...(email ? { customer_notify: { email } } : {}),
      ...(choice
        ? {
            amount_type: 'customer_choice' as const,
            ...(bounds.min ? { min_amount: bounds.min } : {}),
            ...(bounds.max ? { max_amount: bounds.max } : {}),
            ...(bounds.presets.length ? { presets: bounds.presets } : {}),
          }
        : {}),
      ...(partial ? { accept_partial: true, ...(minPartial ? { min_partial_amount: minPartial } : {}) } : f.maxUses ? { max_uses: Number(f.maxUses) } : {}),
      ...(expires ? { expires_at: expires } : {}),
      ...(Array.isArray(days) ? { reminder_days: days } : {}),
      ...(remindBefore ? { remind_before_expiry: true } : {}),
    });
  };

  return (
    <>
      <PageHeader
        title="Payment links"
        subtitle="Take a payment without writing code: share the link or its QR code."
        actions={
          <>
            <Link to="/batches?type=payment_links" className="btn btn--secondary">
              Batches
            </Link>
            {canManage && (
              <>
                <Link to="/batches/new?type=payment_links" className="btn btn--secondary">
                  Bulk create
                </Link>
                <Button
                  variant="primary"
                  onClick={() => {
                    setF(EMPTY);
                    setPartial(false);
                    setChoice(false);
                    setChoiceDraft(emptyChoice());
                    setBeforeExpiry(false);
                    setCreating(true);
                  }}
                >
                  Create link
                </Button>
              </>
            )}
          </>
        }
      />
      <div className="filters__form filters__form--inline" role="search" aria-label="Payment link filters">
        <SelectField
          label="Status"
          value={status}
          onChange={(e) => setStatus(e.target.value)}
          placeholder="Any status"
          options={STATUSES.map((s) => ({ value: s, label: humanize(s) }))}
        />
        <TextField label="Reference" hint="The exact reference" value={reference} onChange={(e) => setReference(e.target.value)} maxLength={64} spellCheck={false} />
      </div>
      <QueryState
        query={list}
        isEmpty={list.items.length === 0}
        empty={
          status || reference.trim() ? (
            <EmptyState title="No payment links match these filters">Try another status or reference.</EmptyState>
          ) : (
            <EmptyState title="No payment links">Create a link, then send it to your customer or print its QR code.</EmptyState>
          )
        }
      >
        <Table
          caption="Payment links"
          captionHidden
          rows={list.items}
          rowKey={(l) => l.id}
          columns={[
            {
              header: 'Link',
              cell: (l) => (
                <>
                  <Link to={`/payment-links/${l.id}`}>{l.description || <span className="mono">{l.id}</span>}</Link>
                  {l.reference && (
                    <div className="muted">
                      <Mono>{l.reference}</Mono>
                    </div>
                  )}
                </>
              ),
            },
            {
              header: 'Amount',
              align: 'right',
              cell: (l) =>
                isChoice(l) ? (
                  <>
                    Customer chooses
                    <div className="muted small">{choiceRange(l) ?? `Suggested ${formatMoney(l.amount, l.currency)}`}</div>
                  </>
                ) : (
                  <>
                    <Money amount={l.amount} currency={l.currency} />
                    {l.accept_partial && <div className="muted small">{partialProgress(l)}</div>}
                  </>
                ),
            },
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
          <TextField
            label={choice ? 'Suggested amount' : 'Amount'}
            inputMode="decimal"
            value={f.amount}
            onChange={set('amount')}
            error={amountError}
            hint={choice ? `${amount ? `${formatMoney(amount, currency)}. ` : ''}Filled in on the payment page; the customer can change it.` : amount ? formatMoney(amount, currency) : undefined}
            required
            autoFocus
          />
          <SelectField label="Currency" value={currency} onChange={set('currency')} options={CURRENCIES.includes(base) ? CURRENCIES : [base, ...CURRENCIES]} />
          <CheckboxField
            label="Customer chooses the amount"
            hint={partial ? 'Not with payment in parts.' : 'For donations, tips or fees: the customer pays any amount, within the limits you set.'}
            checked={choice}
            onChange={(e) => setChoice(e.target.checked)}
            disabled={partial}
          />
          {choice && <ChoiceFields draft={choiceDraft} onChange={setChoiceDraft} check={bounds} currency={currency} optional />}
          <TextField label="Description (optional)" hint="The customer sees this on the payment page." value={f.description} onChange={set('description')} maxLength={255} />
          <TextField
            label="Reference (optional)"
            hint="Your own reference, such as an invoice number. No two links can have the same one."
            value={f.reference}
            onChange={set('reference')}
            error={referenceError}
            maxLength={64}
            spellCheck={false}
            autoComplete="off"
          />
          <CheckboxField
            label="Let the customer pay in parts"
            hint={choice ? 'Not when the customer chooses the amount.' : 'The customer chooses how much to pay each time, until the whole amount is paid.'}
            checked={partial}
            onChange={(e) => setPartial(e.target.checked)}
            disabled={choice}
          />
          {partial && (
            <TextField
              label="Smallest part (optional)"
              hint={`${minPartial ? `${formatMoney(minPartial, currency)}. ` : ''}Each payment but the last must be at least this much.`}
              inputMode="decimal"
              value={f.minPartial}
              onChange={set('minPartial')}
              error={minPartialError}
            />
          )}
          <TextField
            label="Customer e-mail (optional)"
            type="email"
            hint={environment === 'live' ? 'The link is e-mailed to this address when this server can send e-mail.' : 'Test links are not e-mailed.'}
            value={f.email}
            onChange={set('email')}
          />
          {!partial && (
            <TextField label="Number of payments (optional)" inputMode="numeric" hint="The link closes after this many. Empty: no limit." value={f.maxUses} onChange={set('maxUses')} error={usesError} />
          )}
          <TextField label="Expires (optional)" type="datetime-local" value={f.expires} onChange={set('expires')} error={expiresError} />
          <ReminderFields
            days={f.reminderDays}
            onDays={(v) => setF({ ...f, reminderDays: v })}
            daysError={daysError}
            before={beforeExpiry}
            onBefore={setBeforeExpiry}
            hasEmail={Boolean(email)}
            hasExpiry={Boolean(expires)}
            live={environment === 'live'}
          />
          <div className="form-actions">
            <Button onClick={() => setCreating(false)}>Cancel</Button>
            <Button type="submit" variant="primary" loading={create.isPending} disabled={!amount || invalid}>
              Create payment link
            </Button>
          </div>
        </form>
      </Dialog>
    </>
  );
}

import { useState } from 'react';
import type { FormEvent } from 'react';
import { useNavigate } from 'react-router-dom';
import { mandates } from '../../api/endpoints';
import type { DebitInput } from '../../api/endpoints';
import type { Mandate } from '../../api/types';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { TextField } from '../../components/Field';
import { amountHelp, formatMoney, parseMajorToMinor } from '../../lib/money';
import { useApiMutation } from '../../lib/useApiMutation';

/** Takes a payment with an approved mandate. */
export function DebitMandate({ mandate: m, open, onClose }: { mandate: Mandate; open: boolean; onClose: () => void }) {
  const navigate = useNavigate();
  const [f, setF] = useState({ amount: '', order: '', description: '' });
  const set = (key: keyof typeof f) => (e: { target: { value: string } }) => setF({ ...f, [key]: e.target.value });
  const fixed = m.amount_rule === 'fixed';
  const limit = formatMoney(m.max_amount, m.currency);
  const amount = fixed ? m.max_amount : parseMajorToMinor(f.amount, m.currency);
  const amountError = fixed || !f.amount ? null : !amount ? amountHelp(m.currency) : amount > m.max_amount ? `The customer approved at most ${limit}` : null;
  const order = f.order.trim();

  const debit = useApiMutation({
    fn: (body: DebitInput, key) => mandates.debit(m.id, body, key),
    invalidate: [['payments'], ['mandates']],
    silentError: true,
    successMessage: 'Debit sent to the provider.',
    onSuccess: (p) => navigate(`/payments/${p.id}`),
  });
  const ready = Boolean(amount && order) && !amountError;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!ready || !amount) return;
    debit.mutate({ amount, order_id: order, ...(f.description.trim() ? { description: f.description.trim() } : {}) });
  };

  return (
    <Dialog open={open} onClose={onClose} title="Debit customer" busy={debit.isPending} error={debit.error}>
      <form onSubmit={submit} className="form">
        {fixed ? (
          <p>
            The customer is charged <strong>{limit}</strong>, the amount they approved.
          </p>
        ) : (
          <TextField label={`Amount (${m.currency})`} inputMode="decimal" hint={`At most ${limit}.`} value={f.amount} onChange={set('amount')} error={amountError} required autoFocus />
        )}
        <TextField label="Order ID" hint="Your own reference. Each debit needs a new one." value={f.order} onChange={set('order')} maxLength={64} required />
        <TextField label="Description (optional)" value={f.description} onChange={set('description')} maxLength={500} />
        <div className="form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={debit.isPending} disabled={!ready}>
            Debit {amount && !amountError ? formatMoney(amount, m.currency) : 'customer'}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

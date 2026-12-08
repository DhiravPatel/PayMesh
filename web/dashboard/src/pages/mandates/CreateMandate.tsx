import { useState } from 'react';
import type { FormEvent } from 'react';
import { useNavigate } from 'react-router-dom';
import { mandates } from '../../api/endpoints';
import type { MandateInput } from '../../api/endpoints';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { localInputToIso } from '../../lib/format';
import { parseMajorToMinor } from '../../lib/money';
import { CURRENCIES, useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';

/** The methods providers offer recurring payments for, and the one currency some of them take. */
const METHODS: Record<string, { label: string; method: MandateInput['method']; currency?: string }> = {
  upi: { label: 'UPI AutoPay', method: { type: 'upi' }, currency: 'INR' },
  card: { label: 'Card', method: { type: 'card' } },
  sepa_debit: { label: 'SEPA direct debit', method: { type: 'international_apm', apm: { type: 'sepa_debit' } }, currency: 'EUR' },
};

const FREQUENCIES = [
  { value: 'weekly', label: 'Every week' },
  { value: 'monthly', label: 'Every month' },
  { value: 'yearly', label: 'Every year' },
  { value: 'as_presented', label: 'Whenever you charge' },
];

const EMPTY = { customer: '', method: 'upi', rule: 'max', amount: '', currency: '', frequency: 'monthly', end: '' };

/** Sets up recurring payments; the customer approves them with the link on the mandate's page. */
export function CreateMandate({ open, onClose, customerId }: { open: boolean; onClose: () => void; customerId?: string }) {
  const navigate = useNavigate();
  const tenant = useTenant();
  const [f, setF] = useState(EMPTY);
  const set = (key: keyof typeof EMPTY) => (e: { target: { value: string } }) => setF({ ...f, [key]: e.target.value });

  const choice = METHODS[f.method]!;
  const base = tenant.data?.default_currency ?? 'INR';
  const currency = choice.currency ?? (f.currency || base);
  const amount = parseMajorToMinor(f.amount, currency);
  const customer = customerId ?? f.customer.trim();
  const customerError = customer && !customer.startsWith('cus_') ? 'A customer ID starts with cus_' : null;
  const end = localInputToIso(f.end && `${f.end}T23:59`); // the end of that day where the merchant is
  const endError = end && new Date(end).getTime() <= Date.now() ? 'Choose a date in the future' : null;

  const create = useApiMutation({
    fn: (body: MandateInput, key) => mandates.create(body, key),
    invalidate: [['mandates']],
    successMessage: 'Mandate created.',
    onSuccess: (m) => {
      setF(EMPTY);
      onClose();
      navigate(`/mandates/${m.id}`);
    },
  });
  const ready = Boolean(customer && amount) && !customerError && !endError;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!ready || !amount) return;
    create.mutate({
      customer_id: customer,
      method: choice.method,
      amount_rule: f.rule,
      max_amount: amount,
      currency,
      frequency: f.frequency,
      ...(end ? { end_at: end } : {}),
    });
  };

  return (
    <Dialog open={open} onClose={onClose} title="Set up recurring payments" busy={create.isPending}>
      <form onSubmit={submit} className="form">
        {!customerId && (
          <TextField label="Customer ID" hint="From the Customers page, e.g. cus_01J…" value={f.customer} onChange={set('customer')} error={customerError} required autoFocus />
        )}
        <SelectField label="Method" value={f.method} onChange={set('method')} options={Object.entries(METHODS).map(([value, m]) => ({ value, label: m.label }))} />
        <SelectField
          label="Amount of each debit"
          value={f.rule}
          onChange={set('rule')}
          options={[
            { value: 'max', label: 'Up to a limit' },
            { value: 'fixed', label: 'Always the same' },
          ]}
        />
        <TextField
          label={f.rule === 'max' ? 'Limit for each debit' : 'Amount'}
          inputMode="decimal"
          value={f.amount}
          onChange={set('amount')}
          error={f.amount && !amount ? `Enter an amount in ${currency}, e.g. 499` : null}
          required
        />
        <SelectField
          label="Currency"
          value={currency}
          onChange={set('currency')}
          disabled={Boolean(choice.currency)}
          options={CURRENCIES.includes(currency) ? CURRENCIES : [currency, ...CURRENCIES]}
        />
        <SelectField label="How often" hint="The customer sees this. You start every debit yourself." value={f.frequency} onChange={set('frequency')} options={FREQUENCIES} />
        <TextField label="Ends on (optional)" type="date" value={f.end} onChange={set('end')} error={endError} />
        <div className="form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={create.isPending} disabled={!ready}>
            Create mandate
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

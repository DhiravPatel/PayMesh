import { useState } from 'react';
import type { FormEvent } from 'react';
import { invoices } from '../../api/endpoints';
import { isApiError } from '../../api/errors';
import type { Address, Invoice, InvoiceLineInput, InvoiceRequest } from '../../api/types';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { CheckboxField, SelectField, TextAreaField, TextField } from '../../components/Field';
import { Callout } from '../../components/Misc';
import { PLACES, addressProblem, cleanAddress, draftReason, percentToBps, sumAmounts, validGstin } from '../../lib/invoices';
import { amountHelp, formatMoney, parseMajorToMinor } from '../../lib/money';
import { useApiMutation } from '../../lib/useApiMutation';
import { AddressFields, invoiceName } from './parts';
import type { AddressErrors } from './parts';

interface LineDraft {
  description: string;
  code: string;
  quantity: string;
  unit: string;
  amount: string;
  rate: string;
}

const LINE: LineDraft = { description: '', code: '', quantity: '', unit: '', amount: '', rate: '' };
const EMPTY = { name: '', taxId: '', address: {} as Address, place: '', note: '', split: false, lines: [LINE] };

type Errors = AddressErrors & { name?: string | null; taxId?: string | null; place?: string | null; lines?: string | null; note?: string | null } & Record<string, string | null | undefined>;

/** A line as the API takes it, or the problem with it. */
export function lineInput(l: LineDraft, currency: string): { line?: InvoiceLineInput; error?: { field: keyof LineDraft; message: string } } {
  const description = l.description.trim();
  if (!description || description.length > 500) return { error: { field: 'description', message: 'Describe the item, up to 500 characters.' } };
  const amount = parseMajorToMinor(l.amount, currency);
  if (amount === null || amount <= 0) return { error: { field: 'amount', message: amountHelp(currency) } };
  const quantity = l.quantity.trim() === '' ? undefined : Number(l.quantity);
  if (quantity !== undefined && !(Number.isInteger(quantity) && quantity >= 1 && quantity <= 1_000_000_000)) return { error: { field: 'quantity', message: 'A whole number from 1.' } };
  const rate = l.rate.trim() === '' ? undefined : percentToBps(l.rate);
  if (rate === null) return { error: { field: 'rate', message: 'A percentage from 0 to 100, such as 18 or 2.5.' } };
  const line: InvoiceLineInput = { description, amount };
  if (l.code.trim()) line.code = l.code.trim();
  if (quantity !== undefined) line.quantity = quantity;
  if (l.unit.trim()) line.unit = l.unit.trim();
  if (rate !== undefined) line.tax_rate = rate;
  return { line };
}

/**
 * Makes the invoice of a succeeded payment, or completes its draft (POST /v1/payments/{id}/invoice).
 * Empty fields take what PayMesh knows from the customer and the payment.
 */
export function InvoiceForm({
  open,
  onClose,
  payment,
  draft,
}: {
  open: boolean;
  onClose: () => void;
  payment: { id: string; amount_captured: number; currency: string };
  draft?: Invoice | null;
}) {
  const [f, setF] = useState(EMPTY);
  const [errors, setErrors] = useState<Errors>({});
  const [missing, setMissing] = useState<string | null>(null);
  const { currency, amount_captured: total } = payment;
  const close = () => {
    setErrors({});
    setMissing(null);
    create.reset();
    onClose();
  };
  const create = useApiMutation({
    fn: (body: InvoiceRequest, key) => invoices.create(payment.id, body, key),
    invalidate: [['invoices']],
    silentError: true,
    successMessage: (i: Invoice) => `${invoiceName(i)} issued.`,
    onSuccess: () => {
      setF(EMPTY);
      close();
    },
  });

  const amounts = f.lines.map((l) => {
    const v = parseMajorToMinor(l.amount, currency);
    return v !== null && v > 0 ? v : null;
  });
  const sum = sumAmounts(amounts);
  const setLine = (n: number, key: keyof LineDraft, v: string) => setF({ ...f, lines: f.lines.map((l, i) => (i === n ? { ...l, [key]: v } : l)) });

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const err: Errors = {};
    const taxId = f.taxId.trim().toUpperCase();
    const address = cleanAddress(f.address);
    const country = address?.country ?? '';
    if (f.name.length > 200) err.name = 'At most 200 characters.';
    if (taxId.length > 30) err.taxId = 'At most 30 characters.';
    else if (taxId && (country === '' || country === 'IN') && !validGstin(taxId))
      err.taxId = 'This is not a valid GSTIN. For a tax number of another country, enter the buyer’s country too.';
    err.address = addressProblem(address);
    if (f.note.length > 500) err.note = 'At most 500 characters.';
    const lines: InvoiceLineInput[] = [];
    if (f.split) {
      f.lines.forEach((l, n) => {
        const r = lineInput(l, currency);
        if (r.error) err[`line${n}.${r.error.field}`] = r.error.message;
        else lines.push(r.line!);
      });
      if (lines.length === f.lines.length && sum !== total)
        err.lines = `The lines add up to ${formatMoney(sum, currency)}. They must add up to the captured amount, ${formatMoney(total, currency)}.`;
    }
    const bad = Object.values(err).some(Boolean);
    setErrors(err);
    setMissing(null);
    if (bad) return;
    const body: InvoiceRequest = {};
    const buyer = { ...(f.name.trim() ? { name: f.name.trim() } : {}), ...(taxId ? { tax_id: taxId } : {}), ...(address ? { address } : {}) };
    if (Object.keys(buyer).length) body.buyer = buyer;
    if (lines.length) body.lines = lines;
    if (f.place) body.place_of_supply = f.place;
    if (f.note.trim()) body.note = f.note.trim();
    create.mutate(body, {
      onError: (e2) => {
        if (!isApiError(e2) || e2.code !== 'invoice_details_missing') return;
        const reason = typeof e2.details?.draft_reason === 'string' ? e2.details.draft_reason : '';
        setMissing(draftReason(reason));
        if (reason === 'buyer_state_unknown') setErrors({ state: 'Choose the buyer’s state, or a place of supply.', place: 'Or choose the place of supply.' });
        if (reason === 'buyer_tax_id_invalid') setErrors({ taxId: 'Enter a valid GSTIN, or the buyer’s country if they are not in India.' });
        if (reason === 'buyer_details_required') setErrors({ name: 'Enter the buyer’s name.', line1: 'Enter the buyer’s address.' });
      },
    });
  };

  const shownError = isApiError(create.error) && create.error.code === 'invoice_details_missing' ? null : create.error;
  return (
    <Dialog open={open} onClose={close} title={draft ? 'Complete invoice' : 'Create invoice'} size="lg" busy={create.isPending} error={shownError}>
      <form className="form" onSubmit={submit} noValidate aria-label={draft ? 'Complete invoice' : 'Create invoice'}>
        {draft?.status === 'draft' && (
          <Callout tone="warning">
            {draftReason(draft.draft_reason)} Fill in what is missing. The customer can also do it from the invoice link.
          </Callout>
        )}
        <p className="muted small">
          Prices include tax. Leave a field empty to use what PayMesh knows from the customer and the payment. The invoice gets its number when
          it is issued, and cannot be changed afterwards.
        </p>
        {missing && (
          <p className="form-error" role="alert">
            Not issued: {missing}
          </p>
        )}
        <div className="grid-2">
          <TextField label="Buyer name" value={f.name} onChange={(e) => setF({ ...f, name: e.target.value })} error={errors.name} maxLength={200} autoComplete="off" />
          <TextField
            label="GSTIN or tax number"
            hint="15 characters for a GSTIN, such as 27AAPFU0939F1ZV."
            value={f.taxId}
            onChange={(e) => setF({ ...f, taxId: e.target.value.toUpperCase() })}
            error={errors.taxId}
            maxLength={30}
            spellCheck={false}
            autoComplete="off"
          />
        </div>
        <AddressFields
          legend="Buyer address"
          value={f.address}
          onChange={(address) => setF({ ...f, address })}
          errors={errors}
          countryHint="Two letters. Empty means India."
        />
        <SelectField
          label="Place of supply (optional)"
          hint="Leave empty to work it out from the buyer’s GSTIN or address."
          value={f.place}
          onChange={(e) => setF({ ...f, place: e.target.value })}
          placeholder="From the buyer"
          options={PLACES.map((p) => ({ value: p.code, label: `${p.code} ${p.name}` }))}
          error={errors.place}
        />
        <CheckboxField
          label="Split into lines"
          hint={`Otherwise the invoice has one line for the whole payment, ${formatMoney(total, currency)}.`}
          checked={f.split}
          onChange={(e) => setF({ ...f, split: e.target.checked })}
        />
        {f.split && (
          <fieldset className="fieldset">
            <legend>Lines (amounts include tax)</legend>
            {f.lines.map((l, n) => (
              <fieldset key={n} className="fieldset fieldset--nested">
                <legend>Line {n + 1}</legend>
                <TextField label="Description" value={l.description} onChange={(e) => setLine(n, 'description', e.target.value)} error={errors[`line${n}.description`]} maxLength={500} />
                <div className="grid-3">
                  <TextField label="Amount" hint={currency} inputMode="decimal" value={l.amount} onChange={(e) => setLine(n, 'amount', e.target.value)} error={errors[`line${n}.amount`]} />
                  <TextField label="Quantity" inputMode="numeric" placeholder="1" value={l.quantity} onChange={(e) => setLine(n, 'quantity', e.target.value)} error={errors[`line${n}.quantity`]} />
                  <TextField label="Unit" placeholder="NOS" value={l.unit} onChange={(e) => setLine(n, 'unit', e.target.value)} maxLength={20} />
                  <TextField label="HSN or SAC code" hint="Empty: from the settings." inputMode="numeric" value={l.code} onChange={(e) => setLine(n, 'code', e.target.value)} maxLength={20} />
                  <TextField label="Tax rate (%)" hint="Empty: from the settings." inputMode="decimal" value={l.rate} onChange={(e) => setLine(n, 'rate', e.target.value)} error={errors[`line${n}.rate`]} />
                </div>
                {f.lines.length > 1 && (
                  <Button size="sm" onClick={() => setF({ ...f, lines: f.lines.filter((_, i) => i !== n) })} aria-label={`Remove line ${n + 1}`}>
                    Remove line
                  </Button>
                )}
              </fieldset>
            ))}
            {f.lines.length < 100 && (
              <Button size="sm" onClick={() => setF({ ...f, lines: [...f.lines, LINE] })}>
                Add line
              </Button>
            )}
            <p className="small" aria-live="polite">
              {sum === null ? 'Enter every amount to see the total.' : `Lines: ${formatMoney(sum, currency)} of ${formatMoney(total, currency)}.`}
            </p>
            {errors.lines && (
              <p className="field__error" role="alert">
                {errors.lines}
              </p>
            )}
          </fieldset>
        )}
        <TextAreaField label="Note (optional)" hint="Printed on the invoice." rows={2} value={f.note} onChange={(e) => setF({ ...f, note: e.target.value })} error={errors.note} maxLength={500} />
        <div className="form-actions">
          <Button onClick={close} disabled={create.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={create.isPending}>
            {draft ? 'Issue invoice' : 'Create invoice'}
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

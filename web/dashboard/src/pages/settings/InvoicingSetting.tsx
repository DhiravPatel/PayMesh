import { useState } from 'react';
import type { FormEvent } from 'react';
import { tenant as tenantApi } from '../../api/endpoints';
import { describeError } from '../../api/errors';
import type { Address, InvoicingSettings } from '../../api/types';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { CheckboxField, TextAreaField, TextField } from '../../components/Field';
import { Callout, Section } from '../../components/Misc';
import { bpsToPercent, checkInvoicing, cleanAddress, percentToBps } from '../../lib/invoices';
import type { InvoicingField } from '../../lib/invoices';
import { useCan } from '../../lib/permissions';
import { useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { AddressFields } from '../invoices/parts';

/** The form's text, with rates as percentages. */
interface Form {
  automatic: boolean;
  legal_name: string;
  address: Address;
  tax_id: string;
  tax_name: string;
  rate: string;
  foreign_rate: string;
  code: string;
  prefix: string;
  credit_prefix: string;
  assume_home_state: boolean;
  email: boolean;
  note: string;
}

export function toForm(v?: InvoicingSettings | null, country = 'IN'): Form {
  return {
    automatic: v?.automatic ?? false,
    legal_name: v?.legal_name ?? '',
    address: v?.address ?? { country },
    tax_id: v?.tax_id ?? '',
    tax_name: v?.tax_name ?? '',
    rate: v?.tax_rate ? bpsToPercent(v.tax_rate) : v ? '0' : '',
    foreign_rate: v?.foreign_tax_rate != null ? bpsToPercent(v.foreign_tax_rate) : '',
    code: v?.code ?? '',
    prefix: v?.prefix ?? '',
    credit_prefix: v?.credit_prefix ?? '',
    assume_home_state: v?.assume_home_state ?? false,
    email: v?.email ?? false,
    note: v?.note ?? '',
  };
}

/** The setting as the server takes it, or the field that is wrong and why. */
export function fromForm(f: Form): { value?: InvoicingSettings; field?: InvoicingField | 'foreign_rate'; message?: string } {
  const rate = f.rate.trim() === '' ? 0 : percentToBps(f.rate);
  if (rate === null) return { field: 'tax_rate', message: 'Enter a percentage from 0 to 100, such as 18.' };
  const foreign = f.foreign_rate.trim() === '' ? null : percentToBps(f.foreign_rate);
  if (foreign === null && f.foreign_rate.trim() !== '') return { field: 'foreign_rate', message: 'Enter a percentage from 0 to 100, or leave it empty.' };
  const india = (f.address.country ?? '').toUpperCase() === 'IN';
  const v: InvoicingSettings = { legal_name: f.legal_name.trim(), address: cleanAddress(f.address) ?? {} };
  const put = (k: keyof InvoicingSettings, x: unknown) => {
    if (x !== '' && x !== false && x !== 0) (v as unknown as Record<string, unknown>)[k] = x;
  };
  put('automatic', f.automatic);
  put('tax_id', f.tax_id.trim().toUpperCase());
  put('tax_name', india ? '' : f.tax_name.trim());
  put('tax_rate', rate);
  if (foreign !== null) v.foreign_tax_rate = foreign;
  put('code', f.code.trim());
  put('prefix', f.prefix.trim().toUpperCase());
  put('credit_prefix', f.credit_prefix.trim().toUpperCase());
  put('assume_home_state', india && f.assume_home_state);
  put('email', f.email);
  put('note', f.note.trim());
  const problem = checkInvoicing(v);
  return problem ? problem : { value: v };
}

/** Account setting settings.invoicing: the seller's side of tax invoices. */
export function InvoicingSetting() {
  const q = useTenant();
  const canEdit = useCan('users:manage');
  const saved = (q.data?.settings?.invoicing ?? null) as InvoicingSettings | null;
  const [edit, setEdit] = useState<Form | null>(null);
  const [error, setError] = useState<{ field?: string; message?: string }>({});
  const [removing, setRemoving] = useState(false);
  const save = useApiMutation({
    fn: (value: InvoicingSettings, key) => tenantApi.update({ settings: { invoicing: value } }, key),
    invalidate: [['tenant']],
    silentError: true,
    successMessage: (_r, v) => (v ? 'Invoicing saved.' : 'Invoicing removed. Issued invoices stay as they are.'),
    onSuccess: () => setEdit(null),
  });
  if (!q.data) return null; // the account settings form above shows loading and errors
  const f = edit ?? toForm(saved, q.data.country || 'IN');
  const india = (f.address.country ?? '').toUpperCase() === 'IN';
  const set = <K extends keyof Form>(k: K, v: Form[K]) => {
    setEdit({ ...f, [k]: v });
    setError({});
  };
  const err = (field: string) => (error.field === field ? error.message : null);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const r = fromForm(f);
    setError(r.value ? {} : { field: r.field, message: r.message });
    if (r.value) save.mutate(r.value);
  };

  return (
    <Section title="Invoices" id="invoicing">
      <p>
        PayMesh can issue a tax invoice for each succeeded payment, and a credit note for each refund. Prices include tax: the tax is worked out
        from the amount the customer paid. Numbers run without gaps per financial year, such as INV-2627-00001, and a number is never used twice,
        so an issued document cannot be changed or deleted.
      </p>
      <Callout tone="warning">
        <strong>[Legal review]</strong> You are responsible for your tax registration, rates, codes and returns. PayMesh does the arithmetic and
        prints what you set here; check the result with your accountant before you use it for live payments.
      </Callout>
      {!saved && !edit && <p className="muted">Invoicing is off. No invoices can be made until you save these details.</p>}
      <form className="form" onSubmit={submit} noValidate aria-label="Invoicing">
        <fieldset disabled={!canEdit} className="fieldset fieldset--plain">
          <legend className="sr-only">Invoicing details</legend>
          <CheckboxField
            label="Make an invoice for every succeeded payment"
            hint="Otherwise make them one by one from the payment page."
            checked={f.automatic}
            onChange={(e) => set('automatic', e.target.checked)}
          />
          <TextField label="Legal name" value={f.legal_name} onChange={(e) => set('legal_name', e.target.value)} error={err('legal_name')} maxLength={200} required />
          <AddressFields
            legend="Registered address"
            value={f.address}
            onChange={(a) => set('address', a)}
            errors={{ address: err('address'), line1: err('line1'), country: err('country'), state: err('state') }}
          />
          <div className="grid-2">
            <TextField
              label={india ? 'GSTIN' : 'Tax number'}
              hint={india ? '15 characters. Without one you issue invoices without tax.' : 'Without one, no tax is charged.'}
              value={f.tax_id}
              onChange={(e) => set('tax_id', e.target.value.toUpperCase())}
              error={err('tax_id')}
              maxLength={30}
              spellCheck={false}
            />
            {!india && <TextField label="Name of the tax" placeholder="VAT" value={f.tax_name} onChange={(e) => set('tax_name', e.target.value)} maxLength={20} />}
            <TextField label="Tax rate (%)" hint={india ? 'The GST rate, such as 18. It is split into CGST and SGST in your own state.' : 'Such as 20.'} inputMode="decimal" value={f.rate} onChange={(e) => set('rate', e.target.value)} error={err('tax_rate')} />
            <TextField label="Rate for buyers abroad (%)" hint="Empty: the same rate. Export without tax: 0." inputMode="decimal" value={f.foreign_rate} onChange={(e) => set('foreign_rate', e.target.value)} error={err('foreign_rate')} />
            <TextField label={india ? 'HSN or SAC code' : 'Product code (optional)'} hint={india ? 'Of what you sell, 4 to 8 digits. Required with a GSTIN.' : undefined} inputMode={india ? 'numeric' : undefined} value={f.code} onChange={(e) => set('code', e.target.value)} error={err('code')} maxLength={20} />
          </div>
          <div className="grid-2">
            <TextField label="Invoice prefix" placeholder="INV" hint="1 to 3 capital letters or digits." value={f.prefix} onChange={(e) => set('prefix', e.target.value.toUpperCase())} error={err('prefix')} maxLength={3} />
            <TextField label="Credit note prefix" placeholder="CN" hint="Must differ from the invoice prefix." value={f.credit_prefix} onChange={(e) => set('credit_prefix', e.target.value.toUpperCase())} maxLength={3} />
          </div>
          {saved && <p className="muted small">A new prefix starts a new series. Numbers already issued are never reused.</p>}
          {india && (
            <CheckboxField
              label="Use my state when the customer’s is not known"
              hint="Otherwise such invoices wait as drafts until the customer or you add their state."
              checked={f.assume_home_state}
              onChange={(e) => set('assume_home_state', e.target.checked)}
            />
          )}
          <CheckboxField label="E-mail live invoices to customers" hint="Also asks for missing details of a draft." checked={f.email} onChange={(e) => set('email', e.target.checked)} />
          <TextAreaField label="Note on every invoice (optional)" rows={2} value={f.note} onChange={(e) => set('note', e.target.value)} error={err('text')} maxLength={500} />
          {canEdit && (
            <div className="form-actions">
              {saved?.automatic && (
                <Button variant="danger" onClick={() => setRemoving(true)}>
                  Stop automatic invoices
                </Button>
              )}
              {edit && <Button onClick={() => { setEdit(null); setError({}); }}>Discard changes</Button>}
              <Button type="submit" variant="primary" loading={save.isPending} disabled={!edit}>
                Save invoicing
              </Button>
            </div>
          )}
          {save.isError && (
            <p className="form-error" role="alert">
              {describeError(save.error)}
            </p>
          )}
        </fieldset>
        {!canEdit && <p className="muted small">Only owners and admins can change invoicing.</p>}
      </form>
      <ConfirmDialog
        open={removing}
        onClose={() => setRemoving(false)}
        title="Stop automatic invoices"
        confirmLabel="Stop automatic invoices"
        onConfirm={() => save.mutateAsync({ ...saved!, automatic: false })}
        effect={
          <p>
            New payments get no invoice unless you make one on the payment page. Refunds of invoiced payments still get their credit notes, and
            drafts can still be completed. Invoicing cannot be removed once set up: its numbers go on.
          </p>
        }
      />
    </Section>
  );
}

import type { Address, Invoice } from '../../api/types';
import { Badge } from '../../components/Badge';
import { SelectField, TextField } from '../../components/Field';
import { STATES, STATE_NAMES, stateCode } from '../../lib/invoices';

export function InvoiceStatusBadge({ status }: { status: string }) {
  return status === 'issued' ? <Badge tone="success">Issued</Badge> : <Badge tone="warning">Draft</Badge>;
}

export const kindLabel = (kind: string) => (kind === 'credit_note' ? 'Credit note' : 'Invoice');

/** "Tax invoice INV-2627-00001", or "Draft invoice". */
export function invoiceName(i: Pick<Invoice, 'kind' | 'status' | 'number' | 'title'>): string {
  if (i.status !== 'issued') return `Draft ${kindLabel(i.kind).toLowerCase()}`;
  return [i.title ?? kindLabel(i.kind), i.number].filter(Boolean).join(' ');
}

export type AddressErrors = Partial<Record<'line1' | 'country' | 'state' | 'address', string | null>>;

/** Postal address. In India (or with no country yet) the state is chosen from the GST list. */
export function AddressFields({
  legend,
  value,
  onChange,
  errors = {},
  disabled,
  countryHint,
}: {
  legend: string;
  value: Address;
  onChange: (a: Address) => void;
  errors?: AddressErrors;
  disabled?: boolean;
  countryHint?: string;
}) {
  const set = (key: keyof Address) => (e: { target: { value: string } }) => onChange({ ...value, [key]: e.target.value });
  const country = (value.country ?? '').trim().toUpperCase();
  const india = country === '' || country === 'IN';
  const code = stateCode(value.state ?? '');
  const state = code ? STATE_NAMES[code]! : (value.state ?? '');
  const options = STATES.map((s) => ({ value: s.name, label: s.name }));
  if (state && !code) options.unshift({ value: state, label: state }); // kept as typed elsewhere
  return (
    <fieldset className="fieldset" disabled={disabled}>
      <legend>{legend}</legend>
      {errors.address && (
        <p className="field__error" role="alert">
          {errors.address}
        </p>
      )}
      <div className="grid-2">
        <TextField label="Address line 1" value={value.line1 ?? ''} onChange={set('line1')} error={errors.line1} maxLength={200} autoComplete="off" />
        <TextField label="Address line 2" value={value.line2 ?? ''} onChange={set('line2')} maxLength={200} autoComplete="off" />
        <TextField label="City" value={value.city ?? ''} onChange={set('city')} maxLength={200} autoComplete="off" />
        <TextField label="Postal code" value={value.postal_code ?? ''} onChange={set('postal_code')} maxLength={16} autoComplete="off" />
        <TextField
          label="Country"
          hint={countryHint ?? 'Two letters, such as IN.'}
          value={value.country ?? ''}
          onChange={(e) => onChange({ ...value, country: e.target.value.toUpperCase() })}
          error={errors.country}
          maxLength={2}
          autoComplete="off"
        />
        {india ? (
          <SelectField label="State" value={state} onChange={set('state')} placeholder="Choose a state" options={options} error={errors.state} />
        ) : (
          <TextField label="State or region" value={value.state ?? ''} onChange={set('state')} error={errors.state} maxLength={200} autoComplete="off" />
        )}
      </div>
    </fieldset>
  );
}

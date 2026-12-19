import type { AdapterCredentialField, FeeScheduleRow } from '../../api/types';
import { Button } from '../../components/Button';
import { SelectField, TextField } from '../../components/Field';
import { minorToDecimalString, parseMajorToMinor } from '../../lib/money';

/** Credential inputs driven by the adapter manifest. Secret fields use password inputs. */
export function CredentialFields({
  fields,
  values,
  onChange,
  keepBlank = false,
}: {
  fields: AdapterCredentialField[];
  values: Record<string, string>;
  onChange: (v: Record<string, string>) => void;
  /** Nothing is required: a blank field keeps its value. */
  keepBlank?: boolean;
}) {
  return (
    <>
      {fields.map((f) => (
        <TextField
          key={f.name}
          label={f.label || f.name}
          type={f.secret ? 'password' : 'text'}
          autoComplete={f.secret ? 'new-password' : 'off'}
          spellCheck={false}
          required={!keepBlank && !f.optional}
          error={credentialProblem(f, values[f.name] ?? '')}
          hint={[f.help, f.secret ? 'Stored encrypted; never shown again.' : null, f.optional ? 'Optional.' : null].filter(Boolean).join(' ') || undefined}
          value={values[f.name] ?? ''}
          onChange={(e) => onChange({ ...values, [f.name]: e.target.value })}
          // Not while typing: a password may contain spaces.
          onBlur={(e) => e.target.value !== e.target.value.trim() && onChange({ ...values, [f.name]: e.target.value.trim() })}
        />
      ))}
    </>
  );
}

/** What is wrong with a value, as far as its beginning says. The server checks the rest. */
export function credentialProblem(f: AdapterCredentialField, typed: string): string | null {
  const value = typed.trim();
  const ps = f.prefixes ?? [];
  // While typing, a value that can still become right is not an error.
  if (!value || !ps.length || ps.some((p) => value.startsWith(p) || p.startsWith(value))) return null;
  return `Must begin with ${ps.join(' or ')} on this connection`;
}

export function missingCredentials(fields: AdapterCredentialField[], values: Record<string, string>): string[] {
  return fields.filter((f) => !f.optional && !(values[f.name] ?? '').trim()).map((f) => f.label || f.name);
}

/** Editable fee schedule rows: {method, network?, percent_bps, fixed (minor), tax_bps}. */
export interface FeeRowDraft {
  method: string;
  network: string;
  percent_bps: string;
  fixed: string; // major units text
  tax_bps: string;
}

export function feeRowToDraft(r: FeeScheduleRow, currency: string): FeeRowDraft {
  return {
    method: r.method,
    network: r.network ?? '',
    percent_bps: String(r.percent_bps),
    fixed: minorToDecimalString(r.fixed, currency),
    tax_bps: r.tax_bps !== undefined ? String(r.tax_bps) : '',
  };
}

export function draftToFeeRow(d: FeeRowDraft, currency: string): FeeScheduleRow | string {
  const pct = Number(d.percent_bps);
  if (!/^\d+$/.test(d.percent_bps.trim())) return `percent (bps) for ${d.method || 'row'} must be a whole number`;
  const fixed = d.fixed.trim() === '' ? 0 : parseMajorToMinor(d.fixed, currency);
  if (fixed === null) return `fixed fee for ${d.method || 'row'} must be an amount in ${currency}`;
  if (d.tax_bps.trim() !== '' && !/^\d+$/.test(d.tax_bps.trim())) return `tax (bps) for ${d.method || 'row'} must be a whole number`;
  if (!d.method) return 'every fee row needs a method';
  const row: FeeScheduleRow = { method: d.method, percent_bps: pct, fixed, currency };
  if (d.network.trim()) row.network = d.network.trim();
  if (d.tax_bps.trim() !== '') row.tax_bps = Number(d.tax_bps);
  return row;
}

export function FeeScheduleEditor({
  rows,
  onChange,
  methods,
  currency,
}: {
  rows: FeeRowDraft[];
  onChange: (rows: FeeRowDraft[]) => void;
  methods: string[];
  currency: string;
}) {
  const update = (i: number, patch: Partial<FeeRowDraft>) => onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  return (
    <fieldset className="fieldset">
      <legend>Fee schedule</legend>
      <p className="field__hint">
        Contract-specific fees used for “estimated fee” and lowest-cost routing. 100 bps = 1%. Fixed fee in {currency}. Estimated fee =
        floor(amount × percent_bps / 10000) + fixed, plus tax_bps of that fee.
      </p>
      {rows.length === 0 && <p className="muted">No fee rows. Cost estimates will be zero.</p>}
      {rows.map((r, i) => (
        <div className="fee-row" key={i} role="group" aria-label={`Fee row ${i + 1}`}>
          <SelectField
            label="Method"
            value={r.method}
            onChange={(e) => update(i, { method: e.target.value })}
            options={methods}
            placeholder="Select…"
          />
          <TextField label="Network (optional)" placeholder="visa" value={r.network} onChange={(e) => update(i, { network: e.target.value })} />
          <TextField label="Percent (bps)" inputMode="numeric" value={r.percent_bps} onChange={(e) => update(i, { percent_bps: e.target.value })} />
          <TextField label={`Fixed (${currency})`} inputMode="decimal" value={r.fixed} onChange={(e) => update(i, { fixed: e.target.value })} />
          <TextField label="Tax (bps)" inputMode="numeric" value={r.tax_bps} onChange={(e) => update(i, { tax_bps: e.target.value })} />
          <Button size="sm" variant="ghost" onClick={() => onChange(rows.filter((_, j) => j !== i))} aria-label={`Remove fee row ${i + 1}`}>
            Remove
          </Button>
        </div>
      ))}
      <Button size="sm" onClick={() => onChange([...rows, { method: methods[0] ?? '', network: '', percent_bps: '0', fixed: '0', tax_bps: '' }])}>
        Add fee row
      </Button>
    </fieldset>
  );
}

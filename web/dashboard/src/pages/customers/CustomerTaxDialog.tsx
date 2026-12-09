import { useState } from 'react';
import type { FormEvent } from 'react';
import { customers } from '../../api/endpoints';
import type { CustomerUpdate } from '../../api/endpoints';
import type { Address, Customer } from '../../api/types';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { TextField } from '../../components/Field';
import { addressProblem, cleanAddress, validGstin } from '../../lib/invoices';
import { useApiMutation } from '../../lib/useApiMutation';
import { AddressFields } from '../invoices/parts';

/**
 * Edits a customer's tax number and address, which invoices print. With unmasked data (full) the
 * fields start with the saved values and an empty field clears them; otherwise an empty field keeps them.
 */
export function CustomerTaxDialog({ open, onClose, customer, full }: { open: boolean; onClose: () => void; customer: Customer; full: boolean }) {
  // The parent gives it a new key each time it opens, so it starts from the saved values.
  const [f, setF] = useState(() => ({ taxId: full ? (customer.tax_id ?? '') : '', address: full ? (customer.address ?? {}) : ({} as Address) }));
  const [errors, setErrors] = useState<{ taxId?: string | null; address?: string | null }>({});
  const save = useApiMutation({
    fn: (body: CustomerUpdate, key) => customers.update(customer.id, body, key),
    invalidate: [['customers', 'detail', customer.id]],
    silentError: true,
    successMessage: 'Tax details saved.',
    onSuccess: onClose,
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const taxId = f.taxId.trim().toUpperCase();
    const address = cleanAddress(f.address);
    const country = address?.country ?? '';
    const err = {
      taxId: taxId.length > 30 ? 'At most 30 characters.' : taxId && (country === '' || country === 'IN') && !validGstin(taxId) ? 'This is not a valid GSTIN. For a tax number of another country, enter the country too.' : null,
      address: addressProblem(address),
    };
    setErrors(err);
    if (err.taxId || err.address) return;
    const body: CustomerUpdate = full ? { tax_id: taxId, address: address ?? {} } : { ...(taxId ? { tax_id: taxId } : {}), ...(address ? { address } : {}) };
    if (Object.keys(body).length) save.mutate(body);
    else onClose();
  };
  return (
    <Dialog open={open} onClose={onClose} title="Edit tax details" size="lg" busy={save.isPending} error={save.error}>
      <form className="form" onSubmit={submit} noValidate aria-label="Edit tax details">
        <p className="muted small">
          {full
            ? 'Invoices print these. Clear a field to remove it.'
            : 'Invoices print these. The saved values are masked, so the fields start empty: an empty field keeps what is saved, and a new address replaces the whole saved one.'}
        </p>
        <TextField
          label="GSTIN or tax number"
          hint="A valid GSTIN sets the place of supply of the customer’s invoices."
          value={f.taxId}
          onChange={(e) => setF({ ...f, taxId: e.target.value.toUpperCase() })}
          error={errors.taxId}
          maxLength={30}
          spellCheck={false}
          autoComplete="off"
        />
        <AddressFields legend="Billing address" value={f.address} onChange={(address) => setF({ ...f, address })} errors={{ address: errors.address }} countryHint="Two letters. Empty means India." />
        <div className="form-actions">
          <Button onClick={onClose} disabled={save.isPending}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" loading={save.isPending}>
            Save tax details
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

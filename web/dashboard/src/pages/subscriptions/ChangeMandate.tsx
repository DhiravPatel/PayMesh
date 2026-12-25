import { useState } from 'react';
import type { FormEvent } from 'react';
import { subscriptions } from '../../api/endpoints';
import type { Subscription } from '../../api/types';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { MANDATE_METHODS } from '../../lib/mandateMethods';
import { useApiMutation } from '../../lib/useApiMutation';

type How = 'new' | 'existing';

/** Moves a subscription to another mandate: a new one the customer approves, or one they already gave. */
export function ChangeMandate({ open, onClose, sub }: { open: boolean; onClose: () => void; sub: Subscription }) {
  const [how, setHow] = useState<How>('new');
  const [method, setMethod] = useState('');
  const [mandate, setMandate] = useState('');
  const methods = Object.entries(MANDATE_METHODS).filter(([, m]) => !m.currency || m.currency === sub.currency);
  const [methodId, choice] = methods.find(([id]) => id === method) ?? methods[0]!;
  const mandateId = mandate.trim();
  const mandateError = mandateId && !mandateId.startsWith('mdt_') ? 'A mandate ID starts with mdt_' : null;
  const change = useApiMutation({
    fn: (_: 'change', key) => subscriptions.changeMandate(sub.id, how === 'existing' ? { mandate_id: mandateId } : { method: choice.method }, key),
    invalidate: [['subscriptions'], ['mandates']],
    silentError: true,
    successMessage: (s) => (s.pending_mandate ? 'Waiting for the customer to approve the new mandate.' : 'The subscription uses the new mandate.'),
    onSuccess: () => {
      setMandate('');
      onClose();
    },
  });
  const ready = how === 'new' || (Boolean(mandateId) && !mandateError);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (ready) change.mutate('change');
  };
  return (
    <Dialog open={open} onClose={onClose} title="Change mandate" busy={change.isPending} error={change.error}>
      <form onSubmit={submit} className="form">
        <p className="muted">
          The subscription goes on debiting its current mandate until the new one is active, then debits the new one from the next payment on.
          {sub.pending_mandate && ' This replaces the change that is waiting for approval.'}
        </p>
        <SelectField
          label="New mandate"
          value={how}
          onChange={(e) => setHow(e.target.value as How)}
          options={[
            { value: 'new', label: 'Ask the customer to approve a new one' },
            { value: 'existing', label: 'Use a mandate the customer already gave' },
          ]}
        />
        {how === 'new' ? (
          <SelectField label="Method" value={methodId} onChange={(e) => setMethod(e.target.value)} options={methods.map(([value, m]) => ({ value, label: m.label }))} />
        ) : (
          <TextField label="Mandate ID" hint="A mandate of the same customer, e.g. mdt_01J…" value={mandate} onChange={(e) => setMandate(e.target.value)} error={mandateError} required autoFocus />
        )}
        {how === 'new' && <p className="muted">You get a link to send the customer. They have 7 days to approve. A mandate PayMesh made for this subscription is revoked once replaced.</p>}
        <div className="form-actions">
          <Button onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" loading={change.isPending} disabled={!ready}>
            Change mandate
          </Button>
        </div>
      </form>
    </Dialog>
  );
}

import { useEffect, useState } from 'react';
import type { FormEvent } from 'react';
import { tenant as tenantApi } from '../../api/endpoints';
import { describeError } from '../../api/errors';
import { Button } from '../../components/Button';
import { ConfirmDialog } from '../../components/Dialog';
import { SelectField, TextField } from '../../components/Field';
import { Section } from '../../components/Misc';
import { useCan } from '../../lib/permissions';
import { useTenant } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';

// The server's bounds (internal/tenant).
const MIN_DAYS = 30;
const MAX_DAYS = 3650;

function retentionOf(settings: Record<string, unknown> | undefined): number {
  const v = settings?.customer_retention_days;
  return typeof v === 'number' && v > 0 ? v : 0;
}

/**
 * Account setting settings.customer_retention_days (owner only: the tenant:dangerous
 * permission). Turning it on or shortening it erases customer data for good, so that is confirmed.
 */
export function CustomerRetentionSetting() {
  const q = useTenant();
  const canEdit = useCan('tenant:dangerous');
  const saved = retentionOf(q.data?.settings);
  const [on, setOn] = useState(saved > 0);
  const [days, setDays] = useState(String(saved || 730));
  const [invalid, setInvalid] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [confirming, setConfirming] = useState<number | null>(null);
  useEffect(() => {
    setOn(saved > 0);
    if (saved) setDays(String(saved));
  }, [saved]);

  const save = useApiMutation({
    fn: (d: number, key) => tenantApi.update({ settings: { customer_retention_days: d } }, key),
    invalidate: [['tenant']],
    silentError: true,
    successMessage: (_r, d) => (d ? `Inactive customers are deleted after ${d} days.` : 'Inactive customers are no longer deleted.'),
  });

  if (!q.data) return null; // the account settings form above shows loading and errors
  const value = on ? Number(days) : 0;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    if (on && (!/^\d+$/.test(days.trim()) || value < MIN_DAYS || value > MAX_DAYS)) {
      setInvalid(`Enter a whole number of days from ${MIN_DAYS} to ${MAX_DAYS}.`);
      return;
    }
    if (value && (!saved || value < saved)) {
      setConfirming(value);
      return;
    }
    try {
      await save.mutateAsync(value);
    } catch (err) {
      setError(describeError(err));
    }
  };

  return (
    <Section title="Customer data" id="tenant-customer-retention">
      <form className="form" onSubmit={submit} aria-label="Customer data retention" noValidate>
        <SelectField
          label="Delete inactive customers after"
          hint="Deleting erases the customer’s name, e-mail, phone and saved payment methods, in test and live mode. Contact details on payments without a customer are erased at the same age. Payments and refunds stay. Customers with an active mandate, an open dispute or a payment in progress are kept."
          value={on ? 'days' : 'off'}
          onChange={(e) => {
            setOn(e.target.value === 'days');
            setInvalid(null);
          }}
          options={[
            { value: 'off', label: 'Off (keep until deleted by hand)' },
            { value: 'days', label: 'A number of days' },
          ]}
          disabled={!canEdit}
        />
        {on && (
          <TextField
            label="Days without activity"
            type="number"
            inputMode="numeric"
            min={MIN_DAYS}
            max={MAX_DAYS}
            step={1}
            value={days}
            onChange={(e) => {
              setDays(e.target.value);
              setInvalid(null);
            }}
            error={invalid}
            required
            disabled={!canEdit}
          />
        )}
        {error && (
          <p className="form-error" role="alert">
            {error}
          </p>
        )}
        {canEdit ? (
          <div className="form-actions">
            <Button type="submit" variant="primary" loading={save.isPending} disabled={value === saved}>
              Save retention
            </Button>
          </div>
        ) : (
          <p className="muted small">Only owners can change how long customer data is kept.</p>
        )}
      </form>
      <ConfirmDialog
        open={confirming !== null}
        onClose={() => setConfirming(null)}
        title="Delete inactive customers"
        confirmLabel={saved ? 'Shorten period' : 'Turn on deletion'}
        onConfirm={() => save.mutateAsync(confirming!)}
        effect={
          <p>
            PayMesh will erase every customer without activity for <strong>{confirming} days</strong>, those already inactive that long included. The
            first deletions run 24 hours or more after you save, then every day. <strong>Erased customer data cannot be restored.</strong>
          </p>
        }
      />
    </Section>
  );
}

import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { qrCodes } from '../../api/endpoints';
import { describeError, isApiError } from '../../api/errors';
import type { QRCodeCreateRequest, QRCodeUsage } from '../../api/types';
import { Button } from '../../components/Button';
import { CheckboxField, SelectField, TextField } from '../../components/Field';
import { Callout, PageHeader, Section } from '../../components/Misc';
import { sentence } from '../../lib/format';
import { useLeaveWarning } from '../../lib/leave';
import { formatMoney, parseMajorToMinor } from '../../lib/money';
import { CURRENCIES } from '../../lib/queries';
import { useApiMutation } from '../../lib/useApiMutation';
import { MAX_DESCRIPTION, MAX_NAME, MAX_REFERENCE, QR_USAGES, emptyQR, fieldOf, readQR, useCanWriteQR, usageLabel } from './qrCode';
import type { FormField, QRDraft } from './qrCode';

const USAGE_HINTS: Record<QRCodeUsage, string> = {
  multiple_use: 'Takes any number of payments until you close it or it expires: a counter, a stall, a donation box.',
  single_use: 'Takes one payment of a fixed amount, then closes: one invoice, one delivery.',
};

/** /qr-codes/new */
export default function NewQRCode() {
  const canWrite = useCanWriteQR();
  return (
    <>
      <PageHeader breadcrumb={{ to: '/qr-codes', label: 'QR codes' }} title="Create QR code" />
      {canWrite ? <QRForm /> : <Callout>Your role cannot make QR codes in this mode.</Callout>}
    </>
  );
}

function QRForm() {
  const navigate = useNavigate();
  const form = useRef<HTMLFormElement>(null);
  const [d, setD] = useState<QRDraft>(emptyQR);
  const [tried, setTried] = useState(0); // problems are shown once it was submitted
  const dirty = JSON.stringify(d) !== JSON.stringify(emptyQR());
  useLeaveWarning(dirty);

  const create = useApiMutation({
    fn: (body: QRCodeCreateRequest, key) => qrCodes.create(body, key),
    invalidate: [['qr_codes']],
    silentError: true,
    successMessage: (c) => (c.status === 'failed' ? 'The provider refused the QR code.' : 'QR code created.'),
    onSuccess: (c) => navigate(`/qr-codes/${c.id}`),
  });

  const { body, errors: local } = readQR(d);
  const refused = isApiError(create.error) ? fieldOf(create.error.param) : null;
  const errors: Partial<Record<FormField, string>> = tried === 0 ? {} : { ...(refused ? { [refused]: sentence(create.error!.message) } : {}), ...local };
  const problems = Object.keys(errors).length;

  // A change answers the server's refusal.
  const update = (change: Partial<QRDraft>) => {
    setD((x) => ({ ...x, ...change }));
    if (create.isError) create.reset();
  };
  const text = (key: 'amount' | 'currency' | 'name' | 'description' | 'reference' | 'expires') => (e: { target: { value: string } }) => update({ [key]: e.target.value });

  const serverError = create.error;
  useEffect(() => {
    if (tried > 0) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [tried]);
  useEffect(() => {
    if (serverError) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [serverError]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (create.isPending) return; // the button is busy; the same request keeps its Idempotency-Key anyway
    setTried(tried + 1);
    if (Object.keys(local).length > 0) return;
    create.mutate(body);
  };

  const single = d.usage === 'single_use';
  const fixed = single || d.fixed;
  const amount = fixed && d.amount.trim() ? parseMajorToMinor(d.amount, d.currency) : null;

  return (
    <form ref={form} onSubmit={submit} noValidate aria-label="Create QR code">
      <Section title="Payments" id="qr-payments">
        <fieldset className="fieldset">
          <legend>Usage</legend>
          {QR_USAGES.map((u) => (
            <div key={u} className="field field--checkbox">
              <input
                id={`qr-usage-${u}`}
                type="radio"
                name="usage"
                value={u}
                checked={d.usage === u}
                onChange={() => update({ usage: u })}
                aria-describedby={`qr-usage-${u}-hint`}
              />
              <label htmlFor={`qr-usage-${u}`}>{usageLabel(u)}</label>
              <p id={`qr-usage-${u}-hint`} className="field__hint">
                {USAGE_HINTS[u]}
              </p>
            </div>
          ))}
          {errors.usage && (
            <p className="field__error" role="alert">
              {errors.usage}
            </p>
          )}
        </fieldset>
        <CheckboxField
          label="Fixed amount"
          hint={single ? 'A single-use code always has a fixed amount.' : 'Off: the customer types the amount in their UPI app.'}
          checked={fixed}
          disabled={single}
          onChange={(e) => update({ fixed: e.target.checked })}
        />
        <div className="grid-2">
          {fixed && (
            <TextField
              label="Amount"
              inputMode="decimal"
              value={d.amount}
              onChange={text('amount')}
              hint={amount ? formatMoney(amount, d.currency) : undefined}
              error={errors.amount}
              required
            />
          )}
          <SelectField label="Currency" value={d.currency} onChange={text('currency')} error={errors.currency} options={CURRENCIES} hint="UPI codes are in INR." />
        </div>
        {!fixed && errors.amount && (
          <p className="field__error" role="alert">
            {errors.amount}
          </p>
        )}
      </Section>

      <Section title="Details" id="qr-details">
        <TextField
          label="Name (optional)"
          hint={`Up to ${MAX_NAME} characters, shown on the code or in the customer’s app where the provider supports it.`}
          value={d.name}
          onChange={text('name')}
          error={errors.name}
          maxLength={MAX_NAME}
        />
        <TextField
          label="Description (optional)"
          hint="Your note, copied to each payment."
          value={d.description}
          onChange={text('description')}
          error={errors.description}
          maxLength={MAX_DESCRIPTION}
        />
        <TextField
          label="Reference (optional)"
          hint="Your own reference, such as a counter or invoice number. No two codes can have the same one."
          value={d.reference}
          onChange={text('reference')}
          error={errors.reference}
          maxLength={MAX_REFERENCE}
          spellCheck={false}
          autoComplete="off"
        />
        <TextField
          label="Expires (optional)"
          type="datetime-local"
          hint={
            single
              ? 'Empty: the code closes after 24 hours, or sooner where the provider allows less (Razorpay: 2 hours; at least 15 minutes).'
              : 'PayMesh closes the code then; printed copies stop working. Empty: it stays open until you close it.'
          }
          value={d.expires}
          onChange={text('expires')}
          error={errors.expires_at}
        />
      </Section>

      {create.isError && !refused && (
        <p className="form-error" role="alert">
          {describeError(create.error)}
          {isApiError(create.error) && create.error.requestId ? ` (request ${create.error.requestId})` : ''}
        </p>
      )}
      {problems > 0 && (
        <p className="form-error" role="alert">
          Not created. {problems === 1 ? 'One field has a problem' : `${problems} fields have a problem`}, marked above.
        </p>
      )}
      <div className="form-actions">
        <Link to="/qr-codes" className="btn btn--secondary">
          Cancel
        </Link>
        <Button type="submit" variant="primary" loading={create.isPending}>
          Create QR code
        </Button>
      </div>
    </form>
  );
}

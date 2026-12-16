import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate, useSearchParams } from 'react-router-dom';
import { virtualAccounts } from '../../api/endpoints';
import { describeError, isApiError } from '../../api/errors';
import type { VirtualAccountCreateRequest } from '../../api/types';
import { Button } from '../../components/Button';
import { CheckboxField, TextField } from '../../components/Field';
import { Callout, PageHeader, Section } from '../../components/Misc';
import { sentence } from '../../lib/format';
import { useLeaveWarning } from '../../lib/leave';
import { useApiMutation } from '../../lib/useApiMutation';
import { MAX_DESCRIPTION, MAX_NAME, MAX_REFERENCE, emptyVA, fieldOf, readVA, useCanWriteVA } from './virtualAccount';
import type { FormField, VADraft } from './virtualAccount';

/** /virtual-accounts/new, or /virtual-accounts/new?customer_id=cus_… from a customer's page. */
export default function NewVirtualAccount() {
  const canWrite = useCanWriteVA();
  const [params] = useSearchParams();
  const customer = params.get('customer_id') ?? '';
  return (
    <>
      <PageHeader breadcrumb={{ to: '/virtual-accounts', label: 'Virtual accounts' }} title="Open virtual account" />
      {canWrite ? <VAForm customer={customer} /> : <Callout>Your role cannot open virtual accounts in this mode.</Callout>}
    </>
  );
}

function VAForm({ customer }: { customer: string }) {
  const navigate = useNavigate();
  const form = useRef<HTMLFormElement>(null);
  const [start] = useState(() => emptyVA(customer));
  const [d, setD] = useState<VADraft>(start);
  const [tried, setTried] = useState(0); // problems are shown once it was submitted
  const dirty = JSON.stringify(d) !== JSON.stringify(start);
  useLeaveWarning(dirty);

  const create = useApiMutation({
    fn: (body: VirtualAccountCreateRequest, key) => virtualAccounts.create(body, key),
    invalidate: [['virtual_accounts']],
    silentError: true,
    successMessage: (a) => (a.status === 'failed' ? 'The provider refused the virtual account.' : 'Virtual account opened.'),
    onSuccess: (a) => navigate(`/virtual-accounts/${a.id}`),
  });

  const { body, errors: local } = readVA(d);
  const refused = isApiError(create.error) ? fieldOf(create.error.param) : null;
  const errors: Partial<Record<FormField, string>> = tried === 0 ? {} : { ...(refused ? { [refused]: sentence(create.error!.message) } : {}), ...local };
  const problems = Object.keys(errors).length;

  // A change answers the server's refusal.
  const update = (change: Partial<VADraft>) => {
    setD((x) => ({ ...x, ...change }));
    if (create.isError) create.reset();
  };
  const text = (key: 'customer' | 'name' | 'description' | 'reference' | 'expires') => (e: { target: { value: string } }) => update({ [key]: e.target.value });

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

  return (
    <form ref={form} onSubmit={submit} noValidate aria-label="Open virtual account">
      <Section title="How customers pay" id="va-receivers">
        <fieldset className="fieldset" aria-describedby={errors.receivers ? 'va-receivers-error' : undefined}>
          <legend>Receivers</legend>
          <CheckboxField
            label="Bank account"
            hint="An account number with IFSC. Customers send NEFT, RTGS or IMPS transfers from their bank."
            checked={d.bank}
            onChange={(e) => update({ bank: e.target.checked })}
            aria-invalid={errors.receivers ? true : undefined}
          />
          <CheckboxField
            label="UPI ID"
            hint="Customers pay it from any UPI app."
            checked={d.upi}
            onChange={(e) => update({ upi: e.target.checked })}
            aria-invalid={errors.receivers ? true : undefined}
          />
          {errors.receivers && (
            <p id="va-receivers-error" className="field__error" role="alert">
              {errors.receivers}
            </p>
          )}
        </fieldset>
        <p className="muted small">Accounts are in INR. Customers may pay any amount, in parts or at once: match the credits to what they owe on your side.</p>
      </Section>

      <Section title="Details" id="va-details">
        <TextField
          label="Customer ID (optional)"
          hint="From the Customers page, e.g. cus_01J…. Credits to the account are that customer’s payments."
          value={d.customer}
          onChange={text('customer')}
          error={errors.customer_id}
          spellCheck={false}
          autoComplete="off"
        />
        <TextField
          label="Name (optional)"
          hint={`Up to ${MAX_NAME} characters, your label for the account.`}
          value={d.name}
          onChange={text('name')}
          error={errors.name}
          maxLength={MAX_NAME}
        />
        <TextField
          label="Description (optional)"
          hint="Your note, copied to each credit."
          value={d.description}
          onChange={text('description')}
          error={errors.description}
          maxLength={MAX_DESCRIPTION}
        />
        <TextField
          label="Reference (optional)"
          hint="Your own reference, such as a customer or contract number. No two accounts can have the same one."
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
          hint="The account closes then and later transfers go back to the payer. Razorpay needs at least 15 minutes. Empty: it stays open until you close it; Razorpay closes an account unused for 90 days."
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
          Not opened. {problems === 1 ? 'One field has a problem' : `${problems} fields have a problem`}, marked above.
        </p>
      )}
      <div className="form-actions">
        <Link to="/virtual-accounts" className="btn btn--secondary">
          Cancel
        </Link>
        <Button type="submit" variant="primary" loading={create.isPending}>
          Open virtual account
        </Button>
      </div>
    </form>
  );
}

import { useEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { transferRecipients } from '../../api/endpoints';
import { describeError, isApiError } from '../../api/errors';
import type { TransferRecipientCreateRequest } from '../../api/types';
import { Button } from '../../components/Button';
import { SelectField, TextField } from '../../components/Field';
import { Callout, PageHeader, Section } from '../../components/Misc';
import { sentence } from '../../lib/format';
import { useLeaveWarning } from '../../lib/leave';
import { useConnections } from '../../lib/queries';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { MAX_NAME, MAX_REFERENCE, emptyRecipient, readRecipient, recipientFieldOf, useCanManageRecipients } from './transfer';
import type { RecipientDraft, RecipientField } from './transfer';

export default function NewRecipient() {
  const canManage = useCanManageRecipients();
  return (
    <>
      <PageHeader breadcrumb={{ to: '/transfers/recipients', label: 'Recipients' }} title="Add recipient" />
      {canManage ? <RecipientForm /> : <Callout>Your role cannot add recipients in this mode: it needs permission to manage connections.</Callout>}
    </>
  );
}

function RecipientForm() {
  const navigate = useNavigate();
  const { environment } = useSession();
  const conns = useConnections();
  const form = useRef<HTMLFormElement>(null);
  const [start] = useState(emptyRecipient);
  const [d, setD] = useState<RecipientDraft>(start);
  const [tried, setTried] = useState(0);
  useLeaveWarning(JSON.stringify(d) !== JSON.stringify(start));

  const create = useApiMutation({
    fn: (body: TransferRecipientCreateRequest, key) => transferRecipients.create(body, key),
    invalidate: [['transfer_recipients']],
    silentError: true,
    successMessage: 'Recipient added.',
    onSuccess: (r) => navigate(`/transfers/recipients/${r.id}`),
  });

  const { body, errors: local } = readRecipient(d);
  const refused = isApiError(create.error) ? recipientFieldOf(create.error.param) : null;
  const errors: Partial<Record<RecipientField, string>> = tried === 0 ? {} : { ...(refused ? { [refused]: sentence(create.error!.message) } : {}), ...local };
  const problems = Object.keys(errors).length;

  const update = (change: Partial<RecipientDraft>) => {
    setD((x) => ({ ...x, ...change }));
    if (create.isError) create.reset();
  };

  const serverError = create.error;
  useEffect(() => {
    if (tried > 0) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [tried]);
  useEffect(() => {
    if (serverError) form.current?.querySelector<HTMLElement>('[aria-invalid="true"]')?.focus();
  }, [serverError]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (create.isPending) return;
    setTried(tried + 1);
    if (Object.keys(local).length > 0) return;
    create.mutate(body);
  };

  return (
    <form ref={form} onSubmit={submit} noValidate aria-label="Add recipient">
      <Section title="Account at the provider" id="rcp-account">
        <p className="muted small">
          Open and verify the account at the provider first (Razorpay: a Route linked account; Cashfree: an Easy Split vendor; each with the seller’s KYC). PayMesh keeps only its ID and your
          label. In the sandbox any ID works: one starting with acc_fail fails its transfers.
        </p>
        <TextField
          label="Provider account ID"
          hint="Razorpay’s linked account ID (such as acc_GRWKk7qQsLnDjX) or Cashfree’s vendor ID."
          value={d.providerAccountId}
          onChange={(e) => update({ providerAccountId: e.target.value })}
          error={errors.provider_account_id}
          maxLength={64}
          spellCheck={false}
          autoComplete="off"
          required
        />
        <SelectField
          label="Connection (optional)"
          hint="The connection the account belongs to. Only payments captured at this connection can be transferred to it."
          value={d.connection}
          onChange={(e) => update({ connection: e.target.value })}
          error={errors.connection_id}
          placeholder="The first active connection that makes transfers"
          options={conns.options}
        />
      </Section>
      <Section title="Your label" id="rcp-label">
        <TextField
          label="Name"
          hint={`Up to ${MAX_NAME} characters, such as the seller’s name.`}
          value={d.name}
          onChange={(e) => update({ name: e.target.value })}
          error={errors.name}
          maxLength={MAX_NAME}
          required
        />
        <TextField
          label="Reference (optional)"
          hint="Your own ID for the seller or partner. No two recipients can have the same one."
          value={d.reference}
          onChange={(e) => update({ reference: e.target.value })}
          error={errors.reference}
          maxLength={MAX_REFERENCE}
          spellCheck={false}
          autoComplete="off"
        />
      </Section>
      {environment === 'live' && (
        <p className="muted small">A recipient is a destination for money: in live mode you confirm your password to add it.</p>
      )}
      {create.isError && !refused && (
        <p className="form-error" role="alert">
          {describeError(create.error)}
          {isApiError(create.error) && create.error.requestId ? ` (request ${create.error.requestId})` : ''}
        </p>
      )}
      {problems > 0 && (
        <p className="form-error" role="alert">
          Not added. {problems === 1 ? 'One field has a problem' : `${problems} fields have a problem`}, marked above.
        </p>
      )}
      <div className="form-actions">
        <Link to="/transfers/recipients" className="btn btn--secondary">
          Cancel
        </Link>
        <Button type="submit" variant="primary" loading={create.isPending}>
          Add recipient
        </Button>
      </div>
    </form>
  );
}

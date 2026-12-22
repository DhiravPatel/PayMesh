import { useId, useState } from 'react';
import type { FormEvent } from 'react';
import { customerPortal } from '../../api/endpoints';
import type { CustomerPortalInput } from '../../api/endpoints';
import type { CustomerPortalSession } from '../../api/types';
import { Button } from '../../components/Button';
import { Dialog } from '../../components/Dialog';
import { TextField } from '../../components/Field';
import { Callout, CopyButton } from '../../components/Misc';
import { formatDateTime } from '../../lib/format';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';

export const PORTAL_DURATIONS = [
  { value: 3600, label: '1 hour' },
  { value: 86400, label: '24 hours' },
] as const;

/** What the API accepts as return_url: https, or http on this computer in test mode. */
export function returnUrlProblem(raw: string, environment: string): string | null {
  if (raw === '') return null;
  let u: URL;
  try {
    u = new URL(raw);
  } catch {
    return 'Enter a full address, starting with https://';
  }
  if (u.protocol === 'https:') return null;
  const local = ['localhost', '127.0.0.1', '[::1]'].includes(u.hostname);
  if (u.protocol === 'http:' && local && environment === 'test') return null;
  return 'Use an https address.';
}

/**
 * Opens the customer portal for one customer: a link where they see their subscriptions, payments
 * and invoices, and remove saved payment methods. The link holds a secret the server does not keep,
 * so it is shown only here, once. The parent gives the dialog a new key each time it opens.
 */
export function CustomerPortalDialog({ open, onClose, customerId }: { open: boolean; onClose: () => void; customerId: string }) {
  const { environment } = useSession();
  const name = useId();
  const [ttl, setTtl] = useState<number>(PORTAL_DURATIONS[0].value);
  const [returnUrl, setReturnUrl] = useState('');
  const [allowDetails, setAllowDetails] = useState(false);
  const [urlError, setUrlError] = useState<string | null>(null);
  const [session, setSession] = useState<CustomerPortalSession | null>(null);
  const [expired, setExpired] = useState<CustomerPortalSession | null>(null);
  const create = useApiMutation({
    fn: (body: CustomerPortalInput, key) => customerPortal.create(body, key),
    silentError: true,
    invalidate: [['customers', 'portal-links', customerId]],
    onSuccess: (s) => setSession(s),
  });
  const expire = useApiMutation({
    fn: (id: string, key) => customerPortal.expire(id, key),
    silentError: true,
    successMessage: 'Portal link expired.',
    invalidate: [['customers', 'portal-links', customerId]],
    onSuccess: (s) => setExpired(s),
  });
  const busy = create.isPending || expire.isPending;

  const submit = (e: FormEvent) => {
    e.preventDefault();
    const url = returnUrl.trim();
    const problem = returnUrlProblem(url, environment);
    setUrlError(problem);
    if (problem) return;
    create.mutate({ customer: customerId, expires_in: ttl, ...(url ? { return_url: url } : {}), ...(allowDetails ? { allow_details_update: true } : {}) });
  };

  return (
    <Dialog open={open} onClose={onClose} title="Open customer portal" busy={busy} error={session ? expire.error : create.error}>
      {!session ? (
        <form className="form" onSubmit={submit} noValidate aria-label="Open customer portal">
          <p className="muted small">
            A link for this customer to see their subscriptions, payments and invoices, and to remove saved payment methods. Anyone with the link
            can open it until it expires.
          </p>
          <fieldset className="fieldset">
            <legend>The link works for</legend>
            {PORTAL_DURATIONS.map((d) => (
              <div key={d.value} className="field field--checkbox">
                <input id={`${name}-${d.value}`} type="radio" name={name} value={d.value} checked={ttl === d.value} onChange={() => setTtl(d.value)} />
                <label htmlFor={`${name}-${d.value}`}>{d.label}</label>
              </div>
            ))}
          </fieldset>
          <div className="field field--checkbox">
            <input id={`${name}-details`} type="checkbox" checked={allowDetails} onChange={(e) => setAllowDetails(e.target.checked)} />
            <label htmlFor={`${name}-details`}>Let the customer update their contact details, tax number and billing address</label>
          </div>
          <p className="muted small">
            Their changes are saved to this customer straight away and recorded in the audit log, and a customer.updated event is sent to your
            webhooks.
          </p>
          <TextField
            label="Return URL (optional)"
            hint="Where the portal’s Return button leads, e.g. the account page of your app. Must be https."
            type="url"
            inputMode="url"
            value={returnUrl}
            onChange={(e) => setReturnUrl(e.target.value)}
            error={urlError}
            maxLength={2048}
            spellCheck={false}
            autoComplete="off"
          />
          <div className="form-actions">
            <Button onClick={onClose} disabled={create.isPending}>
              Cancel
            </Button>
            <Button type="submit" variant="primary" loading={create.isPending}>
              Create link
            </Button>
          </div>
        </form>
      ) : expired ? (
        <div className="form">
          <p>The link no longer works{expired.revoked_at ? ` (expired ${formatDateTime(expired.revoked_at)})` : ''}. Create a new one when the customer needs it again.</p>
          <div className="form-actions">
            <Button variant="primary" onClick={onClose}>
              Done
            </Button>
          </div>
        </div>
      ) : (
        <div className="form">
          <Callout>
            This link is shown <strong>only once</strong>: copy it now. It works until <strong>{formatDateTime(session.expires_at)}</strong>.
          </Callout>
          {session.url && (
            <div className="secret-box">
              <span className="mono break" data-testid="portal-url">
                {session.url}
              </span>
              <CopyButton value={session.url} label="Copy link" />
              <a className="btn btn--secondary btn--sm" href={session.url} target="_blank" rel="noopener noreferrer">
                Open<span className="sr-only"> the customer portal (new tab)</span>
              </a>
            </div>
          )}
          <div className="form-actions">
            <Button onClick={() => expire.mutate(session.id)} loading={expire.isPending}>
              Expire link
            </Button>
            <Button variant="primary" onClick={onClose} disabled={expire.isPending}>
              Done
            </Button>
          </div>
        </div>
      )}
    </Dialog>
  );
}

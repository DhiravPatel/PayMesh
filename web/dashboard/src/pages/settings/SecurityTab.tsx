import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { auth } from '../../api/endpoints';
import type { MfaSetupResponse, MfaStatus, SecurityKey } from '../../api/types';
import { Badge } from '../../components/Badge';
import { Button } from '../../components/Button';
import { ConfirmDialog, Dialog } from '../../components/Dialog';
import { PasswordField } from '../../components/PasswordField';
import { Callout, Section } from '../../components/Misc';
import { EmptyState, ErrorState, Loading } from '../../components/States';
import { Table } from '../../components/Table';
import { useToast } from '../../components/Toasts';
import { AddSecurityKeyForm, RecoveryCodesDialog, TotpEnableForm } from '../../components/TwoStep';
import { formatDate, formatDateTime } from '../../lib/format';
import { useSession } from '../../lib/session';
import { useApiMutation } from '../../lib/useApiMutation';
import { webauthnSupported } from '../../lib/webauthn';

const MFA_KEY = ['auth-mfa'] as const;

function ChangePassword() {
  const [pw, setPw] = useState({ current: '', next: '', confirm: '' });
  const change = useApiMutation({
    fn: (b: { current_password: string; new_password: string }) => auth.changePassword(b),
    successMessage: 'Password changed.',
    onSuccess: () => setPw({ current: '', next: '', confirm: '' }),
  });
  const pwChars = [...pw.next].length;
  const pwError = pw.next && pwChars < 12 ? 'Use at least 12 characters' : pwChars > 128 ? 'Use at most 128 characters' : pw.confirm && pw.confirm !== pw.next ? 'Passwords do not match' : null;
  return (
    <Section title="Change password" id="sec-pw">
      <form className="form" onSubmit={(e) => { e.preventDefault(); if (!pwError) change.mutate({ current_password: pw.current, new_password: pw.next }); }}>
        <PasswordField label="Current password" autoComplete="current-password" value={pw.current} onChange={(e) => setPw({ ...pw, current: e.target.value })} required />
        <PasswordField label="New password" autoComplete="new-password" meter value={pw.next} onChange={(e) => setPw({ ...pw, next: e.target.value })} required minLength={12} />
        <PasswordField label="Confirm new password" autoComplete="new-password" value={pw.confirm} onChange={(e) => setPw({ ...pw, confirm: e.target.value })} required error={pwError} />
        <div className="form-actions">
          <Button type="submit" variant="primary" loading={change.isPending} disabled={Boolean(pwError) || !pw.current || !pw.next}>
            Change password
          </Button>
        </div>
      </form>
    </Section>
  );
}

function methodsText(s: MfaStatus): string {
  const keys = s.security_keys.length;
  const app = s.totp_enabled ? 'your authenticator app' : null;
  const key = keys ? (keys === 1 ? 'your security key' : `one of your ${keys} security keys`) : null;
  return [app, key].filter(Boolean).join(' or ');
}

/**
 * Two-step verification: the authenticator app, security keys and recovery codes. Turning a
 * factor off, adding or removing a key and generating codes need recent re-authentication: the
 * API client opens the re-authentication dialog (password, then second factor) and retries.
 */
function TwoStepVerification() {
  const { user, role, tenantRequireMfa, refresh } = useSession();
  const qc = useQueryClient();
  const toast = useToast();
  const q = useQuery({ queryKey: MFA_KEY, queryFn: auth.mfaStatus });
  const [setup, setSetup] = useState<MfaSetupResponse | null>(null);
  const [turningOff, setTurningOff] = useState(false);
  const [addingKey, setAddingKey] = useState(false);
  const [addingPasskey, setAddingPasskey] = useState(false);
  const [removing, setRemoving] = useState<SecurityKey | null>(null);
  const [regenerating, setRegenerating] = useState(false);
  const [codes, setCodes] = useState<string[] | null>(null);

  // After any factor change: reload the status and the session (mfa_enabled, the 2FA gate).
  const changed = () => {
    void qc.invalidateQueries({ queryKey: MFA_KEY });
    void refresh();
  };

  const startSetup = useApiMutation({ fn: () => auth.mfaSetup(), onSuccess: (r) => setSetup(r) });
  const disable = useApiMutation({ fn: () => auth.mfaDisable(), silentError: true, successMessage: 'Authenticator app turned off.', onSuccess: changed });
  const removeKey = useApiMutation({ fn: (id: string) => auth.deleteSecurityKey(id), silentError: true, successMessage: 'Security key removed.', onSuccess: changed });
  const regenerate = useApiMutation({
    fn: () => auth.regenerateRecoveryCodes(),
    silentError: true,
    onSuccess: (r) => {
      setCodes(r.recovery_codes);
      changed();
    },
  });

  const s = q.data;
  if (!s) {
    return (
      <div className="grid-2">
        <ChangePassword />
        <Section title="Two-step verification" id="sec-mfa">
          {q.isError ? <ErrorState error={q.error} onRetry={() => void q.refetch()} /> : <Loading />}
        </Section>
      </div>
    );
  }
  const on = s.totp_enabled || s.security_keys.length > 0;
  const factors = (s.totp_enabled ? 1 : 0) + s.security_keys.length;
  const required = tenantRequireMfa === 'all' || (tenantRequireMfa === 'admins' && (role === 'owner' || role === 'admin'));
  const keysUsable = s.webauthn_available && webauthnSupported();

  const enabled = (newCodes: string[] | null, message: string) => {
    toast.success(message);
    if (newCodes?.length) setCodes(newCodes);
    changed();
  };

  const lastFactorNote = factors === 1 && <p>It is your only second factor: two-step verification will be off and your recovery codes stop working.</p>;

  return (
    <>
      <div className="grid-2">
        <ChangePassword />
        <Section title="Two-step verification" id="sec-mfa">
          <p>
            {on ? (
              <>
                <Badge tone="success">On</Badge> You confirm each sign-in with {methodsText(s)}, or a recovery code.
              </>
            ) : (
              <>
                <Badge tone="warning">Off</Badge> Only your password protects your account. Add a second step: an authenticator app or a security key.
              </>
            )}
          </p>
          {required && <p className="muted small">This account requires two-step verification for {tenantRequireMfa === 'all' ? 'everyone' : 'owners and admins'}.</p>}
          <h3 className="subhead">Authenticator app</h3>
          {setup ? (
            <>
              {s.totp_enabled && <p>Your current app keeps working until you enter a code from the new one. Remove the old PayMesh entry afterwards.</p>}
              <TotpEnableForm
                setup={setup}
                onCancel={() => setSetup(null)}
                onEnabled={(c) => {
                  setSetup(null);
                  enabled(c, s.totp_enabled ? 'Authenticator app replaced.' : 'Authenticator app turned on.');
                }}
              />
            </>
          ) : s.totp_enabled ? (
            <div className="row-between">
              <span>
                <Badge tone="success">Turned on</Badge> Enter a 6-digit code at each sign-in.
              </span>
              <span className="btn-group">
                <Button size="sm" onClick={() => startSetup.mutate()} loading={startSetup.isPending}>
                  Replace app
                </Button>
                <Button size="sm" variant="danger" onClick={() => setTurningOff(true)}>
                  Turn off
                </Button>
              </span>
            </div>
          ) : (
            <div className="row-between">
              <span className="muted">Get 6-digit codes from an app such as 1Password or Google Authenticator.</span>
              <Button variant={on ? 'secondary' : 'primary'} onClick={() => startSetup.mutate()} loading={startSetup.isPending}>
                Set up authenticator app
              </Button>
            </div>
          )}
        </Section>
      </div>

      <Section
        title="Security keys"
        id="sec-keys"
        actions={
          keysUsable && (
            <span className="btn-group">
              <Button variant={on ? 'secondary' : 'primary'} size="sm" onClick={() => setAddingKey(true)}>
                Add security key
              </Button>
              <Button size="sm" onClick={() => setAddingPasskey(true)}>
                Add a passkey
              </Button>
            </span>
          )
        }
      >
        <p className="muted">A hardware key, or a passkey stored on your phone, computer or password manager.</p>
        <p className="muted small">A passkey signs you in without a password, and also works as the second step after your password.</p>
        {!keysUsable && (
          <Callout tone="info">
            {s.webauthn_available
              ? 'This browser cannot use security keys. Use a current version of Chrome, Edge, Firefox or Safari.'
              : 'Security keys are not available on this server: its public address must be a domain name, not an IP address.'}
          </Callout>
        )}
        {s.security_keys.length === 0 ? (
          <EmptyState title="No security keys">Add one to sign in without typing a code.</EmptyState>
        ) : (
          <Table
            caption="Security keys"
            captionHidden
            rows={s.security_keys}
            rowKey={(k) => k.id}
            columns={[
              {
                header: 'Name',
                cell: (k) => (
                  <>
                    {k.name}
                    {k.passkey && (
                      <>
                        {' '}
                        <Badge tone="info" title="Signs you in without a password, and works as the second step">
                          Passkey
                        </Badge>
                      </>
                    )}
                    {k.backed_up && (
                      <>
                        {' '}
                        <Badge tone="neutral" title="Backed up by your passkey provider, such as iCloud Keychain or Google Password Manager">
                          Synced
                        </Badge>
                      </>
                    )}
                  </>
                ),
              },
              { header: 'Added', cell: (k) => formatDate(k.created_at) },
              { header: 'Last used', cell: (k) => (k.last_used_at ? formatDateTime(k.last_used_at) : <span className="muted">Never</span>) },
              {
                header: <span className="sr-only">Actions</span>,
                cell: (k) => (
                  <Button size="sm" variant="danger" onClick={() => setRemoving(k)} aria-label={`Remove security key ${k.name}`}>
                    Remove
                  </Button>
                ),
              },
            ]}
          />
        )}
      </Section>

      <Section title="Recovery codes" id="sec-codes">
        {on ? (
          <>
            <p>
              Use a recovery code to sign in if you lose your authenticator app or security key. Each code works once.
            </p>
            <div className="row-between">
              <span data-testid="codes-remaining">
                {s.recovery_codes_remaining === 0 ? (
                  <Badge tone="danger">No recovery codes left</Badge>
                ) : s.recovery_codes_remaining <= 2 ? (
                  <Badge tone="warning">Only {s.recovery_codes_remaining} left</Badge>
                ) : (
                  <>{s.recovery_codes_remaining} unused codes</>
                )}
              </span>
              <Button size="sm" onClick={() => setRegenerating(true)}>
                Generate new codes
              </Button>
            </div>
          </>
        ) : (
          <p className="muted">You get recovery codes when you turn on two-step verification.</p>
        )}
      </Section>

      <Dialog open={addingKey} onClose={() => setAddingKey(false)} title="Add a security key" size="sm">
        <AddSecurityKeyForm
          onCancel={() => setAddingKey(false)}
          onAdded={(r) => {
            setAddingKey(false);
            enabled(r.recovery_codes ?? null, `Security key ${r.security_key.name} added.`);
          }}
        />
      </Dialog>
      <Dialog open={addingPasskey} onClose={() => setAddingPasskey(false)} title="Add a passkey" size="sm">
        <AddSecurityKeyForm
          passkey
          onCancel={() => setAddingPasskey(false)}
          onAdded={(r) => {
            setAddingPasskey(false);
            enabled(r.recovery_codes ?? null, `Passkey ${r.security_key.name} added.`);
          }}
        />
      </Dialog>
      <ConfirmDialog
        open={turningOff}
        onClose={() => setTurningOff(false)}
        title="Turn off authenticator app"
        confirmLabel="Turn off"
        onConfirm={() => disable.mutateAsync()}
        effect={
          <>
            <p>Codes from your authenticator app stop working. Remove the PayMesh entry from the app afterwards.</p>
            {lastFactorNote}
          </>
        }
      />
      <ConfirmDialog
        open={removing !== null}
        onClose={() => setRemoving(null)}
        title="Remove security key"
        confirmLabel="Remove security key"
        onConfirm={() => removeKey.mutateAsync(removing!.id)}
        effect={
          <>
            <p>
              <strong>{removing?.name}</strong> can no longer be used to sign in.
            </p>
            {lastFactorNote}
          </>
        }
      />
      <ConfirmDialog
        open={regenerating}
        onClose={() => setRegenerating(false)}
        title="Generate new recovery codes"
        tone="primary"
        confirmLabel="Generate new codes"
        onConfirm={() => regenerate.mutateAsync()}
        effect={<p>Your current recovery codes stop working immediately. You get 10 new codes, shown once.</p>}
      />
      <RecoveryCodesDialog codes={codes} email={user?.email} onClose={() => setCodes(null)} />
    </>
  );
}

/** Settings → Security: password, two-step verification (and, below it, the active sessions). */
export function SecurityTab() {
  return <TwoStepVerification />;
}

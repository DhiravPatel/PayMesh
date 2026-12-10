import { useEffect, useId, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { auth } from '../api/endpoints';
import { describeError, isApiError } from '../api/errors';
import type { MfaSetupResponse, WebAuthnRegisterResponse } from '../api/types';
import { downloadText, recoveryCodesText } from '../lib/recoveryCodes';
import { createCredential, WebAuthnError } from '../lib/webauthn';
import { Button } from './Button';
import { Dialog } from './Dialog';
import { TextField } from './Field';
import { Callout, CopyButton, Mono } from './Misc';

/**
 * Building blocks of two-step verification shared by Settings → Security and the "Set up
 * two-step verification" gate: turning on the authenticator app, adding a security key and
 * showing new recovery codes once.
 */

/** Second half of the authenticator app setup: the key from POST /v1/auth/mfa/setup, then a code. */
export function TotpEnableForm({
  setup,
  onEnabled,
  onCancel,
  cancelLabel = 'Cancel',
}: {
  setup: MfaSetupResponse;
  /** Called with the recovery codes when this enrolment created the account's first ones. */
  onEnabled: (recoveryCodes: string[] | null) => void;
  onCancel?: () => void;
  cancelLabel?: string;
}) {
  const [code, setCode] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!/^\d{6}$/.test(code)) {
      setError('Enter the 6-digit code from your authenticator app.');
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const r = await auth.mfaEnable(code);
      onEnabled(r?.recovery_codes?.length ? r.recovery_codes : null);
    } catch (err) {
      setError(
        isApiError(err) && err.param === 'totp_code'
          ? 'That code did not work. Check that the app shows the PayMesh entry you just added, and enter its current code.'
          : describeError(err),
      );
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="form" onSubmit={submit} noValidate>
      <ol className="steps">
        <li>
          In your authenticator app, add an account with this setup key (or{' '}
          <a href={setup.otpauth_url}>open it in the app</a> on this device).
        </li>
        <li>Enter the 6-digit code the app shows for PayMesh.</li>
      </ol>
      <div className="secret-box">
        <Mono>{setup.secret}</Mono>
        <CopyButton value={setup.secret} label="Copy setup key" />
      </div>
      <details>
        <summary>Show the otpauth link</summary>
        <p className="mono break small">{setup.otpauth_url}</p>
      </details>
      <TextField
        label="Authenticator code"
        inputMode="numeric"
        autoComplete="one-time-code"
        maxLength={6}
        pattern="[0-9]{6}"
        value={code}
        onChange={(e) => setCode(e.target.value.replace(/\D/g, ''))}
        error={error}
        required
        autoFocus
      />
      <div className="form-actions">
        {onCancel && (
          <Button onClick={onCancel} disabled={busy}>
            {cancelLabel}
          </Button>
        )}
        <Button type="submit" variant="primary" loading={busy}>
          Turn on
        </Button>
      </div>
    </form>
  );
}

/** The server's sentence as a message: capital first letter and a full stop. */
function sentence(text: string): string {
  const t = text.trim();
  const s = t.charAt(0).toUpperCase() + t.slice(1);
  return /[.!?]$/.test(s) ? s : `${s}.`;
}

/**
 * Adds a security key or passkey: a name, then POST /v1/auth/webauthn/register/options (recent
 * re-authentication required: the client opens the re-authentication dialog),
 * navigator.credentials.create and POST /v1/auth/webauthn/register.
 *
 * With `passkey` the server asks for a discoverable credential with user verification, the create
 * call adds the credProps extension (so the browser reports whether the authenticator keeps the
 * credential), and the registration says passkey: true; such a key also signs in without a password.
 */
export function AddSecurityKeyForm({
  onAdded,
  onCancel,
  cancelLabel = 'Cancel',
  passkey = false,
}: {
  onAdded: (r: WebAuthnRegisterResponse) => void;
  onCancel?: () => void;
  cancelLabel?: string;
  passkey?: boolean;
}) {
  const [name, setName] = useState('');
  const [nameError, setNameError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [waiting, setWaiting] = useState(false);

  const prompt = useRef<AbortController | null>(null);
  useEffect(() => () => prompt.current?.abort(), []); // close a security-key prompt left open

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const trimmed = name.trim();
    if (!trimmed || [...trimmed].length > 100) {
      setNameError('Enter a name of 1 to 100 characters, such as "YubiKey" or "Work laptop".');
      return;
    }
    setNameError(null);
    setError(null);
    setBusy(true);
    try {
      // The challenge is single use: every attempt starts with fresh options.
      const { publicKey } = await auth.webauthnRegisterOptions(passkey);
      const options = passkey ? { ...publicKey, extensions: { ...publicKey.extensions, credProps: true } } : publicKey;
      setWaiting(true);
      let credential;
      try {
        prompt.current = new AbortController();
        credential = await createCredential(options, prompt.current.signal);
      } finally {
        setWaiting(false);
      }
      const r = await auth.webauthnRegister({ name: trimmed, credential, passkey });
      onAdded(r);
    } catch (err) {
      if (err instanceof WebAuthnError) setError(err.message);
      else if (isApiError(err) && err.param === 'name') setNameError(err.message);
      // For a passkey the server says why (the authenticator did not verify you, or does not keep the sign-in).
      else if (isApiError(err) && err.param === 'credential' && passkey) setError(sentence(err.message));
      else if (isApiError(err) && err.param === 'credential') setError('PayMesh could not verify this security key. Try again, or try another key.');
      else if (isApiError(err) && err.status === 503) setError('Security keys are not set up on this server. Use the authenticator app instead.');
      else if (isApiError(err) && err.isReauthRequired) setError(`Confirm it is you to add a ${passkey ? 'passkey' : 'security key'}.`);
      else setError(describeError(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <form className="form" onSubmit={submit} noValidate>
      <TextField
        label="Name"
        hint={passkey ? 'To tell your passkeys apart, such as iCloud Keychain or Work laptop.' : 'To tell your keys apart, such as YubiKey or Work laptop.'}
        maxLength={100}
        value={name}
        onChange={(e) => setName(e.target.value)}
        error={nameError}
        required
        autoFocus
      />
      <p className={waiting ? 'field__hint' : 'sr-only'} role="status" aria-live="polite">
        {waiting
          ? passkey
            ? 'Follow the prompt from your browser: confirm with your fingerprint, face or device PIN.'
            : 'Follow the prompt from your browser: insert or touch your key, or confirm on your device.'
          : ''}
      </p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <div className="form-actions">
        {onCancel && (
          <Button onClick={onCancel} disabled={busy}>
            {cancelLabel}
          </Button>
        )}
        <Button type="submit" variant="primary" loading={busy}>
          {passkey ? 'Add passkey' : 'Add security key'}
        </Button>
      </div>
    </form>
  );
}

/** New recovery codes, shown once: copy, download as .txt, and an explicit "I have saved them". */
export function RecoveryCodesPanel({
  codes,
  email,
  onDone,
  doneLabel = 'Done',
}: {
  codes: string[];
  email?: string | null;
  onDone: () => void;
  doneLabel?: string;
}) {
  const [saved, setSaved] = useState(false);
  const ackId = useId();
  const listId = useId();
  return (
    <div className="recovery">
      <Callout tone="warning">
        Save these codes now: they are shown <strong>only once</strong>. Each code works once, in place of your authenticator app or
        security key, if you lose it.
      </Callout>
      <ol id={listId} className="recovery-codes" aria-label="Recovery codes" data-testid="recovery-codes">
        {codes.map((c) => (
          <li key={c}>
            <code>{c}</code>
          </li>
        ))}
      </ol>
      <div className="btn-group">
        <CopyButton value={codes.join('\n')} label="Copy codes" />
        <Button size="sm" onClick={() => downloadText('paymesh-recovery-codes.txt', recoveryCodesText(codes, email))}>
          Download .txt
        </Button>
      </div>
      <div className="field field--checkbox recovery__ack">
        <input id={ackId} type="checkbox" checked={saved} onChange={(e) => setSaved(e.target.checked)} />
        <label htmlFor={ackId}>I have saved my recovery codes</label>
      </div>
      <Button variant="primary" disabled={!saved} onClick={onDone}>
        {doneLabel}
      </Button>
    </div>
  );
}

export function RecoveryCodesDialog({
  codes,
  email,
  onClose,
  intro,
}: {
  codes: string[] | null;
  email?: string | null;
  onClose: () => void;
  intro?: ReactNode;
}) {
  return (
    <Dialog open={codes !== null} onClose={onClose} title="Save your recovery codes">
      {intro && <p>{intro}</p>}
      {codes && <RecoveryCodesPanel codes={codes} email={email} onDone={onClose} />}
    </Dialog>
  );
}

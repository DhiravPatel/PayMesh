import { useEffect, useRef, useState } from 'react';
import type { FormEvent, ReactNode } from 'react';
import { describeError, isApiError, mfaChallengeOf } from '../api/errors';
import type { MfaChallenge } from '../api/errors';
import type { SecondFactor } from '../api/types';
import { normalizeRecoveryCode } from '../lib/recoveryCodes';
import { WEBAUTHN_MESSAGES, WebAuthnError, getAssertion, webauthnSupported } from '../lib/webauthn';
import { Button } from './Button';
import { TextField } from './Field';

export type FactorMethod = 'webauthn' | 'totp' | 'recovery_code';

const SWITCH_LABEL: Record<FactorMethod, string> = {
  webauthn: 'Use your security key',
  totp: 'Use your authenticator app',
  recovery_code: 'Use a recovery code',
};

const FACTOR_PARAMS = ['totp_code', 'recovery_code', 'webauthn'];

/** A security-key challenge is single use and valid 5 minutes; fetch a new one a little before. */
const CHALLENGE_TTL_MS = 4.5 * 60_000;

/** Methods offered, in order of preference: security key, authenticator app, recovery code. */
export function availableMethods(challenge: MfaChallenge, browserHasWebAuthn = webauthnSupported()): FactorMethod[] {
  const out: FactorMethod[] = [];
  if (challenge.methods.includes('webauthn') && challenge.webauthn && browserHasWebAuthn) out.push('webauthn');
  if (challenge.methods.includes('totp')) out.push('totp');
  if (challenge.methods.includes('recovery_code')) out.push('recovery_code');
  // An account that only has a security key this browser cannot use still has its recovery codes.
  return out.length ? out : ['totp'];
}

/** Plain-language message for a refused second factor (401 authentication_failed or 400 invalid_request with the factor's param). */
export function factorErrorMessage(e: unknown): string {
  if (e instanceof WebAuthnError) return e.message;
  if (isApiError(e)) {
    if ((e.code === 'authentication_failed' || e.code === 'invalid_request') && e.param && FACTOR_PARAMS.includes(e.param)) {
      if (e.param === 'totp_code') return 'That code did not work. Enter the current 6-digit code from your authenticator app.';
      if (e.param === 'recovery_code') return 'That recovery code did not work. Check it, and use a code you have not used before.';
      return 'Your security key was not accepted. Try again, or choose another way.';
    }
    if (e.status === 429) return 'Too many attempts. Wait a minute, then try again.';
  }
  return describeError(e);
}

export interface SecondFactorFormProps {
  /** From the 401 mfa_required that asked for the factor (mfaChallengeOf). */
  challenge: MfaChallenge;
  /** Repeats the request with the factor. Rejects with the API error when the factor is refused. */
  onSubmit: (factor: SecondFactor) => Promise<void>;
  /**
   * Repeats the request without a factor to obtain a fresh security-key challenge (the server
   * answers 401 mfa_required again). Resolves null when the request succeeded without one.
   */
  onRefreshChallenge: () => Promise<MfaChallenge | null>;
  /** Label of the submit button for the code methods, e.g. "Verify and sign in". */
  submitLabel: string;
  /** Extra controls under the form (Back, Cancel). */
  footer?: ReactNode;
}

/**
 * The second step of sign-in, re-authentication, invitation acceptance and password reset: the
 * account's second factor. Offers a security key (first when the account has one and the browser
 * can use it), the authenticator app code and a recovery code.
 *
 * A security-key challenge is single use. After a failed, cancelled or timed-out key attempt the
 * form asks the parent to repeat the password-only request (onRefreshChallenge), which yields a
 * fresh challenge, before it tries again.
 */
export function SecondFactorForm({ challenge: initial, onSubmit, onRefreshChallenge, submitLabel, footer }: SecondFactorFormProps) {
  const [challenge, setChallenge] = useState(initial);
  const methods = availableMethods(challenge);
  const [method, setMethod] = useState<FactorMethod>(methods[0]!);
  const [totp, setTotp] = useState('');
  const [recovery, setRecovery] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [waitingForKey, setWaitingForKey] = useState(false);
  // The current challenge may not be used again (an attempt was made) or is about to expire.
  const keyChallengeUsed = useRef(false);
  const challengeAt = useRef(Date.now());
  const mounted = useRef(true);
  const prompt = useRef<AbortController | null>(null);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
      prompt.current?.abort(); // close a security-key prompt left open
    };
  }, []);

  const keyUnavailable = challenge.methods.includes('webauthn') && !methods.includes('webauthn');

  const choose = (m: FactorMethod) => {
    setMethod(m);
    setError(null);
  };

  /** Adopts a new challenge from a 401 mfa_required (e.g. the account's methods changed). */
  const adopt = (c: MfaChallenge) => {
    setChallenge(c);
    keyChallengeUsed.current = false;
    challengeAt.current = Date.now();
    const next = availableMethods(c);
    if (!next.includes(method)) setMethod(next[0]!);
  };

  const send = async (factor: SecondFactor) => {
    try {
      await onSubmit(factor);
    } catch (e) {
      const again = mfaChallengeOf(e);
      if (again) {
        adopt(again);
        if (mounted.current) setError('Confirm it is you with one of the ways below.');
        return;
      }
      if (mounted.current) setError(factorErrorMessage(e));
    }
  };

  const tryKey = async () => {
    let options = challenge.webauthn;
    if (keyChallengeUsed.current || !options || Date.now() - challengeAt.current > CHALLENGE_TTL_MS) {
      const fresh = await onRefreshChallenge();
      if (!fresh) return; // the request went through without a factor
      adopt(fresh);
      options = fresh.webauthn;
      if (!options) {
        setError('Security keys cannot be used right now. Choose another way.');
        return;
      }
    }
    keyChallengeUsed.current = true;
    setWaitingForKey(true);
    let assertion;
    try {
      prompt.current = new AbortController();
      assertion = await getAssertion(options, prompt.current.signal);
    } finally {
      if (mounted.current) setWaitingForKey(false);
    }
    await send({ webauthn: assertion });
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    let factor: SecondFactor | null = null;
    if (method === 'totp') {
      if (!/^\d{6}$/.test(totp)) {
        setError('Enter the 6-digit code from your authenticator app.');
        return;
      }
      factor = { totp_code: totp };
    } else if (method === 'recovery_code') {
      const code = normalizeRecoveryCode(recovery);
      if (!code) {
        setError('Enter a recovery code: 16 letters and digits, like ABCD-EFGH-JKMN-PQRS.');
        return;
      }
      factor = { recovery_code: code };
    }
    setBusy(true);
    try {
      if (factor) await send(factor);
      else await tryKey();
    } catch (err) {
      if (mounted.current) setError(factorErrorMessage(err));
    } finally {
      if (mounted.current) setBusy(false);
    }
  };

  return (
    <form className="form factor" onSubmit={submit} noValidate>
      {method === 'webauthn' && (
        <div className="factor__key">
          <p className="factor__lead">Use the security key or passkey you added to your account.</p>
          <p className="field__hint">When your browser asks, insert or touch your key, or confirm on your device.</p>
        </div>
      )}
      {method === 'totp' && (
        <TextField
          key="totp"
          label="Authenticator code"
          hint="Open your authenticator app and enter the 6-digit code for PayMesh."
          inputMode="numeric"
          autoComplete="one-time-code"
          pattern="[0-9]{6}"
          maxLength={6}
          value={totp}
          onChange={(e) => setTotp(e.target.value.replace(/\D/g, ''))}
          required
          autoFocus
        />
      )}
      {method === 'recovery_code' && (
        <TextField
          key="recovery"
          label="Recovery code"
          hint="16 letters and digits, like ABCD-EFGH-JKMN-PQRS. Each code works once."
          autoComplete="off"
          autoCapitalize="characters"
          spellCheck={false}
          maxLength={32}
          className="mono-input"
          value={recovery}
          onChange={(e) => setRecovery(e.target.value)}
          required
          autoFocus
        />
      )}
      <p className={waitingForKey ? 'field__hint' : 'sr-only'} role="status" aria-live="polite">
        {waitingForKey ? 'Waiting for your security key. Follow the prompt from your browser.' : ''}
      </p>
      {error && (
        <p className="form-error" role="alert">
          {error}
        </p>
      )}
      <Button type="submit" variant="primary" loading={busy} className="btn--block" autoFocus={method === 'webauthn'}>
        {method === 'webauthn' ? SWITCH_LABEL.webauthn : submitLabel}
      </Button>
      {keyUnavailable && <p className="field__hint">{challenge.webauthn ? WEBAUTHN_MESSAGES.unsupported : 'Security keys cannot be used on this server right now.'}</p>}
      {methods.length > 1 && (
        <div className="factor__switch" role="group" aria-label="Other ways to confirm it is you">
          {methods
            .filter((m) => m !== method)
            .map((m) => (
              <Button key={m} variant="ghost" size="sm" onClick={() => choose(m)} disabled={busy}>
                {SWITCH_LABEL[m]}
              </Button>
            ))}
        </div>
      )}
      {footer}
    </form>
  );
}

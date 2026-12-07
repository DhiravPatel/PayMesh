import { afterEach, describe, expect, it, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ApiError } from '../api/errors';
import type { MfaChallenge } from '../api/errors';
import type { SecondFactor } from '../api/types';
import { ASSERTION_CREDENTIAL, ASSERTION_JSON, b64u, base64OfChallenge, mockWebAuthn, requestOptions, unmockWebAuthn } from '../test/utils';
import { WEBAUTHN_MESSAGES } from '../lib/webauthn';
import { SecondFactorForm } from './SecondFactor';

const ALL = ['webauthn', 'totp', 'recovery_code'];

function setup(challenge: MfaChallenge, submit: (f: SecondFactor) => Promise<void> = async () => undefined) {
  const onSubmit = vi.fn(submit);
  let n = 1;
  const onRefreshChallenge = vi.fn(async (): Promise<MfaChallenge | null> => ({ ...challenge, webauthn: requestOptions(`challenge-${++n}`) }));
  render(<SecondFactorForm challenge={challenge} onSubmit={onSubmit} onRefreshChallenge={onRefreshChallenge} submitLabel="Verify" />);
  return { onSubmit, onRefreshChallenge };
}

describe('SecondFactorForm', () => {
  afterEach(() => unmockWebAuthn());

  it('offers the security key first, then the other methods of the account', () => {
    mockWebAuthn();
    setup({ methods: ALL, webauthn: requestOptions('challenge-1') });
    const key = screen.getByRole('button', { name: 'Use your security key' });
    expect(key).toHaveAttribute('type', 'submit');
    expect(key).toHaveFocus();
    expect(screen.getByRole('button', { name: 'Use your authenticator app' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Use a recovery code' })).toBeInTheDocument();
  });

  it('starts with the authenticator code, and says why, when the browser has no WebAuthn', () => {
    setup({ methods: ALL, webauthn: requestOptions('challenge-1') });
    expect(screen.getByLabelText(/^Authenticator code/)).toHaveAttribute('autocomplete', 'one-time-code');
    expect(screen.queryByRole('button', { name: 'Use your security key' })).not.toBeInTheDocument();
    expect(screen.getByText(WEBAUTHN_MESSAGES.unsupported)).toBeInTheDocument();
  });

  it('shows only the methods the account has', () => {
    mockWebAuthn();
    setup({ methods: ['totp'], webauthn: null });
    expect(screen.getAllByRole('button').map((b) => b.textContent)).toEqual(['Verify']);
  });

  it('normalises a recovery code and refuses one that cannot be valid without a request', async () => {
    const user = userEvent.setup();
    const { onSubmit } = setup({ methods: ['totp', 'recovery_code'], webauthn: null });
    await user.click(screen.getByRole('button', { name: 'Use a recovery code' }));
    const input = screen.getByLabelText(/^Recovery code/);
    expect(input).toHaveFocus();
    await user.type(input, 'abcd');
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    expect(screen.getByRole('alert')).toHaveTextContent('16 letters and digits');
    expect(onSubmit).not.toHaveBeenCalled();
    await user.clear(input);
    await user.type(input, 'abcd efgh-jkmn pqrs');
    await user.click(screen.getByRole('button', { name: 'Verify' }));
    expect(onSubmit).toHaveBeenCalledExactlyOnceWith({ recovery_code: 'ABCD-EFGH-JKMN-PQRS' });
  });

  it.each([
    [401, 'authentication_failed'],
    [400, 'invalid_request'],
  ])('explains a wrong code answered with %i %s', async (status, code) => {
    const user = userEvent.setup();
    setup({ methods: ['totp'], webauthn: null }, async () => {
      throw new ApiError(status, { code, param: 'totp_code', message: 'x' });
    });
    await user.type(screen.getByLabelText(/^Authenticator code/), '000000{Enter}');
    expect(await screen.findByRole('alert')).toHaveTextContent('That code did not work.');
  });

  it('signs the challenge and sends the assertion', async () => {
    const user = userEvent.setup();
    const { get } = mockWebAuthn();
    const { onSubmit, onRefreshChallenge } = setup({ methods: ALL, webauthn: requestOptions('challenge-1') });
    await user.click(screen.getByRole('button', { name: 'Use your security key' }));
    await waitFor(() => expect(onSubmit).toHaveBeenCalledExactlyOnceWith({ webauthn: ASSERTION_JSON }));
    expect(base64OfChallenge(get)).toEqual([b64u('challenge-1')]);
    expect(onRefreshChallenge).not.toHaveBeenCalled();
  });

  it('gets a fresh challenge after a cancelled prompt and again after a refused key', async () => {
    const user = userEvent.setup();
    let prompts = 0;
    const { get } = mockWebAuthn({
      get: async () => {
        if (++prompts === 1) throw new DOMException('cancelled', 'NotAllowedError');
        return ASSERTION_CREDENTIAL;
      },
    });
    let sent = 0;
    const { onSubmit, onRefreshChallenge } = setup({ methods: ALL, webauthn: requestOptions('challenge-1') }, async () => {
      if (++sent === 1) throw new ApiError(401, { code: 'authentication_failed', param: 'webauthn', message: 'x' });
    });
    const key = () => screen.getByRole('button', { name: 'Use your security key' });
    await user.click(key());
    expect(await screen.findByRole('alert')).toHaveTextContent('cancelled or timed out');
    expect(onSubmit).not.toHaveBeenCalled();
    await user.click(key());
    expect(await screen.findByText(/Your security key was not accepted/)).toBeInTheDocument();
    await user.click(key());
    await waitFor(() => expect(onSubmit).toHaveBeenCalledTimes(2));
    expect(onRefreshChallenge).toHaveBeenCalledTimes(2);
    expect(base64OfChallenge(get)).toEqual(['challenge-1', 'challenge-2', 'challenge-3'].map(b64u));
  });

  it('closes a pending prompt when the form goes away', async () => {
    const user = userEvent.setup();
    const { get } = mockWebAuthn({ get: () => new Promise(() => undefined) });
    const { unmount } = render(
      <SecondFactorForm challenge={{ methods: ALL, webauthn: requestOptions('c') }} onSubmit={vi.fn()} onRefreshChallenge={vi.fn()} submitLabel="Verify" />,
    );
    await user.click(screen.getByRole('button', { name: 'Use your security key' }));
    expect(screen.getByRole('status')).toHaveTextContent('Waiting for your security key');
    const { signal } = (get.mock.calls[0] as unknown as [{ signal: AbortSignal }])[0];
    expect(signal.aborted).toBe(false);
    unmount();
    expect(signal.aborted).toBe(true);
  });
});

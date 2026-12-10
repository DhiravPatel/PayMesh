import { afterEach, describe, expect, it } from 'vitest';
import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
// Load the lazy pages up front, so the first query does not also wait for their import.
import './Gates';
import './payments/PaymentsList';
import { EMPTY_LIST, REGISTRATION_JSON, SESSION, b64u, mfaRequired, mockFetch, mockWebAuthn, renderApp, unmockWebAuthn } from '../test/utils';
import type { Handler } from '../test/utils';

const PASSWORD = 'correct horse battery staple';
const CODES = ['ABCD-EFGH-JKMN-PQRS', '1234-5678-9ABC-DEFG'];
const STATUS = { object: 'mfa_status', totp_enabled: false, recovery_codes_remaining: 0, webauthn_available: true, security_keys: [] };
const DASHBOARD: Record<string, Handler> = { 'GET /v1/payments': { body: EMPTY_LIST }, 'GET /v1/admin/connections': { body: EMPTY_LIST } };
const MFA_GATE = { ...SESSION, mfa_enrollment_required: true, tenant_require_mfa: 'admins' };
const payments = () => screen.findByRole('heading', { name: 'Payments', level: 1 });

afterEach(() => unmockWebAuthn());

describe('Password change gate', () => {
  it('comes before the two-step gate and replaces the dashboard until the password is changed', async () => {
    const user = userEvent.setup();
    let session: object = { ...MFA_GATE, password_change_required: true };
    const { calls } = mockFetch({
      ...DASHBOARD,
      'GET /v1/auth/session': () => ({ body: session }),
      'POST /v1/auth/password': (r) => {
        if ((r.body as { current_password: string }).current_password !== 'generated') {
          return { status: 400, body: { error: { type: 'invalid_request_error', code: 'invalid_request', param: 'current_password', message: 'x' } } };
        }
        session = SESSION;
        return { status: 204 };
      },
    });
    renderApp('/payments');
    expect(await screen.findByRole('heading', { name: 'Choose a new password' })).toBeInTheDocument();
    expect(screen.queryByRole('navigation', { name: 'Main' })).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Sign out' })).toBeInTheDocument();
    const current = screen.getByLabelText(/^Current password/);
    await user.type(current, 'wrong');
    await user.type(screen.getByLabelText(/^New password/), PASSWORD);
    await user.type(screen.getByLabelText(/^Confirm new password/), PASSWORD);
    await user.click(screen.getByRole('button', { name: 'Change password' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('The current password is incorrect.');
    await user.clear(current);
    await user.type(current, 'generated');
    await user.click(screen.getByRole('button', { name: 'Change password' }));
    expect(await payments()).toBeInTheDocument();
    expect(calls.filter((c) => c.url.pathname === '/v1/auth/password').at(-1)!.body).toEqual({ current_password: 'generated', new_password: PASSWORD });
  });
});

describe('Two-step verification gate', () => {
  it('enrols the authenticator app, shows the recovery codes once and opens the dashboard', async () => {
    const user = userEvent.setup();
    let session: object = MFA_GATE;
    mockFetch({
      ...DASHBOARD,
      'GET /v1/auth/session': () => ({ body: session }),
      'GET /v1/auth/mfa': { body: STATUS },
      'POST /v1/auth/mfa/setup': { body: { secret: 'JBSWY3DP', otpauth_url: 'otpauth://totp/PayMesh?secret=JBSWY3DP' } },
      'POST /v1/auth/mfa/enable': () => {
        session = { ...SESSION, user: { ...SESSION.user, mfa_enabled: true, totp_enabled: true }, mfa_verified: true };
        return { body: { recovery_codes: CODES } };
      },
    });
    renderApp('/payments');
    expect(await screen.findByText(/Acme India requires two-step verification for owners and admins/)).toBeInTheDocument();
    // jsdom has no WebAuthn: only the authenticator app is offered.
    expect(screen.queryByRole('button', { name: /^Security key/ })).not.toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: /^Authenticator app/ }));
    expect(await screen.findByText('JBSWY3DP')).toBeInTheDocument();
    await user.type(screen.getByLabelText(/^Authenticator code/), '123456');
    await user.click(screen.getByRole('button', { name: 'Turn on' }));
    expect(await screen.findByRole('heading', { name: 'Save your recovery codes' })).toBeInTheDocument();
    for (const c of CODES) expect(screen.getByText(c)).toBeInTheDocument();
    const go = screen.getByRole('button', { name: 'Continue to the dashboard' });
    expect(go).toBeDisabled();
    await user.click(screen.getByLabelText('I have saved my recovery codes'));
    await user.click(go);
    expect(await payments()).toBeInTheDocument();
    expect(screen.queryByText(CODES[0]!)).not.toBeInTheDocument();
  });

  it('enrols a security key, re-authenticating when asked', async () => {
    const user = userEvent.setup();
    mockWebAuthn();
    let confirmed = false;
    const { calls } = mockFetch({
      'GET /v1/auth/session': { body: MFA_GATE },
      'GET /v1/auth/mfa': { body: STATUS },
      'POST /v1/auth/reauth': () => {
        confirmed = true;
        return { body: { reauthenticated_at: '2026-12-07T10:00:00.000Z' } };
      },
      'POST /v1/auth/webauthn/register/options': () =>
        confirmed
          ? { body: { publicKey: { challenge: b64u('c'), rp: { name: 'PayMesh' }, user: { id: b64u('u'), name: 'n', displayName: 'n' }, pubKeyCredParams: [] } } }
          : { status: 403, body: { error: { type: 'permission_error', code: 'reauthentication_required', message: 'x' } } },
      'POST /v1/auth/webauthn/register': { status: 201, body: { security_key: { id: 'wac_1', name: 'YubiKey' }, recovery_codes: CODES } },
    });
    renderApp('/payments');
    await user.click(await screen.findByRole('button', { name: /^Security key/ }));
    await user.type(screen.getByLabelText(/^Name/), 'YubiKey');
    await user.click(screen.getByRole('button', { name: 'Add security key' }));
    await user.type(await screen.findByLabelText(/^Password/), PASSWORD);
    await user.click(screen.getByRole('button', { name: 'Confirm and continue' }));
    expect(await screen.findByText(CODES[0]!)).toBeInTheDocument();
    expect(calls.find((c) => c.url.pathname === '/v1/auth/webauthn/register')!.body).toEqual({ name: 'YubiKey', credential: REGISTRATION_JSON, passkey: false });
  });

  it('asks someone who already has a factor to confirm with it instead of enrolling', async () => {
    const user = userEvent.setup();
    const withFactor = { ...SESSION.user, mfa_enabled: true };
    let session: object = { ...MFA_GATE, user: withFactor };
    const { calls } = mockFetch({
      ...DASHBOARD,
      'GET /v1/auth/session': () => ({ body: session }),
      'GET /v1/auth/mfa': { body: { ...STATUS, totp_enabled: true } },
      'POST /v1/auth/reauth': (r) => {
        if (!(r.body as { totp_code?: string }).totp_code) return mfaRequired(['totp', 'recovery_code']);
        session = { ...SESSION, user: withFactor, mfa_verified: true };
        return { body: { reauthenticated_at: '2026-12-07T10:00:00.000Z' } };
      },
    });
    renderApp('/payments');
    expect(await screen.findByRole('heading', { name: "Confirm it's you" })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: /^Authenticator app/ })).not.toBeInTheDocument();
    await user.type(screen.getByLabelText(/^Password/), PASSWORD);
    await user.click(screen.getByRole('button', { name: 'Continue' }));
    await user.type(await screen.findByLabelText(/^Authenticator code/), '123456{Enter}');
    expect(await payments()).toBeInTheDocument();
    expect(calls.filter((c) => c.url.pathname === '/v1/auth/reauth').map((c) => c.body)).toEqual([{ password: PASSWORD }, { password: PASSWORD, totp_code: '123456' }]);
  });

  it.each([
    ['mfa_enrollment_required', 'Set up two-step verification'],
    ['password_change_required', 'Choose a new password'],
  ])('appears when any request is refused with 403 %s', async (code, heading) => {
    let reads = 0;
    mockFetch({
      ...DASHBOARD,
      'GET /v1/auth/session': () => ({ body: ++reads === 1 ? SESSION : { ...SESSION, [code]: true } }),
      'GET /v1/auth/mfa': { body: STATUS },
      'GET /v1/payments': { status: 403, body: { error: { type: 'permission_error', code, message: 'x' } } },
    });
    renderApp('/payments');
    expect(await screen.findByRole('heading', { name: heading })).toBeInTheDocument();
    await waitFor(() => expect(reads).toBe(2));
  });
});

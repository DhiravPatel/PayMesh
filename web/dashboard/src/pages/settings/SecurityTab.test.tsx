import { afterEach, describe, expect, it } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
// Load the lazy pages up front, so the first query does not also wait for their import.
import './SettingsPage';
import type { MfaStatus, SecurityKey } from '../../api/types';
import { EMPTY_LIST, REGISTRATION_JSON, SESSION, b64u, mfaRequired, mockFetch, mockWebAuthn, renderApp, unmockWebAuthn } from '../../test/utils';
import type { Handler } from '../../test/utils';

const KEY: SecurityKey = { id: 'wac_1', object: 'security_key', name: 'Work laptop', created_at: '2026-12-01T08:00:00.000Z', last_used_at: null, backed_up: true, transports: ['internal'] };
const OFF: MfaStatus = { object: 'mfa_status', totp_enabled: false, recovery_codes_remaining: 0, webauthn_available: true, security_keys: [] };
const ON: MfaStatus = { ...OFF, totp_enabled: true, recovery_codes_remaining: 2 };
const CODES = ['ABCD-EFGH-JKMN-PQRS', '1234-5678-9ABC-DEFG'];
const OPTIONS = { publicKey: { challenge: b64u('c'), rp: { id: 'localhost', name: 'PayMesh' }, user: { id: b64u('u'), name: 'n', displayName: 'n' }, pubKeyCredParams: [{ type: 'public-key', alg: -7 }] } };
const REAUTH = { status: 403, body: { error: { type: 'permission_error', code: 'reauthentication_required', message: 'x' } } };

const routes = (status: () => MfaStatus, more: Record<string, Handler> = {}): Record<string, Handler> => ({
  'GET /v1/auth/session': { body: SESSION },
  'GET /v1/auth/sessions': { body: EMPTY_LIST },
  'GET /v1/auth/mfa': () => ({ body: status() }),
  ...more,
});

afterEach(() => unmockWebAuthn());

describe('Settings → Security: two-step verification', () => {
  it('adds a first security key and shows the recovery codes', async () => {
    const user = userEvent.setup();
    const { create } = mockWebAuthn();
    let status = OFF;
    const { calls } = mockFetch(
      routes(() => status, {
        'POST /v1/auth/webauthn/register/options': { body: OPTIONS },
        'POST /v1/auth/webauthn/register': () => {
          status = { ...OFF, security_keys: [KEY], recovery_codes_remaining: 10 };
          return { status: 201, body: { security_key: KEY, recovery_codes: CODES } };
        },
      }),
    );
    renderApp('/settings/security');
    await user.click(await screen.findByRole('button', { name: 'Add security key' }));
    const dialog = screen.getByRole('dialog', { name: 'Add a security key' });
    await user.type(within(dialog).getByLabelText(/^Name/), 'Work laptop');
    await user.click(within(dialog).getByRole('button', { name: 'Add security key' }));
    expect(await screen.findByText(CODES[0]!)).toBeInTheDocument();
    expect(create).toHaveBeenCalledTimes(1);
    expect(calls.find((c) => c.url.pathname === '/v1/auth/webauthn/register/options')!.body).toEqual({ passkey: false });
    expect(calls.find((c) => c.url.pathname === '/v1/auth/webauthn/register')!.body).toEqual({ name: 'Work laptop', credential: REGISTRATION_JSON, passkey: false });
    await user.click(screen.getByLabelText('I have saved my recovery codes'));
    await user.click(screen.getByRole('button', { name: 'Done' }));
    const row = within(await screen.findByRole('table', { name: 'Security keys' })).getByRole('row', { name: /Work laptop/ });
    expect(row).toHaveTextContent('Synced');
    expect(row).not.toHaveTextContent('Passkey');
    expect(row).toHaveTextContent('Never');
  });

  it('adds a passkey, asking for one in both requests, and marks it in the list', async () => {
    const user = userEvent.setup();
    const { create } = mockWebAuthn();
    const passkey: SecurityKey = { ...KEY, id: 'wac_2', name: 'iCloud Keychain', passkey: true };
    let status = ON;
    const { calls } = mockFetch(
      routes(() => status, {
        'POST /v1/auth/webauthn/register/options': { body: OPTIONS },
        'POST /v1/auth/webauthn/register': () => {
          status = { ...ON, security_keys: [passkey] };
          return { status: 201, body: { security_key: passkey } };
        },
      }),
    );
    renderApp('/settings/security');
    expect(await screen.findByText(/A passkey signs you in without a password/)).toBeInTheDocument();
    await user.click(await screen.findByRole('button', { name: 'Add a passkey' }));
    const dialog = screen.getByRole('dialog', { name: 'Add a passkey' });
    await user.type(within(dialog).getByLabelText(/^Name/), 'iCloud Keychain');
    await user.click(within(dialog).getByRole('button', { name: 'Add passkey' }));
    expect(await screen.findByText('Passkey iCloud Keychain added.')).toBeInTheDocument();
    expect(calls.find((c) => c.url.pathname === '/v1/auth/webauthn/register/options')!.body).toEqual({ passkey: true });
    expect(calls.find((c) => c.url.pathname === '/v1/auth/webauthn/register')!.body).toEqual({ name: 'iCloud Keychain', credential: REGISTRATION_JSON, passkey: true });
    const { publicKey } = (create.mock.calls as unknown[][])[0]![0] as { publicKey: PublicKeyCredentialCreationOptions };
    expect(publicKey.extensions).toEqual({ credProps: true });
    const row = within(await screen.findByRole('table', { name: 'Security keys' })).getByRole('row', { name: /iCloud Keychain/ });
    expect(within(row).getByText('Passkey')).toBeInTheDocument();
    expect(screen.queryByTestId('recovery-codes')).not.toBeInTheDocument();
  });

  it('shows why an authenticator cannot hold a passkey', async () => {
    const user = userEvent.setup();
    mockWebAuthn();
    const message = 'this authenticator cannot hold a passkey: it did not verify you, or it does not keep the sign-in; add it as a security key instead';
    mockFetch(
      routes(() => ON, {
        'POST /v1/auth/webauthn/register/options': { body: OPTIONS },
        'POST /v1/auth/webauthn/register': { status: 400, body: { error: { type: 'invalid_request_error', code: 'invalid_request', param: 'credential', message } } },
      }),
    );
    renderApp('/settings/security');
    await user.click(await screen.findByRole('button', { name: 'Add a passkey' }));
    const dialog = screen.getByRole('dialog', { name: 'Add a passkey' });
    await user.type(within(dialog).getByLabelText(/^Name/), 'Old key{Enter}');
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(
      'This authenticator cannot hold a passkey: it did not verify you, or it does not keep the sign-in; add it as a security key instead.',
    );
  });

  it('replaces the authenticator app', async () => {
    const user = userEvent.setup();
    const { calls } = mockFetch(
      routes(() => ON, {
        'POST /v1/auth/mfa/setup': { body: { secret: 'NEWSECRET', otpauth_url: 'otpauth://totp/x' } },
        'POST /v1/auth/mfa/enable': { body: {} },
      }),
    );
    renderApp('/settings/security');
    await user.click(await screen.findByRole('button', { name: 'Replace app' }));
    expect(await screen.findByText(/current app keeps working/)).toBeInTheDocument();
    await user.type(screen.getByLabelText(/Authenticator code/), '123456{Enter}');
    expect(await screen.findByText('Authenticator app replaced.')).toBeInTheDocument();
    expect(calls.find((c) => c.url.pathname === '/v1/auth/mfa/enable')!.body).toEqual({ totp_code: '123456' });
    expect(screen.queryByTestId('recovery-codes')).not.toBeInTheDocument();
  });

  it('keeps the dialog open with a plain message when the browser prompt is cancelled', async () => {
    const user = userEvent.setup();
    mockWebAuthn({
      create: async () => {
        throw new DOMException('x', 'NotAllowedError');
      },
    });
    const { calls } = mockFetch(routes(() => OFF, { 'POST /v1/auth/webauthn/register/options': { body: OPTIONS } }));
    renderApp('/settings/security');
    await user.click(await screen.findByRole('button', { name: 'Add security key' }));
    const dialog = screen.getByRole('dialog', { name: 'Add a security key' });
    await user.type(within(dialog).getByLabelText(/^Name/), 'K{Enter}');
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('cancelled or timed out');
    expect(calls.some((c) => c.url.pathname === '/v1/auth/webauthn/register')).toBe(false);
  });

  it('generates new codes after re-authentication with the second factor, and shows them once', async () => {
    const user = userEvent.setup();
    let confirmed = false;
    const { calls } = mockFetch(
      routes(() => ON, {
        'POST /v1/auth/mfa/recovery-codes': () => (confirmed ? { body: { recovery_codes: CODES } } : REAUTH),
        'POST /v1/auth/reauth': (r) => {
          if (!(r.body as { totp_code?: string }).totp_code) return mfaRequired(['totp', 'recovery_code']);
          confirmed = true;
          return { body: { reauthenticated_at: '2026-12-07T10:00:00.000Z' } };
        },
      }),
    );
    renderApp('/settings/security');
    expect(await screen.findByText('Only 2 left')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Generate new codes' }));
    const confirm = screen.getByRole('dialog', { name: 'Generate new recovery codes' });
    expect(confirm).toHaveTextContent('Your current recovery codes stop working immediately.');
    await user.click(within(confirm).getByRole('button', { name: 'Generate new codes' }));
    const reauth = await screen.findByRole('dialog', { name: "Confirm it's you" });
    await user.type(within(reauth).getByLabelText(/^Password/), 'my password{Enter}');
    await user.type(await within(reauth).findByLabelText(/^Authenticator code/), '123456{Enter}');
    expect(await screen.findByText(CODES[1]!)).toBeInTheDocument();
    await user.click(screen.getByLabelText('I have saved my recovery codes'));
    await user.click(screen.getByRole('button', { name: 'Done' }));
    expect(screen.queryByText(CODES[1]!)).not.toBeInTheDocument();
    expect(calls.filter((c) => c.url.pathname === '/v1/auth/mfa/recovery-codes')).toHaveLength(2);
  });

  it('shows the server message when the last factor may not be turned off', async () => {
    const user = userEvent.setup();
    const message = 'Acme India requires two-step verification; add another factor first';
    mockFetch(routes(() => ON, { 'POST /v1/auth/mfa/disable': { status: 409, body: { error: { type: 'invalid_request_error', code: 'state_transition_invalid', message } } } }));
    renderApp('/settings/security');
    await user.click(await screen.findByRole('button', { name: 'Turn off' }));
    const dialog = screen.getByRole('dialog', { name: 'Turn off authenticator app' });
    expect(dialog).toHaveTextContent('It is your only second factor');
    await user.click(within(dialog).getByRole('button', { name: 'Turn off' }));
    expect(await within(dialog).findByRole('alert')).toHaveTextContent(message);
  });

  it('removes a security key', async () => {
    const user = userEvent.setup();
    let status: MfaStatus = { ...ON, security_keys: [KEY] };
    mockFetch(
      routes(() => status, {
        'DELETE /v1/auth/webauthn/credentials/wac_1': () => {
          status = ON;
          return { status: 204 };
        },
      }),
    );
    renderApp('/settings/security');
    await user.click(await screen.findByRole('button', { name: 'Remove security key Work laptop' }));
    await user.click(within(screen.getByRole('dialog', { name: 'Remove security key' })).getByRole('button', { name: 'Remove security key' }));
    expect(await screen.findByText('No security keys')).toBeInTheDocument();
  });

  it('explains why keys cannot be added', async () => {
    mockWebAuthn();
    mockFetch(routes(() => ({ ...OFF, webauthn_available: false })));
    renderApp('/settings/security');
    expect(await screen.findByText(/its public address must be a domain name/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Add security key' })).not.toBeInTheDocument();
  });
});

describe('Settings → Account: require two-step verification', () => {
  const TENANT = { id: 'ten_A', object: 'tenant', name: 'Acme India', country: 'IN', default_currency: 'INR', timezone: 'Asia/Kolkata', api_version: '2026-12-01', settings: { require_mfa: 'admins' }, status: 'active', created_at: '2026-01-01T00:00:00.000Z' };

  it('lets an owner change it, confirming with their second factor first, and shows a refusal', async () => {
    const user = userEvent.setup();
    let patches = 0;
    const { calls } = mockFetch({
      'GET /v1/auth/session': { body: { ...SESSION, user: { ...SESSION.user, mfa_enabled: true }, mfa_verified: false } },
      'GET /v1/admin/tenant': { body: TENANT },
      'POST /v1/auth/reauth': { body: { reauthenticated_at: '2026-12-07T10:00:00.000Z' } },
      'PATCH /v1/admin/tenant': () =>
        ++patches === 1 ? { status: 409, body: { error: { type: 'invalid_request_error', code: 'state_transition_invalid', message: 'verify this session first' } } } : { body: TENANT },
    });
    renderApp('/settings/tenant');
    const select = await screen.findByLabelText('Require two-step verification');
    expect(select).toHaveValue('admins');
    expect(screen.getByRole('button', { name: 'Save requirement' })).toBeDisabled();
    await user.selectOptions(select, 'Everyone');
    expect(screen.getByText('Every member must set up two-step verification before they can use this account.')).toBeInTheDocument();
    await user.click(screen.getByRole('button', { name: 'Save requirement' }));
    await user.type(await screen.findByLabelText(/^Password/), 'my password{Enter}');
    expect(await screen.findByRole('alert')).toHaveTextContent('verify this session first');
    // Relaxing it needs a verified session as well.
    await user.selectOptions(select, 'Off');
    await user.click(screen.getByRole('button', { name: 'Save requirement' }));
    await user.type(await screen.findByLabelText(/^Password/), 'my password{Enter}');
    await waitFor(() => expect(patches).toBe(2));
    expect(calls.filter((c) => c.method === 'PATCH').map((c) => c.body)).toEqual([{ settings: { require_mfa: 'all' } }, { settings: { require_mfa: 'off' } }]);
  });

  it.each(['admin', 'developer'])('is visible but read-only for %s', async (role) => {
    mockFetch({
      'GET /v1/auth/session': { body: { ...SESSION, memberships: [{ tenant_id: 'ten_A', tenant_name: 'Acme India', role }] } },
      'GET /v1/admin/tenant': { body: TENANT },
    });
    renderApp('/settings/tenant');
    expect(await screen.findByLabelText('Require two-step verification')).toBeDisabled();
    expect(screen.getByText('Only owners can change this.')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Save requirement' })).not.toBeInTheDocument();
  });
});

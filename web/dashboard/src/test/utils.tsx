import type { ReactElement } from 'react';
import { render } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { vi } from 'vitest';
import { AppRoutes, Providers, createQueryClient } from '../App';

export interface MockRequest {
  method: string;
  url: URL;
  headers: Headers;
  body: unknown;
}

export type MockResponse = { status?: number; body?: unknown; headers?: Record<string, string> };
export type Handler = MockResponse | ((req: MockRequest) => MockResponse);

/** A session payload as returned by /v1/auth/session. */
export const SESSION = {
  user: { id: 'usr_1', email: 'ops@merchant.example', mfa_enabled: false },
  memberships: [
    { tenant_id: 'ten_A', tenant_name: 'Acme India', role: 'owner' },
    { tenant_id: 'ten_B', tenant_name: 'Acme EU', role: 'developer' },
  ],
  csrf_token: 'csrf-123',
};

export const EMPTY_LIST = { object: 'list', data: [], has_more: false, next_cursor: null };

/**
 * Installs a fetch mock. Routes are keyed "METHOD /path" (pathname only). Unmatched requests
 * get a 404 envelope. Returns the vi.fn so tests can inspect calls.
 */
export function mockFetch(routes: Record<string, Handler>) {
  const calls: MockRequest[] = [];
  const fn = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost');
    const method = (init?.method ?? 'GET').toUpperCase();
    const headers = new Headers(init?.headers);
    let body: unknown = undefined;
    if (typeof init?.body === 'string') body = JSON.parse(init.body);
    else if (init?.body) body = init.body;
    const req = { method, url, headers, body };
    calls.push(req);
    const h = routes[`${method} ${url.pathname}`];
    const r: MockResponse = h === undefined
      ? { status: 404, body: { error: { type: 'invalid_request_error', code: 'resource_missing', message: `no mock for ${method} ${url.pathname}` } } }
      : typeof h === 'function' ? h(req) : h;
    const status = r.status ?? 200;
    return new Response(status === 204 ? null : JSON.stringify(r.body ?? {}), {
      status,
      headers: { 'Content-Type': 'application/json', ...(r.headers ?? {}) },
    });
  });
  vi.stubGlobal('fetch', fn);
  return { fn, calls };
}

/** Renders the full app (session, routes, lazy pages) at `route`. */
export function renderApp(route: string) {
  const client = createQueryClient();
  client.setDefaultOptions({ queries: { retry: false, staleTime: 0 }, mutations: { retry: false } });
  return render(
    <Providers client={client}>
      <MemoryRouter initialEntries={[route]}>
        <AppRoutes />
      </MemoryRouter>
    </Providers>,
  );
}

export function renderWithProviders(ui: ReactElement, route = '/') {
  const client = createQueryClient();
  client.setDefaultOptions({ queries: { retry: false }, mutations: { retry: false } });
  return render(
    <Providers client={client}>
      <MemoryRouter initialEntries={[route]}>{ui}</MemoryRouter>
    </Providers>,
  );
}

/** Encodes text as the ArrayBuffer browsers put in WebAuthn responses. */
export function buf(text: string): ArrayBuffer {
  const bytes = new TextEncoder().encode(text);
  return bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength) as ArrayBuffer;
}

/** base64url of a text, as the API sends and receives binary WebAuthn values. */
export function b64u(text: string): string {
  return btoa(text).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

/** A navigator.credentials.get() result of an old browser (no toJSON). */
export const ASSERTION_CREDENTIAL = {
  id: b64u('cred-1'),
  rawId: buf('cred-1'),
  type: 'public-key',
  authenticatorAttachment: 'cross-platform',
  response: { clientDataJSON: buf('{"type":"webauthn.get"}'), authenticatorData: buf('auth-data'), signature: buf('sig'), userHandle: null },
  getClientExtensionResults: () => ({}),
};

/** ASSERTION_CREDENTIAL as the API receives it. */
export const ASSERTION_JSON = {
  id: b64u('cred-1'),
  rawId: b64u('cred-1'),
  type: 'public-key',
  authenticatorAttachment: 'cross-platform',
  response: { clientDataJSON: b64u('{"type":"webauthn.get"}'), authenticatorData: b64u('auth-data'), signature: b64u('sig') },
  clientExtensionResults: {},
};

/** A navigator.credentials.create() result of an old browser (no toJSON). */
export const REGISTRATION_CREDENTIAL = {
  id: b64u('cred-new'),
  rawId: buf('cred-new'),
  type: 'public-key',
  authenticatorAttachment: 'platform',
  response: { clientDataJSON: buf('{"type":"webauthn.create"}'), attestationObject: buf('attestation'), getTransports: () => ['internal', 'hybrid'] },
  getClientExtensionResults: () => ({}),
};

export const REGISTRATION_JSON = {
  id: b64u('cred-new'),
  rawId: b64u('cred-new'),
  type: 'public-key',
  authenticatorAttachment: 'platform',
  response: { clientDataJSON: b64u('{"type":"webauthn.create"}'), attestationObject: b64u('attestation'), transports: ['internal', 'hybrid'] },
  clientExtensionResults: {},
};

/** Gives jsdom the WebAuthn API. Returns the navigator.credentials mocks. */
export function mockWebAuthn(impl: { get?: () => Promise<unknown>; create?: () => Promise<unknown> } = {}) {
  const get = vi.fn(impl.get ?? (async () => ASSERTION_CREDENTIAL));
  const create = vi.fn(impl.create ?? (async () => REGISTRATION_CREDENTIAL));
  vi.stubGlobal('PublicKeyCredential', class PublicKeyCredential {});
  Object.defineProperty(window.navigator, 'credentials', { configurable: true, value: { get, create } });
  return { get, create };
}

/** Takes the WebAuthn API away again (a browser without security keys). */
export function unmockWebAuthn(): void {
  vi.unstubAllGlobals();
  Reflect.deleteProperty(window.navigator, 'credentials');
}

/** A 401 mfa_required response for an account with the given methods. */
export function mfaRequired(methods: string[], webauthn?: unknown): MockResponse {
  return {
    status: 401,
    body: {
      error: {
        type: 'authentication_error',
        code: 'mfa_required',
        param: 'totp_code',
        message: 'enter your second factor',
        details: { mfa_methods: methods, ...(webauthn ? { webauthn } : {}) },
      },
    },
  };
}

/** error.details.webauthn of a 401 mfa_required. */
export function requestOptions(challenge: string) {
  return {
    challenge: b64u(challenge),
    rpId: 'localhost',
    timeout: 300000,
    userVerification: 'preferred',
    allowCredentials: [{ type: 'public-key', id: b64u('cred-1'), transports: ['usb'] }],
  };
}

/** The challenges a navigator.credentials.get mock was asked to sign, as base64url. */
export function base64OfChallenge(get: { mock: { calls: unknown[][] } }): string[] {
  return get.mock.calls.map((c) => {
    const { publicKey } = c[0] as { publicKey: { challenge: ArrayBuffer } };
    return b64u(new TextDecoder().decode(publicKey.challenge));
  });
}

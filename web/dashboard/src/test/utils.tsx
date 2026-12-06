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

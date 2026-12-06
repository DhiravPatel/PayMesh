import { describe, expect, it, vi } from 'vitest';
import { ApiClient } from './client';
import { ApiError } from './errors';

type Call = { url: string; init: RequestInit; headers: Headers };

function fakeFetch(responses: Array<{ status: number; body?: unknown; headers?: Record<string, string> }>) {
  const calls: Call[] = [];
  let i = 0;
  const fn = vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
    calls.push({ url: String(url), init: init ?? {}, headers: new Headers(init?.headers) });
    const r = responses[Math.min(i++, responses.length - 1)]!;
    return new Response(r.status === 204 ? null : JSON.stringify(r.body ?? {}), {
      status: r.status,
      headers: { 'Content-Type': 'application/json', ...(r.headers ?? {}) },
    });
  });
  return { fn: fn as unknown as typeof fetch, calls };
}

const reauthError = {
  error: { type: 'permission_error', code: 'reauthentication_required', message: 'Re-authenticate', request_id: 'req_1' },
};

describe('ApiClient', () => {
  it('sends cookies same-origin, context headers, and CSRF only on non-GET', async () => {
    const { fn, calls } = fakeFetch([{ status: 200, body: { ok: 1 } }, { status: 200, body: { ok: 2 } }]);
    const c = new ApiClient('', fn);
    c.csrfToken = 'csrf-abc';
    c.setContext({ tenantId: 'ten_1', environment: 'live' });

    await c.get('/v1/payments', { query: { limit: 5, status: undefined, 'expand[]': ['attempts', 'refunds'] } });
    await c.post('/v1/payments/pay_1/sync', {});

    const [get, post] = calls;
    expect(get!.url).toBe('/v1/payments?limit=5&expand%5B%5D=attempts&expand%5B%5D=refunds');
    expect(get!.init.credentials).toBe('same-origin');
    expect(get!.headers.get('PayMesh-Tenant')).toBe('ten_1');
    expect(get!.headers.get('PayMesh-Environment')).toBe('live');
    expect(get!.headers.get('X-CSRF-Token')).toBeNull();
    expect(get!.headers.get('Idempotency-Key')).toBeNull();

    expect(post!.init.method).toBe('POST');
    expect(post!.init.credentials).toBe('same-origin');
    expect(post!.headers.get('X-CSRF-Token')).toBe('csrf-abc');
    expect(post!.headers.get('Idempotency-Key')).toMatch(/^[0-9a-f-]{36}$/);
    expect(post!.headers.get('Content-Type')).toBe('application/json');
  });

  it('generates a fresh Idempotency-Key per request unless one is supplied', async () => {
    const { fn, calls } = fakeFetch([{ status: 200 }]);
    const c = new ApiClient('', fn);
    await c.post('/v1/x', {});
    await c.post('/v1/x', {});
    await c.post('/v1/x', {}, { idempotencyKey: 'fixed-key' });
    await c.delete('/v1/x/1', { idempotencyKey: 'fixed-key' });
    const keys = calls.map((x) => x.headers.get('Idempotency-Key'));
    expect(keys[0]).not.toBe(keys[1]);
    expect(keys[2]).toBe('fixed-key');
    expect(keys[3]).toBe('fixed-key');
  });

  it('parses the error envelope into ApiError (code, message, param, request_id)', async () => {
    const { fn } = fakeFetch([
      {
        status: 422,
        body: { error: { type: 'invalid_request_error', code: 'refund_amount_exceeds_refundable', message: 'Too much', param: 'amount', request_id: 'req_9' } },
      },
    ]);
    const c = new ApiClient('', fn);
    const err = await c.post('/v1/payments/pay_1/refunds', { amount: 10 }).catch((e: unknown) => e);
    expect(err).toBeInstanceOf(ApiError);
    const e = err as ApiError;
    expect(e.status).toBe(422);
    expect(e.code).toBe('refund_amount_exceeds_refundable');
    expect(e.message).toBe('Too much');
    expect(e.param).toBe('amount');
    expect(e.request_id).toBe('req_9');
  });

  it('falls back to the PayMesh-Request-Id header and a default message for non-JSON errors', async () => {
    const fn = vi.fn(async () => new Response('<html>bad gateway</html>', { status: 502, headers: { 'PayMesh-Request-Id': 'req_hdr' } }));
    const c = new ApiClient('', fn as unknown as typeof fetch);
    const e = (await c.get('/v1/x').catch((x: unknown) => x)) as ApiError;
    expect(e.status).toBe(502);
    expect(e.requestId).toBe('req_hdr');
    expect(e.retryable).toBe(true);
  });

  it('on 403 reauthentication_required asks for re-auth and retries with the SAME idempotency key', async () => {
    const { fn, calls } = fakeFetch([
      { status: 403, body: reauthError },
      { status: 201, body: { id: 'rfd_1', object: 'refund' } },
    ]);
    const c = new ApiClient('', fn);
    c.csrfToken = 'csrf-1';
    const handler = vi.fn(async () => {
      c.csrfToken = 'csrf-2'; // a re-auth may rotate the token; the retry must use the new one
      return true;
    });
    c.reauthHandler = handler;

    const res = await c.post<{ id: string }>('/v1/payments/pay_1/refunds', { amount: 100 });

    expect(res.id).toBe('rfd_1');
    expect(handler).toHaveBeenCalledTimes(1);
    expect(calls).toHaveLength(2);
    const k1 = calls[0]!.headers.get('Idempotency-Key');
    expect(k1).toBeTruthy();
    expect(calls[1]!.headers.get('Idempotency-Key')).toBe(k1);
    expect(calls[1]!.init.body).toBe(calls[0]!.init.body);
    expect(calls[1]!.headers.get('X-CSRF-Token')).toBe('csrf-2');
  });

  it('propagates the 403 when the user cancels re-auth and does not loop', async () => {
    const { fn, calls } = fakeFetch([{ status: 403, body: reauthError }, { status: 403, body: reauthError }]);
    const c = new ApiClient('', fn);
    c.reauthHandler = vi.fn(async () => false);
    const e = (await c.post('/v1/admin/routing_policies/rtp_1/activate', {}).catch((x: unknown) => x)) as ApiError;
    expect(e.isReauthRequired).toBe(true);
    expect(calls).toHaveLength(1);
  });

  it('retries at most once after re-auth', async () => {
    const { fn, calls } = fakeFetch([{ status: 403, body: reauthError }]);
    const c = new ApiClient('', fn);
    c.reauthHandler = vi.fn(async () => true);
    await expect(c.post('/v1/x', {})).rejects.toBeInstanceOf(ApiError);
    expect(calls).toHaveLength(2);
  });

  it('calls the unauthorized handler on 401', async () => {
    const { fn } = fakeFetch([{ status: 401, body: { error: { type: 'authentication_error', code: 'authentication_failed', message: 'Expired' } } }]);
    const c = new ApiClient('', fn);
    const onUnauthorized = vi.fn();
    c.onUnauthorized = onUnauthorized;
    await expect(c.get('/v1/payments')).rejects.toMatchObject({ status: 401 });
    expect(onUnauthorized).toHaveBeenCalledTimes(1);
  });

  it('does not call the unauthorized handler when skipAuthRedirect is set', async () => {
    const { fn } = fakeFetch([{ status: 401 }]);
    const c = new ApiClient('', fn);
    c.onUnauthorized = vi.fn();
    await expect(c.get('/v1/auth/session', { skipAuthRedirect: true })).rejects.toBeInstanceOf(ApiError);
    expect(c.onUnauthorized).not.toHaveBeenCalled();
  });

  it('refreshes the CSRF token on csrf_token_invalid and retries once with the same key', async () => {
    const { fn, calls } = fakeFetch([
      { status: 403, body: { error: { type: 'permission_error', code: 'csrf_token_invalid', message: 'bad csrf' } } },
      { status: 200, body: { user: {}, memberships: [], csrf_token: 'fresh' } },
      { status: 200, body: { ok: true } },
    ]);
    const c = new ApiClient('', fn);
    c.csrfToken = 'stale';
    await c.post('/v1/payments/pay_1/cancel', { reason: 'duplicate' });
    expect(calls.map((x) => `${x.init.method} ${x.url}`)).toEqual([
      'POST /v1/payments/pay_1/cancel',
      'GET /v1/auth/session',
      'POST /v1/payments/pay_1/cancel',
    ]);
    expect(calls[2]!.headers.get('X-CSRF-Token')).toBe('fresh');
    expect(calls[2]!.headers.get('Idempotency-Key')).toBe(calls[0]!.headers.get('Idempotency-Key'));
  });

  it('maps network failures to ApiError network_error', async () => {
    const fn = vi.fn(async () => {
      throw new TypeError('Failed to fetch');
    });
    const c = new ApiClient('', fn as unknown as typeof fetch);
    await expect(c.get('/v1/x')).rejects.toMatchObject({ code: 'network_error', status: 0, retryable: true });
  });

  it('returns undefined for 204', async () => {
    const { fn } = fakeFetch([{ status: 204 }]);
    const c = new ApiClient('', fn);
    await expect(c.post('/v1/auth/logout')).resolves.toBeUndefined();
  });
});

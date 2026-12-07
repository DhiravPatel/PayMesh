import { expect, request } from '@playwright/test';
import type { APIRequestContext, Page } from '@playwright/test';
import { LOCAL_OWNER_EMAIL, LOCAL_PASSWORD } from './constants';
import type { LocalState, Role } from './constants';
import { freshIP, totp, uid } from './fixtures';

/** A signed-in API client of one user. */
export interface UserApi {
  ctx: APIRequestContext;
  post: <T>(path: string, body: unknown, status: number, headers?: Record<string, string>) => Promise<T>;
  patch: <T>(path: string, body: unknown, status: number, headers?: Record<string, string>) => Promise<T>;
}

/** Signs in through the API with a session of its own, so no saved role session is touched. */
export async function signInApi(state: LocalState, email: string, password = LOCAL_PASSWORD): Promise<UserApi> {
  const ctx = await request.newContext({ baseURL: state.baseURL, storageState: { cookies: [], origins: [] }, extraHTTPHeaders: { 'X-Forwarded-For': freshIP() } });
  const r = await ctx.post('/v1/auth/login', { data: { email, password } });
  expect(r.status(), await r.text()).toBe(200);
  const { csrf_token } = (await r.json()) as { csrf_token: string };
  const call =
    (method: 'POST' | 'PATCH') =>
    async <T>(path: string, body: unknown, status: number, headers: Record<string, string> = {}): Promise<T> => {
      const res = await ctx.fetch(path, { method, data: body, headers: { 'X-CSRF-Token': csrf_token, 'Idempotency-Key': uid('idem'), ...headers } });
      const text = await res.text();
      expect(res.status(), `${method} ${path}: ${text}`).toBe(status);
      return (text ? JSON.parse(text) : undefined) as T;
    };
  return { ctx, post: call('POST'), patch: call('PATCH') };
}

/** Invites a dedicated user with this client and accepts for them. Returns the e-mail address. */
export async function inviteUser(state: LocalState, as: UserApi, role: Role, tenantId = state.tenantId): Promise<string> {
  const email = `${uid('user')}@e2e.paymesh.test`;
  const { invite_url } = await as.post<{ invite_url: string }>('/v1/admin/users', { email, role }, 201, { 'PayMesh-Tenant': tenantId });
  const token = new URLSearchParams(new URL(invite_url).hash.slice(1)).get('token');
  const anon = await request.newContext({ baseURL: state.baseURL, storageState: { cookies: [], origins: [] }, extraHTTPHeaders: { 'X-Forwarded-For': freshIP() } });
  const r = await anon.post('/v1/auth/invitations/accept', { data: { token, password: LOCAL_PASSWORD } });
  expect(r.status(), await r.text()).toBe(204);
  await anon.dispose();
  return email;
}

/** A dedicated member of the shared tenant: specs that change passwords or factors use one of these. */
export async function dedicatedUser(state: LocalState, role: Role = 'developer'): Promise<string> {
  const owner = await signInApi(state, LOCAL_OWNER_EMAIL);
  const email = await inviteUser(state, owner, role);
  await owner.ctx.dispose();
  return email;
}

/** Turns on the authenticator app for the client's user; the session becomes verified. Returns the recovery codes. */
export async function enrolTotp(user: UserApi): Promise<string[]> {
  const { secret } = await user.post<{ secret: string }>('/v1/auth/mfa/setup', {}, 200);
  const { recovery_codes } = await user.post<{ recovery_codes: string[] }>('/v1/auth/mfa/enable', { totp_code: totp(secret) }, 200);
  return recovery_codes;
}

export async function passwordStep(page: Page, email: string, password = LOCAL_PASSWORD) {
  await page.getByLabel(/^Email/).fill(email);
  await page.getByLabel(/^Password/).fill(password);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
}

export async function signOut(page: Page) {
  await page.getByRole('button', { name: 'Sign out', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Sign in to your dashboard' })).toBeVisible();
}

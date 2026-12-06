import { randomBytes, createHmac } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import AxeBuilder from '@axe-core/playwright';
import { test as base, expect, request as pwRequest } from '@playwright/test';
import type { APIRequestContext, Page } from '@playwright/test';
import type { LocalState, Role } from './constants';

/**
 * Fixtures of the self-contained suite. Tests built on `test` from this module skip unless the
 * local global setup ran (npm run e2e:local), so `npm run e2e` against a remote server keeps
 * running only the live smoke test.
 */
const dir = process.env.PAYMESH_E2E_LOCAL_DIR;

export function localState(): LocalState | null {
  if (!dir) return null;
  try {
    return JSON.parse(readFileSync(join(dir, 'state.json'), 'utf8')) as LocalState;
  } catch {
    return null;
  }
}

/** Storage state (signed-in session) of a role, for test.use({ storageState: as('finance') }). */
export function as(role: Role): string {
  return dir ? join(dir, `storage-${role}.json`) : '';
}

export function freshIP(): string {
  const b = randomBytes(3);
  return `10.${b.readUInt8(0)}.${b.readUInt8(1)}.${Math.max(1, b.readUInt8(2))}`;
}

export function uid(prefix = 'e2e'): string {
  return `${prefix}-${Date.now().toString(36)}-${randomBytes(3).toString('hex')}`;
}

/** Secret-key API client (test environment) for seeding data. */
export async function secretApi(state: LocalState): Promise<APIRequestContext> {
  return pwRequest.newContext({
    baseURL: state.baseURL,
    extraHTTPHeaders: { Authorization: `Bearer ${state.secretKey}` },
  });
}

export async function apiPost<T = Record<string, unknown>>(api: APIRequestContext, path: string, body: unknown, status = 201): Promise<T> {
  const r = await api.post(path, { data: body, headers: { 'Idempotency-Key': uid('idem') } });
  expect(r.status(), `${path}: ${await r.text()}`).toBe(status);
  return (await r.json()) as T;
}

/** Creates a sandbox UPI intent payment; approve=true drives the sandbox to success. */
export async function sandboxPayment(api: APIRequestContext, page: Page, opts: { amount?: number; approve?: boolean } = {}) {
  const p = await apiPost<{ id: string; status: string; next_action?: { redirect_url?: string; upi_intent?: { url?: string } } & Record<string, unknown> }>(
    api,
    '/v1/payments',
    {
      amount: opts.amount ?? 125000,
      currency: 'INR',
      order_id: uid('ord'),
      payment_method: { type: 'upi', upi: { flow: 'intent' } },
      return_url: 'https://merchant.example/return',
      confirm: true,
    },
  );
  if (opts.approve) await approveSandboxPayment(api, page, p.id);
  return p;
}

/**
 * Approves a pending sandbox payment through the sandbox simulator and advances the clock.
 *
 * The simulator form is posted from the test with the headers a same-origin browser post
 * carries. A real Chromium click on "Approve" is refused today (GAP, see
 * sandbox-simulator.spec.ts): Chromium sends "Origin: null" from no-referrer pages.
 */
export async function approveSandboxPayment(api: APIRequestContext, page: Page, paymentId: string) {
  const r = await api.get(`/v1/payments/${paymentId}`);
  const p = (await r.json()) as { next_action?: Record<string, unknown> };
  const url = findSandboxURL(p.next_action);
  expect(url, `sandbox simulator URL in next_action of ${paymentId}: ${JSON.stringify(p.next_action)}`).toBeTruthy();
  const html = await (await page.context().request.get(url!)).text();
  const token = /name="token" value="([^"]+)"/.exec(html)?.[1];
  expect(token, 'simulator form token').toBeTruthy();
  const post = await page.context().request.post(url!, {
    form: { token: token!.replace(/&#43;/g, '+').replace(/&amp;/g, '&'), action: 'approve' },
    headers: { Origin: new URL(url!).origin, 'Sec-Fetch-Site': 'same-origin' },
    maxRedirects: 0,
  });
  expect(post.status(), await post.text()).toBe(303);
  await expect
    .poll(
      async () => {
        await api.post('/v1/admin/sandbox/clock/advance', { data: { duration: '5s' }, headers: { 'Idempotency-Key': uid('clk') } });
        return ((await (await api.get(`/v1/payments/${paymentId}`)).json()) as { status: string }).status;
      },
      { timeout: 20_000 },
    )
    .toBe('succeeded');
}

export function sandboxURL(nextAction: unknown): string | undefined {
  return findSandboxURL(nextAction);
}

function findSandboxURL(v: unknown): string | undefined {
  if (typeof v === 'string') return /\/sandbox\//.test(v) ? v : undefined;
  if (v && typeof v === 'object') {
    for (const x of Object.values(v)) {
      const u = findSandboxURL(x);
      if (u) return u;
    }
  }
  return undefined;
}

/** RFC 6238 TOTP (SHA-1, 6 digits, 30 s) of a base32 secret at the given step. */
export function totp(secret: string, step = Math.floor(Date.now() / 30_000)): string {
  const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567';
  let bits = '';
  for (const c of secret.replace(/=+$/, '').toUpperCase()) bits += alphabet.indexOf(c).toString(2).padStart(5, '0');
  const key = Buffer.from(bits.match(/.{8}/g)!.map((b) => parseInt(b, 2)));
  const msg = Buffer.alloc(8);
  msg.writeBigUInt64BE(BigInt(step));
  const h = createHmac('sha1', key).update(msg).digest();
  const o = h.readUInt8(h.length - 1) & 0xf;
  const n = h.readUInt32BE(o) & 0x7fffffff;
  return String(n % 1_000_000).padStart(6, '0');
}

/**
 * WCAG 2.2 AA audit of the current page (axe-core rules tagged wcag2a, wcag2aa, wcag21a,
 * wcag21aa, wcag22aa). Fails the test on any violation, listing rule, impact and targets.
 */
export async function expectAccessible(page: Page, what: string) {
  const res = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa']).analyze();
  const summary = res.violations.map(
    (v) => `${v.id} (${v.impact}): ${v.help}\n    ${v.nodes.map((n) => n.target.join(' ')).slice(0, 5).join('\n    ')}`,
  );
  expect(summary, `WCAG 2.2 AA violations on ${what}`).toEqual([]);
}

/** Opens a dashboard path and waits for the page heading. */
export async function openDashboard(page: Page, path: string, heading: string | RegExp) {
  await page.goto(`/dashboard${path}`);
  await expect(page.getByRole('heading', { level: 1, name: heading })).toBeVisible();
}

export const test = base.extend<{ state: LocalState; api: APIRequestContext }>({
  state: [
    async ({}, use) => {
      const s = localState();
      base.skip(!s, 'local E2E deployment not running (npm run e2e:local)');
      await use(s!);
    },
    { auto: true },
  ],
  api: async ({ state }, use) => {
    const api = await secretApi(state);
    await use(api);
    await api.dispose();
  },
  page: async ({ page }, use) => {
    // Every browser context comes from its own client address (see freshIP).
    await page.setExtraHTTPHeaders({ 'X-Forwarded-For': freshIP() });
    await use(page);
  },
});

export { expect };

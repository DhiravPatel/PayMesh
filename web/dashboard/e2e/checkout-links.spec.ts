import { createServer, request as httpRequest } from 'node:http';
import type { AddressInfo } from 'node:net';
import type { Page } from '@playwright/test';
import { dedicatedUser, passwordStep, signInApi } from './support/accounts';
import { apiPost, approveSandboxPayment, expect, expectAccessible, sandboxPayment, test, uid } from './support/fixtures';

// Payment secrets and the browser (ASVS V8.3.1, V13.1.3): a checkout link opens, the address bar
// and the history end up without the secret, and paying works with and without cookies.

interface Session {
  id: string;
  url: string;
  client_secret: string;
}

const newSession = (api: Parameters<typeof apiPost>[0]) =>
  apiPost<Session>(api, '/v1/checkout/sessions', { amount: 125000, currency: 'INR', order_id: uid('ord'), return_url: 'https://merchant.example/return' });

async function payByUPI(page: Page) {
  await page.getByRole('radio', { name: 'UPI', exact: true }).check();
  await page.getByRole('radio', { name: 'Pay with a UPI app on this device' }).check();
  await page.getByRole('button', { name: /^Pay / }).click();
  await expect(page.getByRole('heading', { name: 'Approve in your UPI app' })).toBeVisible();
}

const paymentOf = async (api: Parameters<typeof apiPost>[0], id: string) =>
  ((await (await api.get(`/v1/checkout/sessions/${id}`)).json()) as { payment_id: string }).payment_id;

test('a checkout link leaves no secret in the address bar, history or page cookies visible to scripts', async ({ page, api }) => {
  const cs = await newSession(api);
  const clean = new RegExp(`/checkout/${cs.id}$`);
  await page.goto('/help');
  await page.goto(cs.url);
  await expect(page).toHaveURL(clean);
  await expect(page.getByRole('heading', { name: 'Choose how to pay' })).toBeVisible();
  expect(await page.evaluate(() => document.cookie)).not.toContain('secret');
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Choose how to pay' })).toBeVisible();

  // A second payment in another tab, then back to the first.
  const other = await newSession(api);
  const tab = await page.context().newPage();
  await tab.goto(other.url);
  await expect(tab).toHaveURL(new RegExp(`/checkout/${other.id}$`));
  await tab.close();

  await payByUPI(page);
  await expect(page).toHaveURL(clean);
  await page.goto('/help');
  await page.goBack();
  await expect(page).toHaveURL(clean);
  await expect(page.getByRole('heading', { name: 'Approve in your UPI app' })).toBeVisible();

  // The open page notices the approval by polling and reloads itself at the clean URL.
  await approveSandboxPayment(api, page, await paymentOf(api, cs.id));
  await expect(page.getByRole('heading', { name: 'Payment successful' })).toBeVisible();
  await expect(page).toHaveURL(clean);
  await page.getByRole('button', { name: 'Stay on this page' }).click();
});

test('a page whose cookie was deleted reopens in its tab, and explains itself elsewhere', async ({ page, api, browser }) => {
  const cs = await newSession(api);
  await page.goto(cs.url);
  await expect(page.getByRole('heading', { name: 'Choose how to pay' })).toBeVisible();
  await page.context().clearCookies();
  await page.reload();
  await expect(page.getByRole('heading', { name: 'Choose how to pay' })).toBeVisible();
  await expect(page).toHaveURL(new RegExp(`/checkout/${cs.id}$`));

  const strangers = await browser.newContext();
  const stranger = await strangers.newPage();
  const res = await stranger.goto(`/checkout/${cs.id}`);
  expect(res!.status()).toBe(404);
  await expect(stranger.getByRole('heading', { name: 'Open your payment link again' })).toBeVisible();
  await expectAccessible(stranger, 'checkout page without its cookie');
  await strangers.close();
});

test('a payment link and a payment page open at clean URLs', async ({ page, api }) => {
  const link = await apiPost<{ url: string }>(api, '/v1/payment_links', { amount: 25000, currency: 'INR' });
  await page.goto(link.url);
  await expect(page.getByRole('heading', { name: 'Choose how to pay' })).toBeVisible();
  await expect(page).toHaveURL(/\/checkout\/cs_[^?]+$/);

  const pay = await sandboxPayment(api, page);
  const { checkout_url } = (await (await api.get(`/v1/payments/${pay.id}`)).json()) as { checkout_url: string };
  const poll = page.waitForRequest((r) => r.url().includes(`/checkout/pay/${pay.id}/status`));
  await page.goto(checkout_url);
  await expect(page).toHaveURL(new RegExp(`/checkout/pay/${pay.id}$`));
  expect((await poll).url()).not.toContain('token');
});

test('a browser without cookies can still pay', async ({ page, api, state }) => {
  // Blocking cookies is a browser setting Playwright cannot reach, so a small proxy drops every
  // Set-Cookie: the server sees the same thing, a browser that never returns a cookie.
  const up = new URL(state.baseURL);
  const proxy = createServer((req, res) => {
    const fwd = httpRequest({ host: '127.0.0.1', port: up.port, path: req.url, method: req.method, headers: { ...req.headers, host: up.host } }, (r) => {
      const headers = { ...r.headers };
      delete headers['set-cookie'];
      res.writeHead(r.statusCode!, headers);
      r.pipe(res);
    });
    fwd.on('error', () => res.destroy());
    req.pipe(fwd);
  });
  await new Promise<void>((done) => proxy.listen(0, '127.0.0.1', done));
  try {
    const cs = await newSession(api);
    const url = new URL(cs.url);
    url.hostname = 'localhost';
    url.port = String((proxy.address() as AddressInfo).port);
    await page.goto(url.href);
    await expect(page.getByRole('heading', { name: 'Choose how to pay' })).toBeVisible();
    await expect(page).toHaveURL(/client_secret=.*&cookie_check=1$/);
    await payByUPI(page);
    expect(await page.context().cookies()).toEqual([]);
    await approveSandboxPayment(api, page, await paymentOf(api, cs.id));
    await expect(page.getByRole('heading', { name: 'Payment successful' })).toBeVisible();
  } finally {
    proxy.closeAllConnections();
    proxy.close();
  }
});

test('an owner limits return domains in the dashboard, and payments to other domains are refused', async ({ page, state }) => {
  // A sub-tenant of its own: the shared account keeps accepting every domain.
  const email = await dedicatedUser(state, 'owner');
  const owner = await signInApi(state, email);
  const tenant = await owner.post<{ id: string }>('/v1/admin/tenants', { name: uid('Domains'), country: 'IN', default_currency: 'INR' }, 201);
  await page.goto('/dashboard/settings/tenant');
  await passwordStep(page, email);
  await page.getByRole('banner').getByLabel('Account').selectOption(tenant.id);
  const form = page.getByRole('form', { name: 'Allowed return domains' });
  await form.getByLabel('Allowed return domains').fill('https://shop.example.com/return\n*.example.org');
  await form.getByRole('button', { name: 'Save domains' }).click();
  await expect(form.getByLabel('Allowed return domains')).toHaveValue('shop.example.com\n*.example.org');
  await expect(page.getByText('Allowed return domains saved.')).toBeVisible();
  await expectAccessible(page, 'settings → account');

  const headers = { 'PayMesh-Tenant': tenant.id, 'PayMesh-Environment': 'test' };
  const create = (host: string, status: number) =>
    owner.post<{ error?: { code: string; param: string } }>(
      '/v1/checkout/sessions',
      { amount: 100, currency: 'INR', order_id: uid('ord'), return_url: `https://${host}/return` },
      status,
      headers,
    );
  await create('shop.example.com', 201);
  await create('pay.example.org', 201);
  expect((await create('evil.example', 400)).error).toMatchObject({ code: 'invalid_request', param: 'return_url' });
  await owner.ctx.dispose();
});

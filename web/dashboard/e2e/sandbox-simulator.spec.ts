import type { APIRequestContext, Page } from '@playwright/test';
import { as, expect, sandboxPayment, sandboxURL, test, uid } from './support/fixtures';

// The sandbox simulator is the "provider page" of test payments. These tests click its buttons
// in a real browser, so they also cover the browser's own form-post headers: the simulator page
// must send a real Origin with its forms (it sets Referrer-Policy: same-origin; under the
// server-wide no-referrer, Chromium would post with "Origin: null" and get 403).
test.use({ storageState: as('owner') });

// Clicks "Approve" and follows the customer back: the simulator answers 303 to PayMesh's return
// page for the attempt, which sends the browser on to the merchant's return URL. (The merchant
// site does not exist, so the test waits for the request to it rather than for its page.)
async function approve(page: Page) {
  const toMerchant = page.waitForRequest(/^https:\/\/merchant\.example\/return/);
  const [res] = await Promise.all([
    page.waitForResponse((r) => r.request().method() === 'POST' && /\/sandbox\/upi\/sbx_/.test(r.url())),
    page.getByRole('button', { name: 'Approve' }).click(),
  ]);
  expect(res.status(), 'simulator answer to Approve (403 means the browser posted Origin: null)').toBe(303);
  expect(res.headers()['location']).toMatch(/\/checkout\/return\/att_/);
  await toMerchant;
}

async function expectSucceeded(api: APIRequestContext, paymentId: string) {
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

test('sandbox simulator "Approve" works in a real browser', async ({ page, api }) => {
  const pay = await sandboxPayment(api, page);
  const r = (await (await api.get(`/v1/payments/${pay.id}`)).json()) as { next_action?: unknown };
  await page.goto(sandboxURL(r.next_action)!);
  await approve(page);
  await expectSucceeded(api, pay.id);
});

test('hosted checkout page leads to the simulator in test mode', async ({ page, api }) => {
  const pay = await sandboxPayment(api, page);
  const r = (await (await api.get(`/v1/payments/${pay.id}`)).json()) as { checkout_url?: string; status: string };
  expect(r.status).toBe('requires_customer_action');
  expect(r.checkout_url, 'checkout_url of a payment awaiting the customer').toBeTruthy();

  await page.goto(r.checkout_url!);
  await expect(page.getByText('Test mode: no real money will be moved.')).toBeVisible();
  await page.getByRole('link', { name: 'Open the sandbox simulator' }).click();
  await expect(page).toHaveURL(/\/sandbox\/upi\/sbx_/);
  await approve(page);
  await expectSucceeded(api, pay.id);
});

import { as, expect, sandboxPayment, sandboxURL, test } from './support/fixtures';

// GAP (product defect found by this suite, outside the dashboard): the sandbox simulator page
// is served with Referrer-Policy: no-referrer, so Chromium posts its forms with "Origin: null",
// and internal/api/sandbox.go sameOrigin() rejects "null" ("This form must be submitted from
// the simulator page."). Fix: accept Origin "null" when Sec-Fetch-Site is "same-origin".
// test.fail() keeps the suite green while the defect exists and flags the test once it is fixed.
test.use({ storageState: as('owner') });

test('sandbox simulator "Approve" works in a real browser', async ({ page, api }) => {
  test.fail(true, 'GAP: simulator rejects Chromium form posts (Origin: null); see comment above');
  const pay = await sandboxPayment(api, page);
  const r = (await (await api.get(`/v1/payments/${pay.id}`)).json()) as { next_action?: unknown };
  await page.route('https://merchant.example/**', (route) => route.fulfill({ status: 200, body: 'returned' }));
  await page.goto(sandboxURL(r.next_action)!);
  await page.getByRole('button', { name: 'Approve' }).click();
  await expect(page).toHaveURL(/merchant\.example/, { timeout: 5_000 });
});

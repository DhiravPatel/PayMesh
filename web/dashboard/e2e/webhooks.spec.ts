import { as, expect, expectAccessible, openDashboard, test, uid } from './support/fixtures';

// Phase 8 exit (spec 17.1): webhooks UI (create endpoint, view deliveries).
test.use({ storageState: as('owner') });

test('create a webhook endpoint, send a test event and see the delivery', async ({ page, state }) => {
  await openDashboard(page, '/webhooks', 'Webhooks');
  await expectAccessible(page, 'webhooks');
  await page.getByRole('button', { name: 'Add endpoint' }).click();
  const dialog = page.getByRole('dialog', { name: 'Add webhook endpoint' });
  await expect(dialog).toBeVisible();
  const url = `${state.receiverURL}?e2e=${uid()}`;
  await dialog.getByLabel('Endpoint URL').fill(url);
  await dialog.getByLabel('Description (optional)').fill('E2E receiver');
  await expectAccessible(page, 'add webhook endpoint dialog');
  await dialog.getByRole('button', { name: /Add endpoint|Create/ }).click();

  const secret = page.getByRole('dialog', { name: 'Webhook signing secret' });
  await expect(secret.getByTestId('secret-value')).toHaveText(/^whsec_/);
  await expectAccessible(page, 'webhook secret dialog');
  await secret.getByLabel('I have stored this secret somewhere safe').check();
  await secret.getByRole('button', { name: 'Done' }).click();

  await expect(page).toHaveURL(/\/webhooks\/whe_/);
  await expect(page.getByRole('heading', { level: 1 })).toContainText(url);
  await page.getByRole('button', { name: 'Send test event' }).click();
  const sent = page.waitForResponse((r) => r.url().endsWith('/test') && r.request().method() === 'POST');
  await page.getByRole('dialog', { name: 'Send test event' }).getByRole('button', { name: 'Send test event' }).click();
  expect((await sent).status()).toBe(200);
  const deliveries = page.getByRole('table', { name: 'Webhook deliveries' });
  await expect
    .poll(
      async () => {
        await page.reload();
        // Count only once the list has loaded (table or empty state), not while it is fetching.
        await expect(deliveries.or(page.getByText('No deliveries'))).toBeVisible();
        return deliveries.getByRole('row').count();
      },
      { timeout: 60_000, intervals: [1_000, 2_000, 5_000] },
    )
    .toBeGreaterThan(1);
  await expect(deliveries.getByRole('row').nth(1)).toContainText(/Succeeded/);
  await expectAccessible(page, 'webhook endpoint detail with deliveries');
});

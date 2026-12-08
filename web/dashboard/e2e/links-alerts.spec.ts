import { approveSandboxPayment, as, expect, expectAccessible, openDashboard, test, uid } from './support/fixtures';

test.use({ storageState: as('owner') });

test('a payment link made in the dashboard is paid, listed and deactivated', async ({ page, api, browser }) => {
  await openDashboard(page, '/payment-links', 'Payment links');
  await expectAccessible(page, 'payment links');
  await page.getByRole('button', { name: 'Create link' }).click();
  const dialog = page.getByRole('dialog', { name: 'Create payment link' });
  await dialog.getByLabel(/^Amount/).fill('250');
  await dialog.getByLabel(/^Description/).fill(`Invoice ${uid()}`);
  await expectAccessible(page, 'create payment link dialog');
  await dialog.getByRole('button', { name: 'Create payment link' }).click();

  await expect(page).toHaveURL(/\/payment-links\/plink_/);
  const qr = page.getByRole('img', { name: /QR code/ });
  // The Content-Security-Policy allows it and the browser could draw it.
  await expect.poll(() => qr.evaluate((i: HTMLImageElement) => i.complete && i.naturalWidth > 0)).toBe(true);
  await expectAccessible(page, 'payment link detail');

  const url = (await page.getByText(/^https?:\/\/\S+$/).first().textContent())!;
  const customer = await browser.newPage();
  await customer.goto(url);
  await customer.getByRole('radio', { name: 'UPI', exact: true }).check();
  await customer.getByRole('radio', { name: 'Pay with a UPI app on this device' }).check();
  await customer.getByRole('button', { name: /^Pay / }).click();
  await expect(customer.getByRole('heading', { name: 'Approve in your UPI app' })).toBeVisible();

  await page.reload();
  const payment = page.getByRole('table', { name: 'Payments made through this link' }).getByRole('link');
  await approveSandboxPayment(api, customer, (await payment.textContent())!);
  await expect(customer.getByRole('heading', { name: 'Payment successful' })).toBeVisible();
  await customer.close();

  await page.reload();
  await expect(page.getByRole('row', { name: /Succeeded/ })).toBeVisible();
  await page.getByRole('button', { name: 'Deactivate' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Deactivate link' }).click();
  await expect(page.getByRole('heading', { level: 1 })).toContainText('Inactive');
  await expect(qr).toHaveCount(0);
});

test('an alert channel is added, tested, paused and deleted', async ({ page, state }) => {
  await openDashboard(page, '/alerts', 'Alerts');
  await expectAccessible(page, 'alerts');
  const name = uid('Pager');
  await page.getByRole('button', { name: 'Add channel' }).click();
  const dialog = page.getByRole('dialog', { name: 'Add alert channel' });
  await dialog.getByLabel('Send to').selectOption('webhook');
  await dialog.getByLabel(/^Name/).fill(name);
  await dialog.getByLabel(/^URL/).fill(state.receiverURL);
  await dialog.getByLabel('Every alert').uncheck();
  await dialog.getByLabel('Capture failed').check();
  await expectAccessible(page, 'add alert channel dialog');
  await dialog.getByRole('button', { name: 'Save channel' }).click();

  const secret = page.getByRole('dialog', { name: 'Alert signing secret' });
  await expect(secret.getByTestId('secret-value')).toHaveText(/^whsec_/);
  await secret.getByLabel('I have stored this secret somewhere safe').check();
  await secret.getByRole('button', { name: 'Done' }).click();

  await page.getByRole('button', { name: `Send a test to ${name}` }).click();
  await expect(page.getByText(/accepted the test message/)).toBeVisible();
  await expectAccessible(page, 'alerts with a channel');
  await page.getByRole('button', { name: `Pause ${name}` }).click();
  await page.getByRole('button', { name: `Resume ${name}` }).click();
  await expect(page.getByRole('button', { name: `Pause ${name}` })).toBeVisible();
  await page.getByRole('button', { name: `Delete ${name}` }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Delete channel' }).click();
  await expect(page.getByRole('button', { name: `Delete ${name}` })).toHaveCount(0);
});

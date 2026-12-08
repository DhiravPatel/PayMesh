import { apiPost, as, expect, expectAccessible, openDashboard, test, uid } from './support/fixtures';

test.use({ storageState: as('owner') });

// The sandbox declines debits of amounts ending in 17 and lets the customer pay them with 3-D Secure.
test('a customer approves on the second try and pays a failed subscription charge through its link', async ({ page, api, browser }) => {
  test.setTimeout(90_000);
  const name = uid('Gold');
  const customer = await apiPost<{ id: string }>(api, '/v1/customers', { name: 'Asha Rao', email: 'asha@example.com' });
  const plan = await apiPost<{ id: string }>(api, '/v1/plans', { name, amount: 49917, currency: 'INR', frequency: 'monthly' });
  const sub = await apiPost<{ id: string; checkout_url: string }>(api, '/v1/subscriptions', {
    customer_id: customer.id,
    plan_id: plan.id,
    method: { type: 'upi' },
    max_amount: 60000,
  });

  const shopper = await (await browser.newContext({ storageState: undefined })).newPage();
  await shopper.goto(sub.checkout_url);
  // Declined by mistake: the same link starts again. The page goes on to the provider by itself.
  await shopper.getByRole('button', { name: 'Decline' }).click();
  await expect(shopper.getByText('The last try did not work')).toBeVisible();
  await shopper.goto(sub.checkout_url);
  await shopper.getByRole('button', { name: 'Continue' }).click();
  await shopper.getByRole('button', { name: 'Approve' }).click();

  const charge = async () =>
    ((await (await api.get(`/v1/subscriptions/${sub.id}/charges`)).json()) as { data: { status: string; pay_url?: string }[] }).data[0];
  await expect.poll(async () => (await charge())?.status, { timeout: 45_000 }).toBe('unpaid');
  await openDashboard(page, `/subscriptions/${sub.id}`, name);
  await expect(page.getByRole('button', { name: /Copy payment link/ })).toBeVisible();

  const link = (await charge())!.pay_url!;
  await shopper.goto(link);
  await shopper.getByText('Credit or debit card').click();
  await shopper.getByRole('button', { name: /^Pay/ }).click();
  await shopper.getByRole('button', { name: /approve/i }).click();
  await expect(shopper.getByText('Payment successful')).toBeVisible({ timeout: 20_000 });

  expect((await charge())!.status).toBe('paid');
  await shopper.goto(link);
  await expect(shopper.getByText('This payment is already paid')).toBeVisible();
  await page.reload();
  await expect(page.getByRole('button', { name: 'Pause' })).toBeVisible();

  // The customer's own page: they cancel, and take it back.
  const { manage_url } = (await (await api.get(`/v1/subscriptions/${sub.id}`)).json()) as { manage_url: string };
  await shopper.goto(manage_url);
  await expect(shopper.getByText('Your subscription is active.')).toBeVisible();
  await expectAccessible(shopper, 'subscription page');
  await shopper.getByRole('link', { name: 'Receipt' }).click();
  await expect(shopper.getByText('not a tax invoice')).toBeVisible();
  await expect(shopper.getByRole('button', { name: 'Print or save as PDF' })).toBeVisible();
  await shopper.goBack();
  await shopper.getByText('Cancel subscription').click();
  await shopper.getByRole('button', { name: 'Yes, cancel my subscription' }).click();
  await expect(shopper.getByText(/It ends on/)).toBeVisible();
  await page.reload();
  await expect(page.getByRole('button', { name: 'Undo cancellation' })).toBeVisible();
  await shopper.getByRole('button', { name: 'Keep my subscription' }).click();
  await expect(shopper.getByText('Next payment')).toBeVisible();
  await shopper.context().close();
});

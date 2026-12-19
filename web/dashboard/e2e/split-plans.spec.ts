import { apiPost, as, expect, expectAccessible, openDashboard, test, uid } from './support/fixtures';

test.use({ storageState: as('owner') });

test('a subscription is split when it is created in the dashboard, and its plan is edited and ended', async ({ page, api, browser }) => {
  test.setTimeout(90_000);
  const seller = uid('Seller');
  const recipient = await apiPost<{ id: string }>(api, '/v1/transfer_recipients', { provider_account_id: uid('acc'), name: seller });
  const customer = await apiPost<{ id: string }>(api, '/v1/customers', { name: 'Asha Rao', email: 'asha@example.com' });
  const name = uid('Pottery club');
  await apiPost(api, '/v1/plans', { name, amount: 50000, currency: 'INR', frequency: 'monthly' });

  await openDashboard(page, '/subscriptions', 'Subscriptions');
  await page.getByRole('button', { name: 'Create subscription' }).click();
  const create = page.getByRole('dialog');
  await create.getByLabel(/Customer ID/).fill(customer.id);
  const plan = await create.getByRole('option', { name: new RegExp(name) }).getAttribute('value');
  await create.getByLabel(/^Plan/).selectOption(plan!);
  await create.getByLabel('Split each payment').check();
  await create.getByLabel(/^Recipient/).selectOption(recipient.id);
  await create.getByLabel(/^Percent/).fill('80');
  await create.getByRole('button', { name: 'Create subscription' }).click();

  const split = page.getByRole('region', { name: 'Split plan' });
  await expect(split.getByText(/80% \(.*400\.00\)/)).toBeVisible();
  await expect(split.getByText(seller)).toBeVisible();
  await expectAccessible(page, 'subscription with a split plan');

  // The customer approves, and the first debit carries the plan.
  const id = page.url().split('/').pop()!;
  const sub = (await (await api.get(`/v1/subscriptions/${id}`)).json()) as { checkout_url: string };
  const shopper = await (await browser.newContext({ storageState: undefined })).newPage();
  await shopper.goto(sub.checkout_url);
  await shopper.getByRole('button', { name: 'Approve' }).click();
  const paymentOf = async () =>
    ((await (await api.get(`/v1/subscriptions/${id}/charges`)).json()) as { data: { status: string; payment_id?: string }[] }).data[0];
  await expect.poll(async () => (await paymentOf())?.status, { timeout: 45_000 }).toBe('paid');
  const carried = (await (await api.get(`/v1/payments/${(await paymentOf())!.payment_id}/transfer_plan`)).json()) as { transfers: unknown };
  expect(carried.transfers).toEqual([{ recipient_id: recipient.id, percent: 80 }]);

  await split.getByRole('button', { name: 'Edit split plan' }).click();
  const edit = page.getByRole('dialog', { name: 'Edit split plan' });
  await expectAccessible(page, 'split plan dialog');
  await edit.getByLabel(/^Percent/).fill('62.5');
  await edit.getByRole('button', { name: 'Save split plan' }).click();
  await expect(split.getByText(/62\.5%/)).toBeVisible();

  await split.getByRole('button', { name: 'Stop splitting' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Stop splitting' }).click();
  await expect(split.getByText(/Payments are not split/)).toBeVisible();
});

test('the orders of a payment page are split', async ({ page, api, browser }) => {
  test.setTimeout(90_000);
  const seller = uid('Artist');
  const recipient = await apiPost<{ id: string }>(api, '/v1/transfer_recipients', { provider_account_id: uid('acc'), name: seller });
  const title = uid('Workshop');
  const made = await apiPost<{ id: string; url: string }>(api, '/v1/payment_pages', {
    title, currency: 'INR', items: [{ name: 'Place', amount: 150000, required: true }], customer_fields: { name: 'required' },
  });
  await openDashboard(page, `/payment-pages/${made.id}`, title);
  const split = page.getByRole('region', { name: 'Split plan' });
  await split.getByRole('button', { name: 'Split payments' }).click();
  const dialog = page.getByRole('dialog', { name: 'Split payments' });
  await dialog.getByLabel(/^Recipient/).selectOption(recipient.id);
  await dialog.getByLabel(/^Percent/).fill('12.5');
  await dialog.getByRole('button', { name: 'Save split plan' }).click();
  await expect(split.getByText('12.5%')).toBeVisible();
  await expectAccessible(page, 'payment page with a split plan');

  const shopper = await (await browser.newContext({ storageState: undefined })).newPage();
  await shopper.goto(made.url);
  await shopper.getByLabel(/name/i).first().fill('Asha Rao');
  await shopper.getByRole('button', { name: /Continue to payment/ }).click();
  await shopper.waitForURL(/checkout/);
  await shopper.getByText('Credit or debit card').click();
  await shopper.getByRole('button', { name: /^Pay/ }).click();
  const payment = async () => ((await (await api.get('/v1/payments?limit=1')).json()) as { data: { id: string; status: string; amount: number }[] }).data[0];
  await expect.poll(async () => (await payment())?.amount, { timeout: 20_000 }).toBe(150000);
  const carried = (await (await api.get(`/v1/payments/${(await payment())!.id}/transfer_plan`)).json()) as { transfers: unknown };
  expect(carried.transfers).toEqual([{ recipient_id: recipient.id, percent: 12.5 }]);
});

test('each item of a page is split its own way, and a split link is changed', async ({ page, api, browser }) => {
  test.setTimeout(90_000);
  const [potter, weaver] = [uid('Potter'), uid('Weaver')];
  const recipient = async (name: string) => (await apiPost<{ id: string }>(api, '/v1/transfer_recipients', { provider_account_id: uid('acc'), name })).id;
  const [pot, shawl] = [await recipient(potter), await recipient(weaver)];
  const title = uid('Fair');
  const made = await apiPost<{ id: string; url: string }>(api, '/v1/payment_pages', {
    title,
    currency: 'INR',
    items: [{ name: 'Pot', amount: 10000, required: true }, { name: 'Shawl', amount: 30000, required: true }],
    customer_fields: { name: 'required' },
  });
  await openDashboard(page, `/payment-pages/${made.id}/edit`, 'Edit payment page');
  for (const [i, id, percent] of [[1, pot, '90'], [2, shawl, '80']] as const) {
    const item = page.getByRole('group', { name: `Item ${i}`, exact: true });
    await item.getByLabel(/^Split this item/).check();
    await item.getByLabel(/^Recipient/).selectOption(id);
    await item.getByLabel(/^Percent/).fill(percent);
  }
  await expectAccessible(page, 'payment page editor with items split');
  await page.getByRole('button', { name: 'Save changes' }).click();
  const items = page.getByRole('region', { name: 'Items' });
  await expect(items.getByText(`90% to ${potter}`)).toBeVisible();
  await expect(items.getByText(`80% to ${weaver}`)).toBeVisible();

  const shopper = await (await browser.newContext({ storageState: undefined })).newPage();
  await shopper.goto(made.url);
  await shopper.getByLabel(/name/i).first().fill('Asha Rao');
  await shopper.getByRole('button', { name: /Continue to payment/ }).click();
  await shopper.waitForURL(/checkout/);
  await shopper.getByText('Credit or debit card').click();
  await shopper.getByRole('button', { name: /^Pay/ }).click();
  const payment = async () => ((await (await api.get('/v1/payments?limit=1')).json()) as { data: { id: string; amount: number }[] }).data[0];
  await expect.poll(async () => (await payment())?.amount, { timeout: 20_000 }).toBe(40000);
  const carried = (await (await api.get(`/v1/payments/${(await payment())!.id}/transfer_plan`)).json()) as { transfers: unknown };
  expect(carried.transfers).toEqual([{ recipient_id: pot, amount: 9000 }, { recipient_id: shawl, amount: 24000 }]);

  const link = await apiPost<{ id: string }>(api, '/v1/payment_links', { amount: 50000, currency: 'INR', description: uid('Lamp') });
  await openDashboard(page, `/payment-links/${link.id}`, /500\.00/);
  const split = page.getByRole('region', { name: 'Split plan' });
  await split.getByRole('button', { name: 'Split payments' }).click();
  const dialog = page.getByRole('dialog', { name: 'Split payments' });
  await dialog.getByLabel(/^Recipient/).selectOption(pot);
  await dialog.getByLabel('Split by').selectOption('amount');
  await dialog.getByLabel(/^Amount/).fill('200');
  await dialog.getByRole('button', { name: 'Save split plan' }).click();
  await expect(split.getByText(/200\.00/)).toBeVisible();
  await split.getByRole('button', { name: 'Stop splitting' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Stop splitting' }).click();
  await expect(split.getByText(/Payments of this link are not split/)).toBeVisible();
});

import { signInApi } from './support/accounts';
import { LOCAL_OWNER_EMAIL } from './support/constants';
import { as, expect, expectAccessible, openDashboard, sandboxPayment, test } from './support/fixtures';

// An owner sets up invoices, makes the invoice of a payment and opens the customer's page. Invoices are
// made one by one here, so the other specs' payments get none.
test.use({ storageState: as('owner') });

test('an invoice made in the dashboard, and the customer’s printable page', async ({ page, api, state }) => {
  const owner = await signInApi(state, LOCAL_OWNER_EMAIL);
  const invoicing = {
    legal_name: 'E2E Traders Pvt Ltd',
    address: { line1: '1 MG Road', city: 'Bengaluru', state: 'KA', postal_code: '560001', country: 'IN' },
    tax_id: '29AAGCB7383J1Z4',
    tax_rate: 1800,
    code: '998314',
  };
  await owner.patch('/v1/admin/tenant', { settings: { invoicing } }, 200);
  await owner.ctx.dispose();
  const p = await sandboxPayment(api, page, { amount: 118000, approve: true });

  await openDashboard(page, `/payments/${p.id}`, /1,180\.00/);
  await page.getByRole('button', { name: 'Create invoice' }).click();
  const dialog = page.getByRole('dialog', { name: 'Create invoice' });
  await dialog.getByLabel('Buyer name').fill('Ravi Kumar');
  await dialog.getByLabel('Place of supply (optional)').selectOption('27');
  await expectAccessible(page, 'create invoice dialog');
  await dialog.getByRole('button', { name: 'Create invoice' }).click();
  await page.getByRole('link', { name: /Tax invoice INV-\d{4}-\d{5}/ }).click();
  await expect(page.getByRole('heading', { level: 1, name: /INV-\d{4}-\d{5}/ })).toBeVisible();
  await expect(page.getByRole('row', { name: 'IGST 18% ₹180.00' })).toBeVisible();
  await expectAccessible(page, 'invoice detail');

  await page.getByRole('button', { name: 'Show buyer details' }).click();
  const url = await page.getByRole('region', { name: 'Customer’s page' }).locator('.mono').innerText();
  const other = await page.context().browser()!.newContext();
  const customer = await other.newPage();
  await customer.goto(url);
  await expect(customer.getByRole('heading', { level: 1, name: 'Tax invoice' })).toBeVisible();
  await expect(customer.getByText('Maharashtra (27)')).toBeVisible();
  await expect(customer.getByText('29AAGCB7383J1Z4')).toBeVisible();
  await expectAccessible(customer, 'customer invoice page');
  await other.close();
});

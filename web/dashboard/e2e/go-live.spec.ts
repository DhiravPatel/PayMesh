import { as, expect, expectAccessible, openDashboard, test } from './support/fixtures';

test.describe('owner', () => {
  test.use({ storageState: as('owner') });

  test('the go-live report reads the real server and links to each fix', async ({ page }) => {
    await openDashboard(page, '/go-live', 'Ready to go live?');
    // The e2e server runs in development mode on a local address: it is not ready.
    await expect(page.getByText(/Not ready for real payments yet/)).toBeVisible();
    const server = page.getByRole('region', { name: 'This server' });
    await expect(server.getByRole('row', { name: /Production mode.*Must fix/ })).toBeVisible();
    await expect(server.getByRole('row', { name: /Public address.*Must fix/ })).toBeVisible();
    await expectAccessible(page, 'go live');

    const security = page.getByRole('region', { name: 'Security' });
    await expect(security.getByRole('row', { name: /Two-step verification/ })).toBeVisible();
    await page.getByRole('region', { name: 'Operations' }).getByRole('row', { name: /Alerts/ }).getByRole('link', { name: 'Open' }).click();
    await expect(page.getByRole('heading', { level: 1, name: 'Alerts' })).toBeVisible();
  });
});

test.describe('support', () => {
  test.use({ storageState: as('support') });

  test('a role that does not run the account is told so', async ({ page }) => {
    await page.goto('/dashboard/go-live');
    await expect(page.getByRole('alert')).toContainText('cannot read the go-live report');
  });
});

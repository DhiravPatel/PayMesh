import type { Locator, Page } from '@playwright/test';
import { LOCAL_PASSWORD, ROLES } from './support/constants';
import type { Role } from './support/constants';
import { as, expect, expectAccessible, freshIP, openDashboard, test, uid } from './support/fixtures';

// Phase 8 exit (spec 17.1): users/roles — invite a user with a role; that user sees only the
// UI their role permits (spec 09 §9.4, mirrored in src/lib/permissions.ts).

/** Controls gated by a permission, the page that shows them and whether each role may use them (test mode). */
const CONTROLS: { page: string; heading: string; control: (p: Page) => Locator; roles: Role[] }[] = [
  { page: '/providers', heading: 'Providers', control: (p) => p.getByRole('link', { name: 'Add connection' }), roles: ['owner', 'admin', 'developer'] },
  { page: '/routing', heading: 'Routing', control: (p) => p.getByRole('link', { name: 'New policy' }), roles: ['owner', 'admin', 'developer'] },
  { page: '/webhooks', heading: 'Webhooks', control: (p) => p.getByRole('button', { name: 'Add endpoint' }), roles: ['owner', 'admin', 'developer'] },
  { page: '/alerts', heading: 'Alerts', control: (p) => p.getByRole('button', { name: 'Add channel' }), roles: ['owner', 'admin', 'developer'] },
  { page: '/payment-links', heading: 'Payment links', control: (p) => p.getByRole('button', { name: 'Create link' }), roles: ['owner', 'admin', 'developer', 'finance'] },
  { page: '/developers/api-keys', heading: 'Developers', control: (p) => p.getByRole('button', { name: 'Create API key' }), roles: ['owner', 'admin', 'developer'] },
  { page: '/settings/users', heading: 'Settings', control: (p) => p.getByRole('button', { name: 'Invite user' }), roles: ['owner', 'admin'] },
];

for (const role of ROLES) {
  test.describe(`as ${role}`, () => {
    test.use({ storageState: as(role) });
    test(`${role} sees only the controls the RBAC matrix grants`, async ({ page }) => {
      for (const c of CONTROLS) {
        await openDashboard(page, c.page, c.heading);
        // Let the list queries settle so a control that would appear has appeared.
        await page.waitForLoadState('networkidle');
        await expect(c.control(page), `${role} on ${c.page}`).toHaveCount(c.roles.includes(role) ? 1 : 0);
      }
    });
  });
}

test.describe('invitation', () => {
  test.use({ storageState: as('owner') });
  test('owner invites a finance user who accepts and sees only permitted UI', async ({ page, browser, state }) => {
    await openDashboard(page, '/settings/users', 'Settings');
    await expectAccessible(page, 'users & roles');
    const email = `${uid('finance')}@e2e.paymesh.test`;
    await page.getByRole('button', { name: 'Invite user' }).click();
    const dialog = page.getByRole('dialog', { name: 'Invite user' });
    await dialog.getByLabel(/^Email/).fill(email);
    await dialog.getByLabel('Role').selectOption('finance');
    await expectAccessible(page, 'invite user dialog');
    await dialog.getByRole('button', { name: 'Send invitation' }).click();

    const link = page.getByRole('dialog', { name: 'Invitation link' });
    const inviteURL = (await link.getByTestId('secret-value').textContent())!.trim();
    expect(inviteURL).toMatch(/\/dashboard\/accept-invite#token=/);
    await expectAccessible(page, 'invitation link dialog');
    await link.getByLabel('I have stored this secret somewhere safe').check();
    await link.getByRole('button', { name: 'Done' }).click();
    await expect(page.getByRole('row').filter({ hasText: email })).toContainText('Invited');

    // The invitee opens the link in their own browser.
    const ctx = await browser.newContext({
      baseURL: state.baseURL,
      storageState: { cookies: [], origins: [] }, // not the owner's session
      extraHTTPHeaders: { 'X-Forwarded-For': freshIP() },
    });
    const invitee = await ctx.newPage();
    await invitee.goto(inviteURL);
    await expect(invitee.getByRole('heading', { name: 'Accept your invitation' })).toBeVisible();
    await expect(invitee).not.toHaveURL(/token=/); // the token leaves the address bar
    await expectAccessible(invitee, 'accept invitation page');
    await invitee.getByLabel(/^New password/).fill(LOCAL_PASSWORD);
    await invitee.getByLabel(/^Confirm password/).fill(LOCAL_PASSWORD);
    await invitee.getByRole('button', { name: 'Set password' }).click();
    await expect(invitee.getByRole('status').filter({ hasText: 'Your password is set' })).toBeVisible();
    await invitee.getByRole('link', { name: 'Go to sign in' }).click();
    await invitee.getByLabel(/^Email/).fill(email);
    await invitee.getByLabel(/^Password/).fill(LOCAL_PASSWORD);
    await invitee.getByRole('button', { name: 'Sign in', exact: true }).click();
    await expect(invitee.getByRole('navigation', { name: 'Main' })).toBeVisible();

    // Finance: no connection, routing, webhook, key or user management controls…
    for (const c of CONTROLS) {
      await openDashboard(invitee, c.page, c.heading);
      await invitee.waitForLoadState('networkidle');
      await expect(c.control(invitee), `finance on ${c.page}`).toHaveCount(c.roles.includes('finance') ? 1 : 0);
    }
    // …and the server refuses the action anyway.
    const csrf = await invitee.evaluate(async () => ((await (await fetch('/v1/auth/session')).json()) as { csrf_token: string }).csrf_token);
    const status = await invitee.evaluate(
      async (t) =>
        (
          await fetch('/v1/admin/webhook_endpoints', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': t, 'Idempotency-Key': crypto.randomUUID() },
            body: JSON.stringify({ url: 'https://example.com/hook', events: ['payment.*'] }),
          })
        ).status,
      csrf,
    );
    expect(status).toBe(403);
    await ctx.close();

    // The owner sees the member as active.
    await page.reload();
    await expect(page.getByRole('row').filter({ hasText: email })).toContainText('Active');
  });
});

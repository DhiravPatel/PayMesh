import { request } from '@playwright/test';
import { LOCAL_OWNER_EMAIL, LOCAL_PASSWORD } from './support/constants';
import { as, expect, expectAccessible, freshIP, test, totp, uid } from './support/fixtures';

// Phase 8 exit (spec 17.1): Playwright suite — sign in (keyboard only, wrong password, MFA).

test('sign in with the keyboard only; sign-in page meets WCAG 2.2 AA', async ({ page }) => {
  await page.goto('/dashboard/payments');
  await expect(page.getByRole('heading', { name: 'Sign in to your dashboard' })).toBeVisible();
  await expectAccessible(page, 'sign-in page');

  // Email has initial focus; Tab moves Email → Password → Show password → Sign in.
  await expect(page.getByLabel(/^Email/)).toBeFocused();
  await page.keyboard.type(LOCAL_OWNER_EMAIL);
  await page.keyboard.press('Tab');
  await expect(page.getByLabel(/^Password/)).toBeFocused();
  await page.keyboard.type('not-the-password!');
  await page.keyboard.press('Enter');
  await expect(page.getByRole('alert')).toHaveText('Incorrect email or password.');
  await expectAccessible(page, 'sign-in page with an error');

  await page.getByLabel(/^Password/).focus();
  await page.keyboard.press('ControlOrMeta+a');
  await page.keyboard.type(LOCAL_PASSWORD);
  await page.keyboard.press('Tab');
  const toggle = page.getByRole('button', { name: 'Show password' });
  await expect(toggle).toBeFocused();
  await expect(toggle).toHaveAttribute('aria-pressed', 'false');
  await page.keyboard.press('Tab');
  await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeFocused();
  await page.keyboard.press('Enter');

  // Returns to the page that asked for sign-in.
  await expect(page.getByRole('heading', { level: 1, name: 'Payments' })).toBeVisible();
  // The first Tab reaches the skip link, which moves focus past the navigation.
  await page.keyboard.press('Tab');
  const skip = page.getByRole('link', { name: 'Skip to main content' });
  await expect(skip).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(page).toHaveURL(/#main$/);
});

test('a user with TOTP enabled must enter the authenticator code', async ({ page, state }) => {
  // Invite and enrol a dedicated user through the API (the owner's saved session).
  const owner = await request.newContext({ baseURL: state.baseURL, storageState: as('owner') });
  const csrf = ((await (await owner.get('/v1/auth/session')).json()) as { csrf_token: string }).csrf_token;
  const email = `${uid('mfa')}@e2e.paymesh.test`;
  const inv = await owner.post('/v1/admin/users', {
    data: { email, role: 'developer' },
    headers: { 'X-CSRF-Token': csrf, 'Idempotency-Key': uid('inv') },
  });
  expect(inv.status(), await inv.text()).toBe(201);
  const token = decodeURIComponent(new URL(((await inv.json()) as { invite_url: string }).invite_url).hash.slice('#token='.length));
  await owner.dispose();

  const u = await request.newContext({ baseURL: state.baseURL, extraHTTPHeaders: { 'X-Forwarded-For': freshIP() } });
  expect((await u.post('/v1/auth/invitations/accept', { data: { token, password: LOCAL_PASSWORD } })).status()).toBe(204);
  const login = await u.post('/v1/auth/login', { data: { email, password: LOCAL_PASSWORD } });
  expect(login.status()).toBe(200);
  const ucsrf = ((await login.json()) as { csrf_token: string }).csrf_token;
  const setup = await u.post('/v1/auth/mfa/setup', { data: {}, headers: { 'X-CSRF-Token': ucsrf } });
  expect(setup.status(), await setup.text()).toBe(200);
  const { secret } = (await setup.json()) as { secret: string };
  const step = Math.floor(Date.now() / 30_000);
  const en = await u.post('/v1/auth/mfa/enable', { data: { totp_code: totp(secret, step) }, headers: { 'X-CSRF-Token': ucsrf } });
  expect(en.status(), await en.text()).toBeLessThan(300);
  await u.dispose();

  await page.goto('/dashboard/');
  await page.getByLabel(/^Email/).fill(email);
  await page.getByLabel(/^Password/).fill(LOCAL_PASSWORD);
  await page.getByRole('button', { name: 'Sign in', exact: true }).click();
  const code = page.getByLabel(/Authenticator code/);
  await expect(code).toBeVisible();
  await expectAccessible(page, 'sign-in MFA step');
  // The enrolment consumed the current step; the next one is within the accepted window.
  await code.fill(totp(secret, step + 1));
  await page.getByRole('button', { name: 'Verify and sign in' }).click();
  await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
});

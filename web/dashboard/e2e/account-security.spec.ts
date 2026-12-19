import { dedicatedUser, enrolTotp, inviteUser, passwordStep, signInApi, signOut } from './support/accounts';
import { LOCAL_PASSWORD } from './support/constants';
import { expect, expectAccessible, openDashboard, test, totp, uid } from './support/fixtures';
import { waitForMail } from './support/mail';

// Account security (spec 09 §9.5): security keys, recovery codes, password reset by e-mail and
// the two-step verification requirement. Every test uses users of its own; the requirement is
// set on a sub-tenant of its own, so the shared role users are never affected.

test('register a security key, then sign in with the password and the key', async ({ page, state }) => {
  const email = await dedicatedUser(state);
  const cdp = await page.context().newCDPSession(page);
  await cdp.send('WebAuthn.enable');
  await cdp.send('WebAuthn.addVirtualAuthenticator', {
    options: { protocol: 'ctap2', transport: 'usb', hasResidentKey: false, hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true },
  });

  await page.goto('/dashboard/settings/security');
  await passwordStep(page, email);
  await page.getByRole('button', { name: 'Add security key' }).click();
  const dialog = page.getByRole('dialog', { name: 'Add a security key' });
  await dialog.getByLabel(/^Name/).fill('Virtual key');
  await expectAccessible(page, 'add security key dialog');
  await dialog.getByRole('button', { name: 'Add security key' }).click();

  // The first second factor comes with recovery codes.
  const codes = page.getByRole('dialog', { name: 'Save your recovery codes' });
  await expect(codes.getByTestId('recovery-codes').getByRole('listitem')).toHaveCount(10);
  await expectAccessible(page, 'recovery codes dialog');
  const download = page.waitForEvent('download');
  await codes.getByRole('button', { name: 'Download .txt' }).click();
  expect((await download).suggestedFilename()).toBe('paymesh-recovery-codes.txt');
  await codes.getByLabel('I have saved my recovery codes').check();
  await codes.getByRole('button', { name: 'Done' }).click();
  await expect(page.getByRole('row').filter({ hasText: 'Virtual key' })).toContainText('Never');
  await expectAccessible(page, 'settings → security');

  await signOut(page);
  await passwordStep(page, email);
  const key = page.getByRole('button', { name: 'Use your security key' });
  await expect(key).toBeFocused();
  await expectAccessible(page, 'sign-in security key step');
  await key.click();
  await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
  await openDashboard(page, '/settings/security', 'Settings');
  await expect(page.getByRole('row').filter({ hasText: 'Virtual key' })).not.toContainText('Never');
});

test('a recovery code signs in once', async ({ page, state }) => {
  const email = await dedicatedUser(state);
  const user = await signInApi(state, email);
  const [code] = await enrolTotp(user);
  await user.ctx.dispose();

  const useCode = async () => {
    await passwordStep(page, email);
    await page.getByRole('button', { name: 'Use a recovery code' }).click();
    // Case and separators do not matter.
    await page.getByLabel(/^Recovery code/).fill(code!.toLowerCase().replaceAll('-', ' '));
    await page.getByRole('button', { name: 'Verify and sign in' }).click();
  };
  await page.goto('/dashboard/settings/security');
  await useCode();
  await expect(page.getByTestId('codes-remaining')).toHaveText('9 unused codes');
  await signOut(page);
  await useCode();
  await expect(page.getByRole('alert')).toContainText('That recovery code did not work.');
});

test('reset a forgotten password from the e-mailed link', async ({ page, state }) => {
  const email = await dedicatedUser(state);
  const newPassword = `${uid('fresh')} lantern orbit`;

  await page.goto('/dashboard/login');
  await page.getByRole('link', { name: 'Forgot your password?' }).click();
  await expect(page.getByRole('heading', { name: 'Reset your password' })).toBeVisible();
  await page.getByLabel(/^Email/).fill(email);
  await expectAccessible(page, 'forgot password page');
  await page.getByRole('button', { name: 'Send reset link' }).click();
  await expect(page.getByRole('status').filter({ hasText: 'If an account exists for that address' })).toBeVisible();

  const mail = await waitForMail(email, /reset/i);
  const link = /https?:\/\/\S+\/dashboard\/reset-password#token=\S+/.exec(mail.text)?.[0];
  expect(link, mail.text).toBeTruthy();
  const reset = async () => {
    await page.goto(link!);
    await expect(page.getByRole('heading', { name: 'Choose a new password' })).toBeVisible();
    await expect(page).not.toHaveURL(/token=/);
    await page.getByLabel(/^New password/).fill(newPassword);
    await page.getByLabel(/^Confirm new password/).fill(newPassword);
    await expectAccessible(page, 'reset password page');
    await page.getByRole('button', { name: 'Set new password' }).click();
  };
  await reset();
  await expect(page.getByRole('status').filter({ hasText: 'Your password has been reset.' })).toBeVisible();
  await passwordStep(page, email, LOCAL_PASSWORD);
  await expect(page.getByRole('alert')).toHaveText('Incorrect email or password.');
  await passwordStep(page, email, newPassword);
  await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();

  // The link works once.
  await signOut(page);
  await reset();
  await expect(page.getByRole('alert')).toContainText('expired or was already used');
});

test('a member of an account that requires two-step verification sets it up before anything else', async ({ page, state }) => {
  // A dedicated owner with a verified factor creates a sub-tenant, requires two-step
  // verification there and invites a member to it.
  const admin = await signInApi(state, await dedicatedUser(state, 'owner'));
  await enrolTotp(admin);
  const name = uid('Strict');
  const tenant = await admin.post<{ id: string }>('/v1/admin/tenants', { name, country: 'IN', default_currency: 'INR' }, 201);
  await admin.patch('/v1/admin/tenant', { settings: { require_mfa: 'all' } }, 200, { 'PayMesh-Tenant': tenant.id });
  const email = await inviteUser(state, admin, 'developer', tenant.id);
  await admin.ctx.dispose();

  await page.goto('/dashboard/payments');
  await passwordStep(page, email);
  await expect(page.getByRole('heading', { name: 'Set up two-step verification' })).toBeVisible();
  await expect(page.getByText(`${name} requires two-step verification for everyone.`)).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Main' })).toHaveCount(0);
  await expectAccessible(page, 'two-step verification gate');
  expect((await page.request.get('/v1/payments')).status()).toBe(403);

  await page.getByRole('button', { name: /^Authenticator app/ }).click();
  const secret = (await page.locator('.secret-box code').textContent())!.trim();
  await expectAccessible(page, 'two-step verification gate: authenticator app');
  await page.getByLabel(/^Authenticator code/).fill(totp(secret));
  await page.getByRole('button', { name: 'Turn on' }).click();
  await expect(page.getByRole('heading', { name: 'Save your recovery codes' })).toBeVisible();
  await page.getByLabel('I have saved my recovery codes').check();
  await page.getByRole('button', { name: 'Continue to the dashboard' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Payments' })).toBeVisible();
});

test('an expired session: the user signs in over the page, keeps what they typed, and the save goes through', async ({ page, state }) => {
  const email = await dedicatedUser(state, 'admin');
  await page.goto('/dashboard/login');
  await passwordStep(page, email, LOCAL_PASSWORD);
  await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible();
  await page.goto('/dashboard/settings');
  const name = page.getByLabel(/^Account name/);
  const before = await name.inputValue();
  await name.fill(`${before} 2`);
  await page.context().clearCookies({ name: /paymesh_session/ });
  await page.getByRole('button', { name: 'Save settings' }).click();
  const dialog = page.getByRole('dialog', { name: 'Sign in again' });
  await expect(dialog).toContainText(email);
  await expectAccessible(page, 'sign in again');
  await page.keyboard.press('Escape');
  await page.keyboard.press('Escape');
  await dialog.getByLabel(/^Password/).fill(LOCAL_PASSWORD);
  await dialog.getByRole('button', { name: 'Sign in', exact: true }).click();
  await expect(page.getByText('Settings saved.')).toBeVisible();
  await name.fill(before);
  await page.getByRole('button', { name: 'Save settings' }).click();
  await expect(page.getByRole('button', { name: 'Save settings' })).toBeDisabled();

  // Links in alerts open in their mode, and a reload stays there.
  await page.goto('/dashboard/payments?mode=live&outcome_uncertain=true');
  await expect(page.getByText('LIVE MODE', { exact: true })).toBeVisible();
  await expect(page).toHaveURL(/\/payments\?outcome_uncertain=true$/);
  await page.reload();
  await expect(page.getByText('LIVE MODE', { exact: true })).toBeVisible();
});

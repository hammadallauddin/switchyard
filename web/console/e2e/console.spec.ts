import { expect, test } from '@playwright/test';
import { fakeAdminApi, fakeToken } from './fake-api';

const live = Boolean(process.env.CONSOLE_URL);
const token = live ? (process.env.ADMIN_TOKEN ?? '') : fakeToken;

test.beforeEach(async ({ page }) => {
  if (!live) await fakeAdminApi(page);
});

test('admin creates a team, issues a key and revokes it', async ({ page }) => {
  const slug = `e2e-${Date.now().toString(36)}`;
  await page.goto('./');

  await page.getByLabel('Admin token').fill('wrong-token');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('alert')).toHaveText('That token was not accepted.');
  await page.getByLabel('Admin token').fill(token);
  await page.getByRole('button', { name: 'Sign in' }).click();

  await page.getByRole('navigation', { name: 'Main' }).getByRole('link', { name: 'Teams' }).click();
  await page.getByRole('button', { name: 'New team' }).click();
  const form = page.getByRole('form', { name: 'New team' });
  await form.getByLabel('Slug').fill(slug);
  await form.getByLabel('Name').fill('E2E team');
  await form.getByLabel('Monthly budget (USD)').fill('25');
  await form.getByRole('button', { name: 'Create team' }).click();

  const row = page.getByRole('row').filter({ hasText: slug });
  await expect(row).toContainText('$25.00');
  await row.getByRole('link', { name: 'E2E team' }).click();
  await expect(page.getByRole('heading', { name: 'E2E team' })).toBeVisible();

  const issue = page.getByRole('form', { name: 'Issue key' });
  await issue.getByLabel('Key name').fill('laptop');
  await issue.getByRole('button', { name: 'Issue key' }).click();
  const shown = page.getByRole('status');
  await expect(shown).toContainText('shown only once');
  const plaintext = (await shown.locator('code').textContent()) ?? '';
  expect(plaintext).toMatch(/^sk-sy-/);
  await shown.getByRole('button', { name: 'I have saved it' }).click();
  await expect(page.getByText(plaintext)).toHaveCount(0);

  const keyRow = page.getByRole('row').filter({ hasText: 'laptop' });
  await expect(keyRow).toContainText('Active');
  await keyRow.getByRole('button', { name: 'Revoke' }).click();
  await keyRow.getByRole('button', { name: 'Confirm' }).click();
  await expect(keyRow).toContainText('Revoked');

  // A reload keeps the session (this tab) and the page (the edge serves index.html).
  await page.reload();
  await expect(page.getByRole('heading', { name: 'E2E team' })).toBeVisible();
});

test('swagger ui lists the admin API', async ({ page, baseURL }) => {
  test.skip(!live, 'Swagger UI is served by the service; run against a stack (CONSOLE_URL).');
  await page.goto(new URL('/docs', baseURL).toString());
  await expect(page.getByText('/admin/v1/teams').first()).toBeVisible();
  await expect(page.getByText('/v1/chat/completions').first()).toBeVisible();
});

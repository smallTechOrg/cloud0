import { expect, test } from '@playwright/test';
import { e2eSessionCookie } from './session';

// The public landing page at "/", the old "/#tab" links, and the
// Request access → Access requests tab round trip (temp e2e database).

// A signed-in browser opening "/" goes straight to /app: the landing page is for signed-out visitors.
test.use({ storageState: { cookies: [], origins: [] } });

test('landing page renders with its calls to action and fits a phone screen', async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 800 });
  await page.goto('/');
  await expect(page.getByTestId('landing')).toBeVisible();
  await expect(page.getByRole('heading', { level: 1 })).toContainText('Google Cloud');
  await expect(page.getByTestId('landing-request-access')).toHaveAttribute('href', '#request-access');
  await expect(page.getByTestId('landing-sign-in')).toHaveAttribute('href', '/login');
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
  expect(overflow).toBeLessThanOrEqual(0);
});

test('old dashboard links (/#cost) forward to /app#cost', async ({ page }) => {
  await page.context().addCookies([e2eSessionCookie('127.0.0.1')]);
  await page.goto('/#alerts');
  await expect(page).toHaveURL(/\/app#alerts$/);
  await expect(page.getByTestId('active-panel')).toHaveAttribute('data-tab', 'alerts');
});

test('a request sent from the landing page shows up in the Access requests tab', async ({ page }) => {
  const email = `e2e-${Date.now()}@example.com`;
  await page.goto('/#request-access');
  const form = page.getByTestId('request-access-form');
  await form.getByLabel('Name').fill('E2E Tester');
  await form.getByLabel('Work email').fill(email);
  await form.getByLabel('Company').fill('Example Co');
  await form.getByRole('button', { name: 'Request access' }).click();
  await expect(page.getByTestId('request-access-sent')).toBeVisible();

  await page.context().addCookies([e2eSessionCookie('127.0.0.1')]); // an admin signs in
  await page.goto('/app#access-requests');
  const panel = page.getByTestId('access-requests-panel');
  await expect(panel.getByTestId('access-note')).toContainText('only record your decision');
  const row = panel.locator('li', { hasText: email });
  await expect(row).toBeVisible();
  await row.getByTestId('access-approve').click();
  await expect(row).toHaveCount(0); // it leaves the "New" filter
  await panel.getByTestId('access-filter-approved').click();
  await expect(panel.locator('li', { hasText: email })).toHaveAttribute('data-status', 'approved');
});

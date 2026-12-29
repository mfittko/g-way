import { test, expect, Page, Route } from '@playwright/test';
import { AuthFixture } from '../fixtures/auth';

const MANAGEMENT_TOKEN = process.env.MANAGEMENT_TOKEN || 'e2e-management-token';

const UP = { status: 'ok', version: '1.2.3', timestamp: '2026-01-02T03:04:05Z' };
const DOWN = { status: 'down', error: 'Backend unavailable' };

const fulfill = (route: Route, backend: object) =>
  route.fulfill({ json: { admin: { status: 'ok' }, backend } });

const mockHealth = (page: Page, backend: object) =>
  page.route('**/health', route => fulfill(route, backend));

test.describe('Health panel', () => {
  const button = (page: Page) => page.getByRole('button', { name: /^Health:/ });
  const panel = (page: Page) => page.locator('#health-panel');
  const icon = (page: Page) => page.locator('#health-button i');
  const statusLine = (page: Page) => page.locator('#backend-status');

  test.beforeEach(async ({ page }) => {
    await new AuthFixture(page).login(MANAGEMENT_TOKEN);
  });

  test('a click opens the panel in place and checks the health again', async ({ page, context }) => {
    await mockHealth(page, DOWN);
    await page.goto('/projects');
    await expect(button(page)).toHaveAccessibleName('Health: API offline');
    await expect(panel(page)).toBeHidden();

    await mockHealth(page, UP);
    await button(page).click();

    await expect(panel(page)).toBeVisible();
    await expect(panel(page)).toContainText('Admin UI: Online');
    await expect(panel(page)).toContainText('API: Online (version 1.2.3)');
    await expect(panel(page)).toContainText(/Checked: \d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}/);
    await expect(button(page)).toHaveAccessibleName('Health: API online');
    await expect(icon(page)).toHaveClass(/text-success/);
    expect(context.pages()).toHaveLength(1);
    await expect(page).toHaveURL(/\/projects$/);
  });

  test('the icon is neutral until the first result', async ({ page }) => {
    await page.route('**/health', () => {});
    await page.goto('/dashboard');

    await expect(button(page)).toHaveAccessibleName('Health: checking');
    await expect(icon(page)).not.toHaveClass(/text-(success|danger)/);
    await expect(statusLine(page)).toHaveText('Backend: Checking');
    await expect(statusLine(page)).not.toHaveClass(/text-(success|danger)/);
  });

  test('the icon and the panel show an offline API', async ({ page }) => {
    await mockHealth(page, DOWN);
    await page.goto('/projects');
    await button(page).click();

    await expect(button(page)).toHaveAccessibleName('Health: API offline');
    await expect(icon(page)).toHaveClass(/text-danger/);
    await expect(panel(page)).toContainText('Admin UI: Online');
    await expect(panel(page)).toContainText('API: Offline');
  });

  const failures: [string, (route: Route) => Promise<void>][] = [
    ['an aborted request', route => route.abort()],
    ['an HTML page', route => route.fulfill({ contentType: 'text/html', body: '<h1>Login</h1>' })],
    ['an error status', route => route.fulfill({ status: 502, json: { admin: { status: 'ok' }, backend: UP } })],
    ['JSON without an admin state', route => route.fulfill({ json: null })],
  ];
  for (const [name, respond] of failures) {
    test(`${name} counts as an unreachable admin UI`, async ({ page }) => {
      await page.route('**/health', respond);
      await page.goto('/dashboard');
      await button(page).click();

      await expect(button(page)).toHaveAccessibleName('Health: admin UI unreachable');
      await expect(icon(page)).toHaveClass(/text-danger/);
      await expect(panel(page)).toContainText('Admin UI: Offline');
      await expect(panel(page)).toContainText('API: Unknown');
      await expect(statusLine(page)).toHaveText('Backend: Unknown');
      await expect(statusLine(page)).toHaveClass(/text-danger/);
    });
  }

  test('the panel opens with the keyboard and closes with Escape and an outside click', async ({ page }) => {
    await mockHealth(page, UP);
    await page.goto('/projects');

    await button(page).focus();
    await page.keyboard.press('Enter');
    await expect(panel(page)).toBeVisible();
    await expect(button(page)).toHaveAttribute('aria-expanded', 'true');
    await page.keyboard.press('Escape');
    await expect(panel(page)).toBeHidden();
    await expect(button(page)).toBeFocused();

    await page.keyboard.press('Space');
    await expect(panel(page)).toBeVisible();
    await page.locator('h1').first().click();
    await expect(panel(page)).toBeHidden();
  });

  test('the status line stays offline and the server time runs after a dashboard refresh', async ({ page }) => {
    await mockHealth(page, { ...DOWN, timestamp: UP.timestamp });
    await page.goto('/dashboard');
    await expect(statusLine(page)).toHaveText('Backend: Offline');

    // The changed heading shows when the refresh has replaced the cards.
    const projects = page.locator('.card-body h2').first();
    await projects.evaluate(el => { el.textContent = 'stale'; });
    await page.evaluate('refreshDashboard()');
    await expect(projects).not.toHaveText('stale');

    await expect(statusLine(page)).toHaveText('Backend: Offline');
    await expect(statusLine(page)).toHaveClass(/text-danger/);
    const serverTime = page.locator('#server-time');
    await expect(serverTime).toHaveAttribute('data-ts', '2026-01-02T03:04:05.000Z');
    const shown = await serverTime.innerText();
    await expect(serverTime).not.toHaveText(shown);
  });

  test('a timestamp that does not parse is ignored', async ({ page }) => {
    const errors: Error[] = [];
    page.on('pageerror', error => errors.push(error));
    await mockHealth(page, { ...UP, timestamp: 'bad' });
    await page.goto('/dashboard');

    await expect(statusLine(page)).toHaveText('Backend: Online');
    await expect(page.locator('#server-time')).not.toContainText('NaN');
    expect(errors).toEqual([]);
  });

  test('a response value with HTML is shown as text', async ({ page }) => {
    await mockHealth(page, { ...UP, version: '<b>x</b>' });
    await page.goto('/projects');
    await button(page).click();

    await expect(panel(page)).toContainText('API: Online (version <b>x</b>)');
    await expect(panel(page).locator('b')).toHaveCount(0);
  });

  test('an older response does not replace a newer result', async ({ page }) => {
    let first: Route | undefined;
    await page.route('**/health', async route => {
      if (first) {
        await fulfill(route, DOWN);
      } else {
        first = route;
      }
    });
    await page.goto('/projects');
    await expect.poll(() => first !== undefined).toBe(true);
    await button(page).click();
    await expect(panel(page)).toContainText('API: Offline');

    const late = page.waitForEvent('requestfinished', request => request === first!.request());
    await fulfill(first!, UP);
    await late;
    // Wait 100 ms so that the page can handle the late response.
    await page.evaluate(() => new Promise(resolve => setTimeout(resolve, 100)));
    await expect(panel(page)).toContainText('API: Offline');
    await expect(button(page)).toHaveAccessibleName('Health: API offline');
  });

  test('the panel fits a phone screen inside the collapsed menu', async ({ page }) => {
    await page.setViewportSize({ width: 320, height: 568 });
    await mockHealth(page, { ...UP, version: `1.2.3+build.${'0123456789'.repeat(5)}` });
    await page.goto('/dashboard');
    await expect(button(page)).toBeHidden();

    await page.locator('.navbar-toggler').click();
    await button(page).click();

    await expect(panel(page)).toContainText('API: Online');
    await expect(panel(page)).toBeInViewport({ ratio: 1 });
    // A long version wraps and does not run over the edge of the panel.
    expect(await panel(page).evaluate(el => el.scrollWidth - el.clientWidth)).toBe(0);
  });
});

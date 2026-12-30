// The console on a real control plane:
//
//   SITE_URL=https://127.0.0.1:8443/ CONSOLE_TOKEN=... pnpm test console
//
// It leaves no machines, programs or runs behind.
import { test, expect } from '@playwright/test';

const token = process.env.CONSOLE_TOKEN;
const id = Math.random().toString(36).slice(2, 6);

const row = (page, table, name) => page.locator(`#${table} tr`).filter({ hasText: name });

async function signIn(page) {
  const problems = [];
  page.on('pageerror', (err) => problems.push(String(err)));
  await page.goto('./console/');
  await page.getByLabel('Token').fill(token);
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('heading', { name: 'Machines' })).toBeVisible();
  return problems;
}

async function remove(request, kind, name) {
  await request.delete(`./apis/uncontained.dev/v1alpha1/${kind}/${name}`, { headers: { Authorization: `Bearer ${token}` } });
}

test('a wrong token is refused', async ({ page }) => {
  await page.goto('./console/');
  await page.getByLabel('Token').fill('wrong');
  await page.getByRole('button', { name: 'Sign in' }).click();
  await expect(page.getByRole('alert')).toHaveText('The control plane does not know this token.');
});

test('this tab becomes a machine and runs a program', async ({ page, request }) => {
  const name = `tab-${id}`;
  const problems = await signIn(page);
  await page.getByLabel('Name', { exact: true }).fill(name);
  await page.getByRole('button', { name: 'Make this tab a machine' }).click();
  await expect(row(page, 'machine-list', name)).toContainText('js/wasm');
  await expect(row(page, 'machine-list', name)).toContainText('Yes');

  await page.getByLabel('Example').selectOption('primes.yaml');
  const manifest = page.getByLabel('Manifest');
  await expect(manifest).toHaveValue(/primes-wasm/);
  const text = await manifest.inputValue();
  await manifest.fill(text.replace('name: primes\n', `name: primes-${id}\n`)
    .replace('  replicas: 1\n', `  replicas: 1\n  selector: {matchLabels: {uncontained.dev/os: js}}\n`));
  await page.getByRole('button', { name: 'Apply' }).click();
  await expect(row(page, 'run-list', `primes-${id}`)).toContainText('Running');
  await page.getByRole('button', { name: new RegExp(`^Output primes-${id}`) }).click();
  await expect(page.locator('#output')).toContainText(`js/${name}: `);
  if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/console.png`, fullPage: true });

  await page.getByRole('button', { name: `Delete primes-${id}` }).click();
  await expect(row(page, 'run-list', `primes-${id}`)).toHaveCount(0);
  await page.getByRole('button', { name: 'Switch it off' }).click();
  await remove(request, 'machines', name);
  expect(problems).toEqual([]);
});

test('a link makes another browser a machine, without the administrator\'s token', async ({ page, browser, request }) => {
  const name = `phone-${id}`;
  await signIn(page);
  await page.getByLabel('Another machine').fill(name);
  await page.getByRole('button', { name: 'Make a join link' }).click();
  await expect(page.locator('#join-link')).toContainText('uncontained://join?');
  await expect(page.locator('#join-qr')).toContainText('█');
  const url = await page.getByRole('link', { name: 'open this page there' }).getAttribute('href');

  const phone = await browser.newContext({ ignoreHTTPSErrors: true, viewport: { width: 390, height: 844 } });
  const tab = await phone.newPage();
  await tab.goto(url);
  await expect(tab.getByRole('status').first()).toHaveText('is a machine while this tab is open.');
  expect(new URL(tab.url()).hash).toBe('');
  await expect(tab.getByRole('heading', { name: 'Sign in' })).toBeHidden();
  await expect(row(page, 'machine-list', name)).toContainText('Yes');
  if (process.env.SHOTS) await tab.screenshot({ path: `${process.env.SHOTS}/console-phone.png` });
  await phone.close();
  await remove(request, 'machines', name);
});

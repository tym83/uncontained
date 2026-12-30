import { defineConfig } from '@playwright/test';

// SITE_URL tests pages that are already served somewhere, such as in a
// cluster. CHROMIUM is a browser to use instead of Playwright's own.
const url = process.env.SITE_URL ?? 'http://127.0.0.1:8099/';

export default defineConfig({
  testDir: '.',
  testMatch: process.env.CONSOLE_TOKEN ? '*.spec.js' : 'lab*.spec.js',
  workers: 1,
  timeout: 180_000,
  expect: { timeout: 60_000 },
  reporter: 'list',
  use: {
    baseURL: url,
    ignoreHTTPSErrors: true, // a control plane without a host has a certificate of its own CA
    viewport: { width: 1280, height: 900 },
    launchOptions: { executablePath: process.env.CHROMIUM },
  },
  webServer: process.env.SITE_URL ? undefined : { command: 'node serve.js', url: `${url}lab/` },
});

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
  // On a pull request Playwright fetches the base commit with --depth=1 for its
  // report. That cuts the history off, and the steps after the tests find no
  // release tag in it.
  captureGitInfo: { commit: false, diff: false },
  use: {
    baseURL: url,
    ignoreHTTPSErrors: true, // a control plane without a host has a certificate of its own CA
    viewport: { width: 1280, height: 900 },
    launchOptions: { executablePath: process.env.CHROMIUM },
  },
  webServer: process.env.SITE_URL ? undefined : { command: 'node serve.js', url: `${url}lab/` },
});

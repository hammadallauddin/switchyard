import { defineConfig, devices } from '@playwright/test';

// With CONSOLE_URL (and ADMIN_TOKEN) set, the tests drive a running stack,
// for example http://localhost:8080/console/ after make up. Without it they
// drive the production build (vite preview) with the admin API faked in the
// browser, which is what CI runs.
const live = process.env.CONSOLE_URL;

export default defineConfig({
  testDir: 'e2e',
  fullyParallel: true,
  forbidOnly: Boolean(process.env.CI),
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [['list'], ['html', { open: 'never' }]] : 'list',
  use: {
    baseURL: live ?? 'http://localhost:4173/console/',
    trace: 'retain-on-failure',
  },
  projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
  ...(live
    ? {}
    : {
        webServer: {
          command: 'npm run build && npm run preview -- --port 4173 --strictPort',
          url: 'http://localhost:4173/console/',
          reuseExistingServer: !process.env.CI,
          timeout: 120_000,
        },
      }),
});

import { defineConfig } from "@playwright/test";
export default defineConfig({
  projects: [
    { name: "chromium", use: { browserName: "chromium" } },
    { name: "firefox", use: { browserName: "firefox" } },
    { name: "webkit", use: { browserName: "webkit" } },
  ],
  testDir: "./e2e",
  timeout: 60000,
  // The specs run one at a time. They all sign in as studio-admin, and six
  // of them withdraw one authority of that account to see the page handle
  // the refusal; a spec running beside one of them is refused as well.
  // With four workers, three of the 38 tests failed that way in Chromium.
  workers: 1,
  fullyParallel: false,
  // One CI retry reports transient failures as flaky; a repeat failure still fails.
  retries: process.env.CI ? 1 : 0,
  forbidOnly: !!process.env.CI,
  outputDir: "./test-results",
  reporter: [["list"], ["json", { outputFile: "test-results/browser-report.json" }]],
  use: {
    baseURL: "https://127.0.0.1:18443",
    ignoreHTTPSErrors: true,
    trace: "retain-on-failure",
  },
  webServer: {
    command: "node ../tests/browser/serve.mjs",
    url: "https://127.0.0.1:18443/volumes-studio/",
    ignoreHTTPSErrors: true,
    timeout: 120000,
    reuseExistingServer: false,
    gracefulShutdown: { signal: "SIGTERM", timeout: 5000 },
  },
});

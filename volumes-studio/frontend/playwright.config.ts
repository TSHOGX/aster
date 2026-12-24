import { defineConfig } from "@playwright/test";
export default defineConfig({
  projects: [
    { name: "chromium", use: { browserName: "chromium" } },
    { name: "firefox", use: { browserName: "firefox" } },
    { name: "webkit", use: { browserName: "webkit" } },
  ],
  testDir: "./e2e",
  timeout: 60000,
  // Every test signs in with an account of its own (see e2e/fixture.ts), so a
  // test that changes what its account may do or how it appears does not
  // affect the tests that run beside it.
  //
  // The workers share the one store of the server, which serves one request
  // under its lock at a time. A test that reads a library of two hundred
  // branches holds the lock for some hundred milliseconds at a read, and the
  // tests beside it wait for it. On four workers, two runs of the three
  // browsers each failed one test, both in Firefox, on a wait of five
  // seconds; on two workers no run has failed on such a wait. The three
  // browsers took about four minutes and a half on four workers and about
  // six minutes and a half on two.
  workers: 2,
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

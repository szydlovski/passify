import { defineConfig, devices } from "@playwright/test";

// The panel in a real browser against a real Passify. e2e/run.sh starts an
// empty one and passes its address and token; see there.
//
// Pages are opened by the server's address over plain HTTP, as after a fresh
// install: browsers leave out features there that localhost has.
export default defineConfig({
  testDir: "e2e",
  outputDir: "e2e/results",
  reporter: [["list"]],
  timeout: 90_000,
  expect: { timeout: 15_000 },
  fullyParallel: true,
  workers: 4,
  forbidOnly: true,
  use: {
    ...devices["Desktop Chrome"],
    baseURL: process.env.PASSIFY_SERVER,
    actionTimeout: 15_000,
    // Domains of the services under test lead to this Passify.
    launchOptions: { args: [`--host-resolver-rules=MAP *.test ${process.env.MAIN_IP}`] },
    screenshot: "only-on-failure",
  },
  // The first run needs a Passify nobody has used yet.
  projects: [
    { name: "first run", testMatch: "firstRun.spec.ts" },
    { name: "panel", testIgnore: "firstRun.spec.ts", dependencies: ["first run"] },
  ],
});

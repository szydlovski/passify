import { test, expect, statusOf, saveAndDeploy, visit } from "./passify";

test("a failed deploy says why and the running version keeps serving", async ({ signedIn: page, api, request }) => {
  await api.project("failing");
  await api.service("failing", "web", { kind: "app", image: "nginx:alpine", domains: [{ host: "failing.localhost", port: 80, https: false }] });
  await page.goto("/p/failing/production/web/settings");
  await page.getByLabel("Image", { exact: true }).fill("alpine:3"); // exits at once
  await saveAndDeploy(page);

  await page.goto("/p/failing/production/web/deployments");
  await expect(page.getByRole("button", { name: /Deploy r2 Failed/ })).toBeVisible({ timeout: 60_000 });
  await expect(page.locator(".main")).toContainText(/exited|stopped/);
  expect((await visit(request, "failing.localhost")).status).toBe(200);
  await page.goto("/");
  await expect(page.locator(".main")).toContainText(/web/);
  await expect(page.locator(".main")).toContainText(/failed/i);

  await page.goto("/p/failing/production/web/settings");
  await page.getByLabel("Image", { exact: true }).fill("nginx:alpine");
  await saveAndDeploy(page);
  await page.goto("/p/failing/production/web/deployments");
  await expect(page.getByRole("button", { name: /Deploy r3 Succeeded/ })).toBeVisible({ timeout: 60_000 });
});

test("variables are saved, hidden and reach the app", async ({ signedIn: page, api, request }) => {
  await api.project("vars");
  await api.service("vars", "web", { kind: "app", image: "nginx:alpine", domains: [{ host: "vars.localhost", port: 80, https: false }], env: { OLD: "old-value", EXTRA_GREETING: "" },
    files: [{ target: "/etc/nginx/templates/default.conf.template", content: 'server { listen 80; location / { return 200 "old ${OLD}${EXTRA_GREETING}"; } }' }] });
  await page.goto("/p/vars/production/web/variables");
  await expect(page.getByLabel("Value of OLD")).toHaveValue("old-value");
  await expect(page.getByLabel("Value of OLD")).toHaveCSS("-webkit-text-security", "disc");
  await page.getByRole("button", { name: "Add variable" }).click();
  await page.getByRole("textbox", { name: "Variable name" }).last().fill("ADDED");
  await page.getByLabel("Value of ADDED").fill("added-value");
  await page.getByLabel("Value of EXTRA_GREETING").fill(", good morning");
  await page.getByRole("button", { name: "Review & save" }).click();
  await expect(page.getByRole("dialog")).toContainText("ADDED");
  await expect(page.getByRole("dialog")).not.toContainText(/added-value|good morning/);
  await page.getByRole("dialog").getByRole("button", { name: "Save & deploy" }).click();
  await expect.poll(async () => (await visit(request, "vars.localhost")).body, { timeout: 60_000 }).toBe("old old-value, good morning");

  await page.goto("/p/vars/production/web/variables");
  await page.getByRole("button", { name: "Remove OLD" }).click();
  await page.getByRole("button", { name: "Discard" }).click();
  await expect(page.getByLabel("Value of OLD")).toHaveValue("old-value");
  await page.getByRole("button", { name: "Copy .env" }).click();
  await expect(page.getByText("Copied as .env")).toBeVisible();
});

test("a domain is added, and removed again", async ({ signedIn: page, api, request }) => {
  await api.project("hosts");
  await api.service("hosts", "web", { kind: "app", image: "nginx:alpine" });
  await page.goto("/p/hosts/production/web/domains");
  await page.getByRole("button", { name: "Add domain" }).click();
  await page.getByLabel("Domain", { exact: true }).fill("hosts.localhost");
  await page.getByLabel("Port", { exact: true }).fill("80");
  await page.getByLabel("HTTPS").uncheck(); // no certificates for test names
  await saveAndDeploy(page);
  await expect.poll(async () => (await visit(request, "hosts.localhost")).status, { timeout: 60_000 }).toBe(200);
  await expect(page.locator(".title-row, .main").getByRole("link", { name: "hosts.localhost" }).first()).toBeVisible();

  await page.goto("/p/hosts/production/web/domains");
  await page.getByRole("button", { name: "Remove hosts.localhost" }).click();
  await saveAndDeploy(page);
  await expect.poll(async () => (await visit(request, "hosts.localhost")).status, { timeout: 60_000 }).toBe(404);
});

test("a service is stopped, started and deleted", async ({ signedIn: page, api, request }) => {
  await api.project("life");
  await api.service("life", "web", { kind: "app", image: "nginx:alpine", domains: [{ host: "life.localhost", port: 80, https: false }] });
  await page.goto("/p/life/production/web");
  const menu = page.getByRole("button", { name: "More actions for web" });
  await menu.click();
  await page.getByRole("menuitem", { name: "Stop" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Stop" }).click();
  await expect(statusOf(page)).toHaveText("Stopped", { timeout: 30_000 });
  await menu.click();
  await page.getByRole("menuitem", { name: "Start", exact: true }).click();
  await expect(statusOf(page)).toHaveText("Running", { timeout: 60_000 });
  await expect.poll(async () => (await visit(request, "life.localhost")).status).toBe(200);
  await menu.click();
  await page.getByRole("menuitem", { name: "Delete…" }).click();
  await page.getByRole("button", { name: /^Delete/ }).last().click();
  await page.getByRole("dialog").getByRole("textbox").fill("web");
  await page.getByRole("dialog").getByRole("button", { name: /^Delete/ }).click();
  await expect.poll(async () => (await visit(request, "life.localhost")).status, { timeout: 60_000 }).toBe(404);
  await page.goto("/p/life/production");
  await expect(page.getByRole("link", { name: "web", exact: true })).toHaveCount(0);
});

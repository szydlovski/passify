import { test, expect, dialog, visit, type Api } from "./passify";
import type { Page } from "@playwright/test";

type Service = { id: string; revision: number; spec: Record<string, unknown> };
const read = (api: Api, ref: string) => api.call<Service>("GET", `/services/${ref}`);
// Saves settings as another person would, without deploying.
async function saveElsewhere(api: Api, ref: string, change: object) {
  const s = await read(api, ref);
  await api.call("PUT", `/services/${s.id}/spec`, { spec: { ...s.spec, ...change }, revision: s.revision });
}
// A service that was never deployed: enough where only its settings count.
const create = (api: Api, project: string, name: string, spec: object) => api.call("POST", "/services", { project, name, spec, deploy: false });
const review = (page: Page) => page.getByRole("button", { name: "Review & save" });

test("the raw .env editor keeps every value as it is", async ({ signedIn: page, api }) => {
  const env = { KEY: 'pa"ss\\w', PEM: "-----BEGIN KEY-----\nab/c==\n-----END KEY-----\n", BOTH: `it's "\\n" $HOME`, WINDOWS: "a\r\nb'", PLAIN: "x" };
  await api.project("rawenv");
  await create(api, "rawenv", "web", { kind: "app", image: "nginx:alpine", env });
  await page.goto("/p/rawenv/production/web/variables");
  await page.getByRole("tab", { name: "Raw .env" }).click();
  await page.getByRole("tab", { name: "Table" }).click();
  await expect(review(page)).toHaveCount(0);
  await page.getByRole("tab", { name: "Raw .env" }).click();
  const text = page.getByLabel("Variables as a .env file");
  await text.press("Control+End");
  await text.pressSequentially("\nNEW=1");
  await review(page).click();
  await dialog(page).getByRole("button", { name: "Save", exact: true }).click();
  await expect(dialog(page)).toBeHidden();
  expect((await read(api, "rawenv.production.web")).spec.env).toEqual({ ...env, NEW: "1" });
});

test("two people edit one service, and neither save is lost", async ({ signedIn: page, api, allowed }) => {
  allowed.push(/status of 409/);
  await api.project("both");
  await create(api, "both", "web", { kind: "app", image: "nginx:alpine", env: { A: "1" } });
  const command = page.getByLabel(/Memory limit/);
  await page.goto("/p/both/production/web/settings");
  await command.fill("100");
  await saveElsewhere(api, "both.production.web", { env: { A: "theirs" } });
  await expect(page.locator(".save-bar")).toContainText("changed elsewhere meanwhile");
  await review(page).click();
  await dialog(page).getByRole("button", { name: "Save", exact: true }).click();
  await expect(dialog(page)).toContainText("Someone else saved this service meanwhile");
  expect((await read(api, "both.production.web")).spec).toMatchObject({ env: { A: "theirs" } });

  await dialog(page).getByRole("button", { name: "Keep editing" }).click();
  await page.getByRole("button", { name: "Discard" }).click();
  await command.fill("200");
  await review(page).click();
  await dialog(page).getByRole("button", { name: "Save", exact: true }).click();
  await expect(dialog(page)).toBeHidden();
  expect((await read(api, "both.production.web")).spec).toMatchObject({ env: { A: "theirs" }, limits: { memory: 200 } });
});

test("shared variables edited as text keep what others saved meanwhile", async ({ signedIn: page, api }) => {
  await api.project("sharing");
  const path = "/projects/sharing/environments/production/variables";
  const vars = async () => (await api.call<{ vars: Record<string, string>; revision: number }>("GET", path));
  await api.call("PUT", path, { vars: { A: "1", B: "1", D: "1" } });
  await page.goto("/p/sharing/production?tab=variables");
  await page.getByRole("button", { name: /Edit production as text/ }).click();
  const value = page.getByLabel("Value of A");
  await value.fill("mine");
  await api.call("PUT", path, { vars: { A: "1", B: "theirs", C: "theirs", D: "1" } });
  await expect(page.getByLabel("Value of C")).toHaveValue("theirs");
  await expect(value).toHaveValue("mine");
  await review(page).click();
  await expect(dialog(page).last()).not.toContainText("Someone else");
  await dialog(page).last().getByRole("button", { name: "Save", exact: true }).click();
  await expect.poll(async () => (await vars()).vars).toEqual({ A: "mine", B: "theirs", C: "theirs", D: "1" });

  // The same one changed by both: said before it is replaced.
  await value.fill("mine again");
  await api.call("PUT", path, { vars: { ...(await vars()).vars, A: "theirs" } });
  await expect(page.getByText(`Revision ${(await vars()).revision}`)).toBeVisible();
  await review(page).click();
  await expect(dialog(page).last()).toContainText("Someone else changed A");
});

test("alert settings that weren't edited keep what others saved meanwhile", async ({ signedIn: page, api }) => {
  const alerts = () => api.call<Record<string, unknown>>("GET", "/system/alerts");
  await page.goto("/settings/alerts");
  const disk = page.getByLabel(/Disk alert/);
  await disk.fill("17");
  await api.call("PUT", "/system/alerts", { webhookUrl: "https://hooks.example.com/theirs", memoryPercent: 81 });
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("Notification settings saved")).toBeVisible();
  expect(await alerts()).toMatchObject({ webhookUrl: "https://hooks.example.com/theirs", memoryPercent: 81, diskFreePercent: 17 });
  await expect(page.getByLabel(/^Webhook URL/)).toHaveValue("https://hooks.example.com/theirs");
  await page.getByLabel(/^Webhook URL/).fill("");
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect.poll(async () => (await alerts()).webhookUrl).toBe("");
});

test("the live log goes on after a restart, without repeating lines", async ({ signedIn: page, api, request }) => {
  await api.project("logging");
  const s = await api.service("logging", "web", { kind: "app", image: "nginx:alpine", domains: [{ host: "logging.localhost", port: 80, https: false }] });
  await visit(request, "logging.localhost", "/before");
  await page.goto("/p/logging/production/web/logs");
  const line = (path: string) => page.locator(".log-line", { hasText: `] "GET ${path} HTTP` });
  await expect(line("/before")).toHaveCount(1);
  await expect(page.getByText("Streaming")).toBeVisible();
  const op = await api.call<{ id: string }>("POST", `/services/${s.id}/restart`);
  await expect.poll(async () => (await api.call<{ state: string }>("GET", `/operations/${op.id}`)).state, { timeout: 60_000 }).toBe("succeeded");
  await expect.poll(async () => (await visit(request, "logging.localhost", "/after")).status, { timeout: 30_000 }).toBe(404);
  await expect(line("/after").first()).toBeVisible();
  await expect(line("/before")).toHaveCount(1);
  await expect(page.getByText("Streaming")).toBeVisible();
});

test("deleting says where the data stays", async ({ signedIn: page, api }) => {
  await api.project("parting");
  await create(api, "parting", "sdb", { kind: "database", database: { engine: "postgres", shared: true } });
  await create(api, "parting", "files", { kind: "bucket", bucket: { shared: true } });
  await create(api, "parting", "db", { kind: "database", database: { engine: "postgres", version: "17-alpine" } });
  await create(api, "parting", "web", { kind: "app", image: "nginx:alpine" });
  for (const [name, says, also] of [["sdb", /stays on the shared Postgres server/, /its database/], ["files", /Settings → Servers & updates/, /its files/], ["db", /pfy_svc_/, /its volumes/]] as const) {
    await page.goto(`/p/parting/production/${name}/advanced`);
    await expect(page.getByLabel(/^Also delete/)).toBeVisible();
    await expect(page.locator("label.check")).toContainText(also);
    await page.getByRole("button", { name: `Delete ${name}` }).click();
    await expect(dialog(page)).toContainText(says);
    await expect(dialog(page)).toContainText("A new service with the same name starts empty.");
  }
  await page.goto("/p/parting/production/web/advanced");
  await page.getByRole("button", { name: "Delete web" }).click();
  await expect(dialog(page)).not.toContainText(/volumes|data/);
});

test("settings: a decimal limit, JSON on its way, and a draft kept on other pages", async ({ signedIn: page, api }) => {
  await api.project("typing");
  await create(api, "typing", "web", { kind: "app", image: "nginx:alpine", domains: [{ host: "typing.test", port: 80, strictHttps: true }] });
  await page.goto("/p/typing/production/web/settings");
  await page.getByLabel(/CPU limit/).pressSequentially("0.5");
  await expect(page.getByLabel(/CPU limit/)).toHaveValue("0.5");

  await page.getByRole("link", { name: "Overview", exact: true }).first().click();
  await expect(page.getByRole("heading", { name: "Overview" })).toBeVisible();
  await page.goBack();
  await expect(page.getByLabel(/CPU limit/)).toHaveValue("0.5");

  await page.getByRole("link", { name: "Name & delete" }).click();
  await page.getByText("Full settings as JSON").click();
  const json = page.getByLabel("Settings as JSON");
  const good = await json.inputValue();
  for (const bad of [good.slice(0, -1), "null", "[]", good.replace(/"domains": \[/, '"volumes": 5, "domains": [')]) {
    await json.fill(bad);
    await expect(page.getByText("Not valid JSON yet")).toBeVisible();
  }
  await json.fill(good.replace("nginx:alpine", "nginx:1"));
  await expect(page.getByText("Not valid JSON yet")).toHaveCount(0);

  // Strict HTTPS goes with HTTPS.
  await page.getByRole("link", { name: "Domains & ports" }).click();
  await page.getByLabel("HTTPS", { exact: true }).uncheck();
  await review(page).click();
  await dialog(page).getByRole("button", { name: "Save", exact: true }).click();
  await expect(dialog(page)).toBeHidden();
  const spec = (await read(api, "typing.production.web")).spec;
  expect(spec).toMatchObject({ image: "nginx:1", limits: { cpus: 0.5 }, domains: [{ host: "typing.test", https: false }] });
  expect(JSON.stringify(spec)).not.toContain("strictHttps");
});

test("the keyboard stays in a dialog, and typed text isn't lost by accident", async ({ signedIn: page }) => {
  await page.goto("/settings/backups");
  const opener = page.getByRole("button", { name: /Add (storage )?location/ }).first();
  await opener.focus();
  await page.keyboard.press("Enter");
  const sheet = page.getByRole("dialog", { name: "Add storage location" });
  await expect(sheet).toBeVisible();
  const inside = () => sheet.evaluate((d) => d.contains(document.activeElement));
  for (let i = 0; i < 25; i++) { await page.keyboard.press("Tab"); expect(await inside(), `after ${i + 1} tabs`).toBe(true); }
  for (let i = 0; i < 25; i++) { await page.keyboard.press("Shift+Tab"); expect(await inside(), `after ${i + 1} tabs back`).toBe(true); }
  await page.keyboard.press("Escape");
  await expect(sheet).toHaveCount(0);
  await expect(opener).toBeFocused();

  await opener.click();
  await sheet.getByRole("radio", { name: "SFTP" }).click();
  await sheet.getByLabel("Port").fill("22x");
  await expect(sheet.getByLabel("Port")).toHaveValue("22");
  const question = page.getByRole("dialog", { name: "Close this window?" });
  await page.mouse.click(5, 300);
  await expect(question).toBeVisible();
  await page.keyboard.press("Escape"); // closes the question only
  await expect(question).toHaveCount(0);
  await expect(sheet.getByLabel("Port")).toHaveValue("22");
  await page.keyboard.press("Escape");
  await question.getByRole("button", { name: "Close", exact: true }).last().click();
  await expect(sheet).toHaveCount(0);
});

test("a new service doesn't get what its form no longer shows", async ({ signedIn: page, api, allowed }) => {
  allowed.push(/status of 418/);
  await api.project("fresh");
  let sent: { spec?: { kind?: string } } = {};
  await page.route("**/api/v1/services", async (r) => {
    if (r.request().method() !== "POST") return r.fallback();
    sent = r.request().postDataJSON();
    await r.fulfill({ status: 418, json: { error: { code: "no", message: "not today" } } });
  });
  await page.goto("/p/fresh/production");
  await page.getByRole("button", { name: /New service/ }).first().click();
  const d = dialog(page);
  await d.getByText("Docker image", { exact: true }).click();
  await d.getByLabel("Image").fill("nginx:alpine");
  await d.getByRole("button", { name: "Next" }).click();
  await d.getByRole("button", { name: "Add variable" }).click();
  await d.getByLabel("Variable name").fill("FOO");
  await d.getByLabel("Value of FOO").fill("bar");
  await d.getByRole("button", { name: "Back" }).click();
  await d.getByRole("button", { name: "Back" }).click();
  await d.getByText("Database", { exact: true }).click();
  await d.getByRole("button", { name: "Create and deploy" }).click();
  await expect(d).toContainText("Not today");
  expect(sent.spec?.kind).toBe("database");
  expect(JSON.stringify(sent)).not.toContain("FOO");
});

test("an environment is copied in either direction", async ({ signedIn: page, api }) => {
  await api.project("copying");
  await api.call("POST", "/projects/copying/environments", { name: "staging" });
  await api.call("PUT", "/projects/copying/variables", { values: { staging: { A: "1" } } });
  await page.goto("/p/copying/production?tab=variables");
  await page.getByRole("button", { name: "Copy environment" }).click();
  await dialog(page).getByLabel("From").selectOption("staging");
  await expect(dialog(page).getByLabel(/^To/)).toHaveValue("production");
  await dialog(page).getByRole("button", { name: "Copy", exact: true }).click();
  await expect(page.getByText("1 copied to production")).toBeVisible();
});

test("restoring over another service's database names that database", async ({ signedIn: page }) => {
  const run = { id: "run1", kind: "apps", state: "succeeded", local: true, offsite: false, trigger: "manual", startedAt: new Date().toISOString(), items: [{ name: "a.dump", kind: "postgres", serviceId: "svc_1", service: "p.production.db", database: "db", size: 1, verified: true, uploaded: false, local: true }] };
  await page.route(/\/api\/v1\/backups(\?|$)/, async (r) => {
    const answer = await r.fetch();
    const info = await answer.json();
    info.apps.runs = info.runs = [run];
    info.apps.services = [["svc_1", "p.production.db", "db"], ["svc_2", "p.production.dbb", "dbb"]].map(([serviceId, service, db]) => ({ serviceId, service, databases: [db], volumes: [] }));
    await r.fulfill({ response: answer, json: info });
  });
  await page.goto("/backups");
  await page.getByRole("button", { name: "Restore…" }).first().click();
  await dialog(page).getByRole("radio", { name: "Replace an existing database" }).check();
  await expect(dialog(page).getByRole("button", { name: "Replace db", exact: true })).toBeVisible();
  await dialog(page).getByLabel("Into").selectOption("svc_2");
  await expect(dialog(page).getByRole("button", { name: "Replace dbb", exact: true })).toBeVisible();
  await expect(dialog(page)).toContainText("Every table in dbb is dropped");
});

test("an action that fails says so", async ({ signedIn: page, allowed }) => {
  allowed.push(/status of 500/);
  await page.route("**/api/v1/system/traffic**", (r) => (r.request().method() === "GET" ? r.fallback() : r.fulfill({ status: 500, json: { error: { code: "x", message: "traffic is broken" } } })));
  await page.goto("/settings/network");
  await page.getByRole("checkbox", { name: "On", exact: true }).click();
  await expect(page.getByText("Traffic is broken")).toBeVisible();

  const release = { current: "99.0.0", latest: "99.0.0", available: false, repo: "someone/passify", checkedAt: new Date().toISOString() };
  await page.route("**/api/v1/system/release**", (r) => (/fresh=1/.test(r.request().url()) || r.request().method() !== "GET"
    ? r.fulfill({ status: 500, json: { error: { code: "x", message: `${r.request().method()} is broken` } } }) : r.fulfill({ json: release })));
  await page.goto("/update");
  await page.getByRole("button", { name: "check now" }).click();
  await expect(page.getByText("GET is broken")).toBeVisible();
  await page.getByRole("button", { name: "change", exact: true }).click();
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByText("PUT is broken")).toBeVisible();
});

test("release notes link to web pages only", async ({ signedIn: page }) => {
  const notes = "- [good](https://example.com/a) and [bad](javascript:alert(1)) and [data](data:text/html,x)\n- <img src=x onerror=alert(1)>";
  await page.route("**/api/v1/system/changelog", (r) => r.fulfill({ json: { version: "99.0.0", versions: [{ version: "99.0.0", notes }] } }));
  await page.goto("/update/versions");
  const body = page.locator(".update-notes-body");
  await expect(body).toContainText("[bad](javascript:alert(1))");
  expect(await body.locator("a").evaluateAll((all) => all.map((a) => a.getAttribute("href")))).toEqual(["https://example.com/a"]);
  await expect(body.locator("img")).toHaveCount(0);
});

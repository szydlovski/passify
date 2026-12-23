// Checks that no page of the panel is ever blank, and that what is on screen
// survives a slow or failing server. It opens every page of a running Passify
// in a real browser and holds back or breaks the API's answers there, so the
// server itself is only read from (it signs in, and changes nothing).
//
//   PASSIFY_SERVER=http://127.0.0.1:7171 PASSIFY_TOKEN_FILE=… node scripts/panel-check/check.mjs
//
// Needs Playwright (from the project or installed globally) and a Passify with
// at least one service. Never point it at a server people depend on.
import { execSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";

const base = process.env.PASSIFY_SERVER ?? "http://127.0.0.1:7171";
const token = process.env.PASSIFY_TOKEN ?? readFileSync(process.env.PASSIFY_TOKEN_FILE ?? "/opt/passify/data/api-token", "utf8").trim();

function playwright() {
  try { return createRequire(import.meta.url)("playwright"); } catch { /* not in the project */ }
  return createRequire(execSync("npm root -g").toString().trim() + "/")("playwright");
}
const { chromium } = playwright();

const get = async (path) => {
  const r = await fetch(base + "/api/v1" + path, { headers: { Authorization: "Bearer " + token } });
  if (!r.ok) throw new Error(`${path}: ${r.status}`);
  return r.json();
};

const services = await get("/services");
if (!services.length) throw new Error("this Passify has no services to open");
const pages = ["/", "/projects", "/activity", "/backups", "/drop", "/servers/local", "/update",
  ...["general", "access", "domains", "network", "backups", "integrations", "alerts", "servers"].map((s) => "/settings/" + s)];
const at = (s) => `/p/${s.project}/${s.environment}`;
pages.push(...["", "?tab=variables", "?tab=activity", "?tab=observe", "?tab=previews", "?tab=settings"].map((t) => at(services[0]) + t));
const kinds = new Map(services.map((s) => [s.kind, s]));
for (const s of kinds.values()) {
  const tabs = ["", "/deployments", "/observe", "/variables", "/settings", "/domains", "/backups", "/advanced"];
  if (s.kind !== "static") tabs.push("/logs", "/volumes");
  if (s.kind === "app") tabs.push("/cron");
  if (s.kind === "database") tabs.push("/databases");
  if (s.kind === "compose") tabs.push("/compose");
  pages.push(...tabs.map((t) => `${at(s)}/${s.name}${t}`));
}

const browser = await chromium.launch();
const signedIn = async () => {
  const c = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  const r = await c.request.post(base + "/api/v1/auth/login", { data: { secret: token } });
  if (!r.ok()) throw new Error("sign-in failed: " + r.status());
  return c;
};
const state = await (await signedIn()).storageState();
const open = async () => (await browser.newContext({ viewport: { width: 1280, height: 900 }, storageState: state })).newPage();

// Reads of the pages' own data; the sign-in check and the look come first.
const isData = (u) => u.pathname.startsWith("/api/v1/") && !/\/(events|auth\/session|appearance)$/.test(u.pathname);
const broken = { status: 500, contentType: "application/json", body: '{"error":{"code":"internal","message":"broken on purpose"}}' };

let failed = 0;
const report = (ok, what, why = "") => {
  if (!ok) failed++;
  console.log(`${ok ? "ok  " : "FAIL"} ${what}${ok || !why ? "" : ": " + why}`);
};
const until = (p, selector, timeout = 8000) => p.waitForSelector(selector, { timeout }).then(() => true, () => false);
const attempt = async (what, f) => { try { await f(); } catch (e) { report(false, what, e.message.split("\n")[0]); } };

const checks = [];
for (const path of pages) {
  checks.push(() => attempt(`${path} while the server is slow`, async () => {
    const p = await open();
    await p.route(isData, () => {}); // never answered
    await p.goto(base + path);
    // Dropping a folder and the appearance form need no data to be useful.
    const needsNone = path === "/drop" || path === "/settings/general";
    report(needsNone ? await until(p, ".main h1") : await until(p, ".main .skel"), `${path} while the server is slow`, "no skeleton");
    const lies = await p.locator(".main").innerText();
    report(!/All good|not found|No domains routed|No projects yet|No operations yet/.test(lies), `${path} claims nothing it can't know yet`, lies.slice(0, 120));
    await p.context().close();
  }));
  checks.push(() => attempt(`${path} when the server fails`, async () => {
    const p = await open();
    await p.route(isData, (r) => (r.request().method() === "GET" ? r.fulfill(broken) : r.continue()));
    await p.goto(base + path);
    report(await until(p, ".main .load-error, .main .health-bar"), `${path} when the server fails`, "no error shown");
    await p.context().close();
  }));
}

const svc = services.find((s) => s.kind === "app") ?? services[0];
checks.push(() => attempt("a project and its service open from the list at once", async () => {
  const p = await open();
  await p.goto(base + "/projects");
  await p.waitForSelector(".project-card .pill");
  await p.route(isData, () => {});
  await p.click(`.project-card[href="/p/${svc.project}"]`);
  report(await until(p, "a.svc-name", 3000), "a project opens from the list while its call hangs");
  await p.click(`a.svc-name[href="${at(svc)}/${svc.name}"]`);
  report(await until(p, ".title-row .pill", 3000), "a service opens from the list while its call hangs");
  await p.context().close();
}));
checks.push(() => attempt("a loaded page survives failed refreshes", async () => {
  const p = await open();
  await p.goto(`${base}${at(svc)}/${svc.name}/advanced`);
  await p.goto(`${base}${at(svc)}/${svc.name}/settings`);
  await p.waitForSelector(".section-body .card");
  await p.evaluate(() => { window.stillHere = true; });
  let down = true;
  await p.route(isData, (r) => (down ? r.fulfill(broken) : r.continue()));
  const look = () => p.evaluate(() => window.dispatchEvent(new Event("visibilitychange")));
  await p.waitForTimeout(5500); // past the time data counts as fresh
  await look();
  report(await until(p, ".health-bar"), "a failed refresh is said");
  report((await p.locator(".section-body .card").count()) > 0, "a failed refresh keeps the page");
  down = false;
  const back = await p.waitForSelector(".health-bar", { state: "detached", timeout: 20_000 }).then(() => true, () => false);
  report(back && (await p.evaluate(() => window.stillHere)), "the page recovers by itself, without a reload");
  await p.context().close();
}));

await Promise.all(Array.from({ length: 6 }, async () => { for (let c; (c = checks.shift());) await c(); }));
await browser.close();
console.log(failed ? `${failed} failed` : "all passed");
process.exit(failed ? 1 : 0);

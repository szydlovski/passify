// Updates a real Passify in the panel and checks the release notes on the way:
// a fake GitHub offers 2.0.0 to a server on 1.7.0, so the update page must
// show 2.0.0, 1.9.0 and 1.8.0, the update screen too, and "What's new"
// exactly once afterwards.
//
//   (cd web && pnpm run build) && node scripts/panel-check/update.mjs
//
// It needs Docker and Playwright, and builds two versions of this checkout.
// Run it where no other Passify runs: they would share the proxy container,
// which this removes at the end.
// PASSIFY_OLD=<passifyd 1.6.4> updates that build instead, with the CLI.
import { execFile, execFileSync, spawn } from "node:child_process";
import { createHash } from "node:crypto";
import fs from "node:fs";
import http from "node:http";
import { createRequire } from "node:module";
import os from "node:os";
import path from "node:path";
import { promisify } from "node:util";

const root = path.resolve(import.meta.dirname, "../..");
const { chromium } = (() => {
  try { return createRequire(import.meta.url)("playwright"); } catch { /* not in the project */ }
  return createRequire(execFileSync("npm", ["root", "-g"], { encoding: "utf8" }).trim() + "/")("playwright");
})();
if (execFileSync("docker", ["ps", "-aq", "-f", "name=^passify-caddy$"], { encoding: "utf8" }).trim()) {
  console.error("a Passify already runs here (container passify-caddy); use another machine");
  process.exit(2);
}
const dir = fs.mkdtempSync(path.join(os.tmpdir(), "passify-update-"));
const shots = process.env.SHOTS; // a folder for screenshots
const base = "http://127.0.0.1:7191";
const long = "- **Many things.** " + "A long line of notes. ".repeat(400) + "The very end.";
const notes = { "2.0.0": long, "1.9.0": "- Nine <img src=x onerror=alert(1)>.", "1.8.0": "- Eight.", "1.7.0": "- Seven." };
const old = process.env.PASSIFY_OLD;

let failed = 0;
const ok = (good, what) => { console.log(good ? "ok  " : "FAIL", what); if (!good) failed++; };
const until = async (what, f, ms = 60_000) => {
  for (const end = Date.now() + ms; Date.now() < end; await new Promise((r) => setTimeout(r, 300))) {
    const v = await Promise.resolve().then(f).catch(() => undefined);
    if (v) return v;
  }
  throw new Error("waited too long for " + what);
};

// build makes a passifyd of this checkout with another version and changelog.
function build(version) {
  const log = path.join(dir, version + ".md"), overlay = path.join(dir, version + ".json"), out = path.join(dir, "passifyd-" + version);
  const mine = Object.keys(notes).filter((v) => v <= version);
  fs.writeFileSync(log, "# What's new\n\n" + mine.map((v) => `## ${v} (2026-01-02)\n\n${notes[v]}\n`).join("\n"));
  fs.writeFileSync(overlay, JSON.stringify({ Replace: { [path.join(root, "CHANGELOG.md")]: log } }));
  execFileSync("go", ["build", "-overlay", overlay, "-tags", "embedpanel", "-ldflags", "-X main.version=" + version, "-o", out, "./cmd/passifyd"], { cwd: root, stdio: "inherit" });
  return out;
}

const next = build("2.0.0");
const exe = path.join(dir, "passifyd");
fs.copyFileSync(old ?? build("1.7.0"), exe);
fs.chmodSync(exe, 0o755);
const cli = path.join(dir, "passify");
execFileSync("go", ["build", "-o", cli, "./cmd/passify"], { cwd: root, stdio: "inherit" });

const bin = fs.readFileSync(next), arch = { x64: "amd64", arm64: "arm64" }[process.arch], asset = "passifyd-linux-" + arch;
const sum = createHash("sha256").update(bin).digest("hex") + "  " + asset + "\n";
const release = (v) => ({ tag_name: "v" + v, name: "Passify " + v, html_url: "https://github.com/x/y/releases/v" + v, published_at: "2026-01-02T00:00:00Z", body: notes[v],
  assets: [{ id: 1, name: asset, size: bin.length }, { id: 2, name: asset + ".sha256", size: sum.length }] });
const github = http.createServer((q, r) => {
  const p = q.url.split("?")[0];
  if (p.endsWith("/releases/assets/1")) return setTimeout(() => r.end(bin), 500);
  if (p.endsWith("/releases/assets/2")) return r.end(sum);
  if (p.endsWith("/releases/latest") || p.endsWith("/tags/v2.0.0")) return r.end(JSON.stringify(release("2.0.0")));
  if (p.endsWith("/releases")) return r.end(JSON.stringify(Object.keys(notes).map(release)));
  r.statusCode = 404;
  r.end("{}");
}).listen(0, "127.0.0.1");
await new Promise((r) => github.once("listening", r));

// The part of systemd that matters: start it again when it exits.
let child, stop = false;
const output = fs.openSync(path.join(dir, "log"), "a");
const env = { ...process.env, PASSIFY_DATA: path.join(dir, "data"), PASSIFY_LISTEN: "127.0.0.1:7191", PASSIFY_MESH: "off", PASSIFY_GITHUB_API: `http://127.0.0.1:${github.address().port}`, INVOCATION_ID: "test" };
const start = () => {
  child = spawn(exe, [], { env, stdio: ["ignore", output, output] });
  child.on("exit", () => { if (!stop) setTimeout(start, 1500); });
};
start();

let browser;
try {
  await until("passifyd", async () => (await fetch(base + "/api/v1/auth/session")).ok);
  const token = fs.readFileSync(path.join(dir, "data/api-token"), "utf8").trim();
  const get = async (p) => (await fetch(base + "/api/v1" + p, { headers: { Authorization: "Bearer " + token } })).json();
  // Not the Sync one: the fake GitHub answers from this process.
  const passify = async (...args) => (await promisify(execFile)(cli, args, { env: { ...process.env, PASSIFY_SERVER: base, PASSIFY_TOKEN: token } })).stdout;
  browser = await chromium.launch();
  const ctx = await browser.newContext({ viewport: { width: 1280, height: 900 } });
  await ctx.request.post(base + "/api/v1/auth/login", { data: { secret: token } });
  const page = await ctx.newPage();
  page.on("dialog", () => ok(false, "notes ran as HTML"));
  const shot = async (name) => { if (shots) await page.screenshot({ path: path.join(shots, name + ".png") }); };
  const versions = (sel) => page.locator(sel + " .versions summary b").allInnerTexts().then((x) => x.join(" "));

  if (old) {
    const was = (await get("/system")).version;
    ok((await passify("update", "--check")).includes("What's new in 2.0.0"), `${was}: the CLI shows the new version's notes`);
    ok((await passify("update")).includes("Passify 2.0.0 is running."), `${was} updates to 2.0.0`);
    await page.goto(base);
  } else {
    await page.goto(base + "/update");
    await page.locator(".update-hero.available .versions").waitFor();
    ok(await page.locator("[role=dialog]").count() === 0, "no news before the update");
    ok(await versions(".update-hero") === "2.0.0 1.9.0 1.8.0", "the update page shows every version in between");
    ok((await page.locator(".update-hero").innerText()).includes("The very end."), "long notes aren't cut");
    ok(await page.locator(".update-hero img").count() === 0, "HTML in notes stays text");
    await shot("1-before");
    const out = await passify("update", "--check");
    ok(["2.0.0", "1.9.0", "1.8.0"].every((v) => out.includes("What's new in " + v)) && out.includes("The very end."), "the CLI shows the same");
    await page.getByRole("button", { name: "Update to 2.0.0" }).click();
    await page.getByRole("button", { name: "Update and restart" }).click();
    await page.locator(".updating-screen").waitFor({ timeout: 60_000 });
    ok(await versions(".updating-screen") === "2.0.0 1.9.0 1.8.0", "the update screen shows them while Passify restarts");
    await shot("2-during");
  }
  const news = page.locator("[role=dialog]", { hasText: "What's new in Passify 2.0.0" });
  await news.waitFor({ timeout: 90_000 });
  ok((await get("/system")).version === "2.0.0", "2.0.0 runs");
  ok(await versions("[role=dialog]") === (old ? "2.0.0 1.9.0 1.8.0 1.7.0" : "2.0.0 1.9.0 1.8.0"), "What's new has every version since the old one");
  await shot("3-after");
  await page.getByRole("button", { name: "Got it" }).click();
  await until("the panel to say it was read", async () => (await (await ctx.request.get(base + "/api/v1/system/whats-new")).json()).versions.length === 0);
  await page.reload();
  await page.locator(".page-head h1").first().waitFor();
  await page.waitForTimeout(1500);
  ok(await news.count() === 0, "and shows once");
  await page.goto(base + "/update/versions");
  await page.locator(".versions").waitFor();
  ok(await versions(".main") === "2.0.0 1.9.0 1.8.0 1.7.0", "all versions are listed");
  await shot("4-versions");
} catch (e) {
  ok(false, e.message.split("\n")[0]);
  console.log(fs.readFileSync(path.join(dir, "log"), "utf8").split("\n").slice(-15).join("\n"));
} finally {
  await browser?.close();
  stop = true;
  child?.kill();
  github.close();
  await new Promise((r) => setTimeout(r, 1000));
  try { execFileSync("docker", ["rm", "-f", "passify-caddy"], { stdio: "ignore" }); } catch { /* it never started */ }
  fs.rmSync(dir, { recursive: true, force: true });
}
console.log(failed ? `${failed} failed` : "all passed");
process.exit(failed ? 1 : 0);

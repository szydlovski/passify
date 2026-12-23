// Opens pages of the panel in a real browser and prints, as JSON, how long
// each took to show something and to show its content. main.go runs it:
//   PASSIFY_SERVER=… PASSIFY_TOKEN=… node panel.mjs <project> <service> <times>
import { execSync } from "node:child_process";
import { createRequire } from "node:module";

const base = process.env.PASSIFY_SERVER, token = process.env.PASSIFY_TOKEN;
const [project, service, times] = process.argv.slice(2);

function playwright() {
  try { return createRequire(import.meta.url)("playwright"); } catch { /* not in the project */ }
  return createRequire(execSync("npm root -g").toString().trim() + "/")("playwright");
}
const { chromium } = playwright();

const pages = {
  overview: ["/", project],
  "project page": [`/p/${project}`, service],
  "service page": [`/p/${project}/production/${service}`, service],
};
// A phone on a poor connection: 1.6 Mbit/s and 150 ms there and back.
const slow = { offline: false, latency: 150, downloadThroughput: 200_000, uploadThroughput: 94_000 };

const browser = await chromium.launch();
const out = [];
for (const [net, limits] of [["", null], [" on a slow connection", slow]]) {
  for (const [name, [path, text]] of Object.entries(pages)) {
    for (let i = 0; i < Number(times); i++) {
      const c = await browser.newContext({ viewport: { width: 1280, height: 900 } });
      const r = await c.request.post(base + "/api/v1/auth/login", { data: { secret: token } });
      if (!r.ok()) throw new Error("sign-in failed: " + r.status());
      const p = await c.newPage();
      if (limits) {
        const cdp = await c.newCDPSession(p);
        await cdp.send("Network.enable");
        await cdp.send("Network.emulateNetworkConditions", limits);
      }
      const shown = () => p.locator("main").getByText(text, { exact: true }).first().waitFor({ timeout: 60_000 });
      const open = async (what) => {
        const began = Date.now();
        await p.goto(base + path, { waitUntil: "commit" });
        await shown();
        const content = Date.now() - began;
        const first = await p.evaluate(() => performance.getEntriesByName("first-contentful-paint")[0]?.startTime ?? null);
        if (first !== null) out.push({ name: `${what}${name}${net}, first sight`, ms: first });
        out.push({ name: `${what}${name}${net}, its content`, ms: content });
      };
      await open("first visit: ");
      await open("again: "); // with the browser's cache
      await c.close();
    }
  }
}
await browser.close();
console.log(JSON.stringify(out));

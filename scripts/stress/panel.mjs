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

// Where each is, and what only shows once its data is there.
const pages = {
  overview: ["/", /services running/],
  "project page": [`/p/${project}`, new RegExp(`^${service}$`)],
  "service page": [`/p/${project}/production/${service}`, /^Running$/],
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
      // The page itself notes the frame its content appears in: asking it
      // from here comes up to half a second late.
      await p.addInitScript(({ source, flags }) => {
        const text = new RegExp(source, flags);
        // Something to see: the loading screen, or the page. The browser's
        // own first-contentful-paint leaves out a spinner drawn with borders.
        const seen = () => {
          const e = document.querySelector(".boot .spinner, main");
          if (e && e.getClientRects().length && performance.getEntriesByName("first-paint").length) window.__seen = performance.now();
          else requestAnimationFrame(seen);
        };
        requestAnimationFrame(seen);
        const look = () => {
          const main = document.querySelector("main");
          if (main && [...main.querySelectorAll("*")].some((e) => !e.children.length && text.test(e.textContent.trim()) || text.test([...e.childNodes].filter((n) => n.nodeType === 3).map((n) => n.data).join("").trim()))) {
            window.__shown = performance.now();
          } else requestAnimationFrame(look);
        };
        requestAnimationFrame(look);
      }, { source: text.source, flags: text.flags });
      const open = async (what) => {
        await p.goto(base + path, { waitUntil: "commit" });
        await p.waitForFunction(() => window.__shown, null, { timeout: 60_000 });
        const [first, content] = await p.evaluate(() => [window.__seen ?? null, window.__shown]);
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

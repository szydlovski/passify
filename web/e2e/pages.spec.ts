import { test, expect, dialog, everyPage, server, signIn, type Api } from "./passify";
import type { Page } from "@playwright/test";

const secrets = ["planted-env-2291", "planted-file-8846", "planted-shared-1173"];

// A service of each kind, with something in every tab.
async function fill(api: Api, project: string) {
  await api.project(project);
  await api.call("PUT", `/projects/${project}/variables`, { values: { production: { SHARED: secrets[2] } } });
  await api.service(project, "web", { kind: "app", image: "nginx:alpine", domains: [{ host: `${project}.localhost`, port: 80, https: false }],
    env: { SECRET: secrets[0], SHARED: "${{env.SHARED}}" }, files: [{ target: "/etc/secret.conf", content: secrets[1], secret: true }],
    volumes: [{ name: "data", target: "/data" }], cron: [{ name: "tidy", schedule: "0 4 * * *", command: "true" }] });
  await api.service(project, "db", { kind: "database", database: { engine: "postgres", version: "17-alpine" } });
  await api.service(project, "stack", { kind: "compose", compose: { inline: "services:\n  one:\n    image: nginx:alpine\n  two:\n    image: nginx:alpine\n" } });
  const all = await api.call<{ kind: string; project: string; environment: string; name: string }[]>("GET", "/services");
  return everyPage(all.filter((s) => s.project === project));
}

async function look(page: Page, path: string) {
  await page.goto(path);
  await expect(page.locator(".main h1").first(), path).toBeVisible();
  await expect(page.locator(".main .skel"), `${path} finishes loading`).toHaveCount(0);
  await expect(page.locator(".main .load-error"), path).toHaveCount(0);
}

test("every page opens without errors, also on a phone", async ({ signedIn: page, another, api }) => {
  test.setTimeout(240_000);
  const pages = await fill(api, "tour");
  for (const path of pages) await look(page, path);

  const context = await another({ viewport: { width: 360, height: 740 }, isMobile: true, hasTouch: true });
  await signIn(context);
  const phone = await context.newPage();
  const wide: string[] = [];
  for (const path of pages) {
    await look(phone, path);
    const over = await phone.evaluate(() => {
      const px = document.documentElement.scrollWidth - document.documentElement.clientWidth;
      if (px <= 0) return "";
      const out = [...document.querySelectorAll(".main *")].filter((e) => e.getBoundingClientRect().right > innerWidth + 1);
      return `${px} px, by ${out.slice(0, 4).map((e) => `<${e.tagName.toLowerCase()} class="${e.className}">`).join(" ")} ${out.at(-1)?.textContent?.slice(0, 200)}`;
    });
    if (over) wide.push(`${path}: ${over}`);
  }
  expect(wide, "pages wider than the phone").toEqual([]);
});

test("a long word in a failure doesn't widen the phone's overview", async ({ another, api }) => {
  await api.project("long");
  await api.service("long", "web", { kind: "app", image: "nginx:alpine" });
  const context = await another({ viewport: { width: 360, height: 740 }, isMobile: true, hasTouch: true });
  await signIn(context);
  const phone = await context.newPage();
  const word = "ghcr.io/someone/" + "a-name-without-an-end-".repeat(5) + ":1";
  await phone.route(/\/api\/v1\/operations(\?|$)/, async (route) => {
    const answer = await route.fetch();
    const [op] = await answer.json();
    await route.fulfill({ response: answer, json: [{ ...op, kind: `deploy ${word}`, state: "failed", error: `${word}: not found` }] });
  });
  await phone.goto("/");
  await expect(phone.getByText(`${word}: not found`)).toBeVisible();
  expect(await phone.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
});

test("a read-only sign-in sees everything, changes nothing and gets no secret", async ({ signedIn: page, another, api }) => {
  test.setTimeout(240_000);
  const pages = await fill(api, "guests");
  await page.goto("/settings/access");
  await page.getByRole("button", { name: "Create a read-only token" }).click();
  const secret = await page.getByLabel("New read-only token").first().inputValue();
  expect(secret).toMatch(/^pfv_/);

  const guest = await (await another()).newPage();
  const leaks: string[] = [];
  const reads: Promise<void>[] = [];
  guest.on("response", (r) => {
    if (!r.url().startsWith(`${server}/api/`) || /event-stream/.test(r.headers()["content-type"] ?? "")) return;
    reads.push(r.text().then((body) => { for (const s of secrets) if (body.includes(s)) leaks.push(`${r.url()}: ${s}`); }, () => {}));
  });
  await guest.goto("/");
  await guest.getByLabel("API token").fill(secret);
  await guest.getByRole("button", { name: "Sign in" }).click();
  await expect(guest.getByText("Read-only access")).toBeVisible();

  const changes = /^(Save|Deploy$|New |Add |Create|Delete|Remove|Restart|Stop|Restore|Back up now|Run |Replace|Turn off|Show key|Review|Rename|Clean up|Schedule|Install|Choose|change$|Settings$|Wake|Sleep)/;
  const offered: string[] = [];
  for (const path of pages) {
    await look(guest, path);
    for (const b of await guest.locator(".main").getByRole("button", { name: changes }).all())
      if (await b.isVisible() && await b.isEnabled()) offered.push(`${path}: ${await b.innerText() || await b.getAttribute("aria-label")}`);
    if (path === "/update") for (const c of await guest.locator(".main").locator("input, select").all()) if (await c.isVisible() && await c.isEnabled()) offered.push(`${path}: a field`);
  }
  await expect(dialog(guest)).toHaveCount(0);
  await guest.close(); // ends the answers still streaming, such as logs
  await Promise.all(reads);
  expect(leaks, "secrets sent to a read-only browser").toEqual([]);
  expect(offered, "buttons a read-only sign-in can press").toEqual([]);
});

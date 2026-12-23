import { execFileSync } from "node:child_process";
import { test as base, expect, type APIRequestContext, type Browser, type BrowserContext, type Page } from "@playwright/test";

export { expect };

function need(name: string): string {
  const v = process.env[name];
  if (!v) throw new Error(`${name} isn't set: start the tests with web/e2e/run.sh`);
  return v;
}
export const server = need("PASSIFY_SERVER");
export const token = need("PASSIFY_TOKEN");
const main = need("MAIN");

type Service = { id: string; name: string; status: string };
type Operation = { id: string; state: string; error?: string };

// Api sets up what a test starts from. What a test is about goes through the panel.
export class Api {
  constructor(private request: APIRequestContext) {}

  async call<T>(method: string, path: string, data?: unknown): Promise<T> {
    const r = await this.request.fetch(`${server}/api/v1${path}`, { method, data, headers: { Authorization: `Bearer ${token}` } });
    if (!r.ok()) throw new Error(`${method} ${path}: ${r.status()} ${await r.text()}`);
    return (r.status() === 204 ? undefined : await r.json()) as T;
  }

  async project(name: string) {
    await this.call("POST", "/projects", { name });
  }

  // Creates a service, deploys it and waits until it runs.
  async service(project: string, name: string, spec: object): Promise<Service> {
    const made = await this.call<{ service: Service; operation: Operation }>("POST", "/services", { project, name, spec, deploy: true });
    let op = made.operation;
    await expect.poll(async () => {
      op = await this.call<Operation>("GET", `/operations/${op.id}`);
      return op.state;
    }, { message: `deploy ${project}/${name}`, timeout: 60_000 }).toMatch(/succeeded|failed/);
    if (op.state === "failed") throw new Error(`deploy ${project}/${name}: ${op.error}`);
    return made.service;
  }
}

// The status and body of a domain, asked for through Passify's proxy.
export async function visit(request: APIRequestContext, host: string, path = "/", headers: Record<string, string> = {}) {
  // The proxy drops a connection now and then while it loads new routes
  // (a few in a thousand under load), so one that is cut is asked again.
  const r = await request.get(`http://${new URL(server).hostname}${path}`, { headers: { Host: host, ...headers }, maxRedirects: 0, maxRetries: 1 });
  return { status: r.status(), body: await r.text(), headers: r.headers() };
}

// Runs a command on the server.
export const onServer = (...command: string[]) => execFileSync("docker", ["exec", main, ...command], { encoding: "utf8", stdio: "pipe" }).trim();

// Runs a query in a database service's container, or in a compose stack's.
export function sql(project: string, service: string, query: string, database = service, part?: string): string {
  const inside = (...args: string[]) => onServer("docker", ...args);
  const inStack = part ? ["--filter", `label=com.docker.compose.service=${part}`] : [];
  const container = inside("ps", "-q", "--filter", `name=^${project}-production-${service}-`, ...inStack).split("\n")[0];
  return inside("exec", container, "sh", "-c", 'psql -qtAX -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$1" -c "$2"', "sh", database, query);
}

// Any console error, console warning or uncaught exception on any page.
function listen(context: BrowserContext, problems: string[]) {
  context.on("console", (m) => {
    if (m.type() === "error" || m.type() === "warning") problems.push(`${m.type()} on ${m.page()?.url()}: ${m.text()} (${m.location().url})`);
  });
  context.on("weberror", (e) => problems.push(`exception on ${e.page()?.url()}: ${e.error().stack ?? e.error()}`));
}

export async function signIn(context: BrowserContext, secret = token) {
  const r = await context.request.post(`${server}/api/v1/auth/login`, { data: { secret } });
  expect(r.ok(), `sign-in: ${r.status()}`).toBe(true);
}

type Fixtures = {
  api: Api;
  // Console errors a test causes on purpose. All others fail it.
  allowed: RegExp[];
  problems: string[];
  // A second person's browser, watched like the first.
  another: (options?: Parameters<Browser["newContext"]>[0]) => Promise<BrowserContext>;
  signedIn: Page;
};

export const test = base.extend<Fixtures>({
  allowed: async ({}, use) => { await use([]); },
  problems: async ({ allowed }, use) => {
    const problems: string[] = [];
    await use(problems);
    expect(problems.filter((p) => !allowed.some((a) => a.test(p))), "problems in the browser's console").toEqual([]);
  },
  context: async ({ context, problems }, use) => {
    listen(context, problems);
    await use(context);
  },
  another: async ({ browser, problems }, use) => {
    const open: BrowserContext[] = [];
    await use(async (options) => {
      const c = await browser.newContext({ baseURL: server, ...options });
      c.setDefaultTimeout(15_000);
      listen(c, problems);
      open.push(c);
      return c;
    });
    for (const c of open) await c.close();
  },
  api: async ({ request }, use) => { await use(new Api(request)); },
  signedIn: async ({ context, page }, use) => {
    await signIn(context);
    await use(page);
  },
});

export const dialog = (page: Page) => page.getByRole("dialog");
export const statusOf = (page: Page) => page.locator(".title-row .pill");

// Saves pending changes on a service's page and puts them live. Afterwards the
// panel shows the deployment.
export async function saveAndDeploy(page: Page) {
  await page.getByRole("button", { name: "Review & save" }).click();
  await dialog(page).getByRole("button", { name: /^Save & (deploy|update routes)/ }).click();
  await expect(dialog(page)).toBeHidden();
}

// Every page of the panel, given a service of each kind that exists.
export function everyPage(services: { kind: string; project: string; environment: string; name: string }[]): string[] {
  const pages = ["/", "/projects", "/activity", "/backups", "/drop", "/servers/local", "/update",
    ...["general", "access", "domains", "network", "backups", "integrations", "alerts", "servers"].map((s) => `/settings/${s}`)];
  const at = (s: { project: string; environment: string }) => `/p/${s.project}/${s.environment}`;
  pages.push(...["", "variables", "activity", "observe", "previews", "settings"].map((t) => at(services[0]) + (t && `?tab=${t}`)));
  for (const s of new Map(services.map((s) => [s.kind, s])).values()) {
    const tabs = ["", "deployments", "observe", "variables", "settings", "domains", "backups", "advanced"];
    if (s.kind !== "static") tabs.push("logs", "volumes");
    if (s.kind === "app") tabs.push("cron");
    if (s.kind === "database") tabs.push("databases");
    if (s.kind === "compose") tabs.push("compose");
    pages.push(...tabs.map((t) => `${at(s)}/${s.name}${t && "/" + t}`));
  }
  return pages;
}

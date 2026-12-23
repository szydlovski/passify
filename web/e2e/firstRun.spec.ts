import { test, expect, token, dialog, statusOf, visit } from "./passify";

// Runs before every other file, on a Passify nobody has used.
test("from the first sign-in to a running service", async ({ page, request, allowed }) => {
  allowed.push(/status of 401/); // the wrong token below
  await page.goto("/");
  await page.getByLabel("API token").fill("pfy_wrong");
  await page.getByRole("button", { name: "Sign in" }).click();
  await expect(page.locator(".error-box")).toBeVisible();
  await page.getByLabel("API token").fill(token);
  await page.getByRole("button", { name: "Sign in" }).click();

  await expect(page.getByText("0 of 4 done")).toBeVisible();
  await page.getByRole("link", { name: "Open projects" }).click();
  await page.getByRole("button", { name: "New project" }).first().click();
  await dialog(page).getByLabel("Name").fill("first");
  await dialog(page).getByRole("button", { name: "Create project" }).click();

  await expect(page.getByRole("heading", { name: "first" })).toBeVisible();
  await page.getByRole("button", { name: "New service" }).first().click();
  await dialog(page).getByRole("radio", { name: /Docker image/ }).click();
  await dialog(page).getByLabel("Image").fill("nginx:alpine");
  await dialog(page).getByRole("button", { name: "Next" }).click();
  await dialog(page).getByLabel("Name").fill("web");
  await dialog(page).getByLabel("Domain").fill("first.localhost");
  await dialog(page).getByLabel("Port").fill("80");
  await dialog(page).getByRole("button", { name: "Create and deploy" }).click();

  await expect(dialog(page)).toBeHidden();
  await page.goto("/p/first/production/web");
  await expect(statusOf(page)).toHaveText("Running", { timeout: 60_000 });
  await expect.poll(async () => (await visit(request, "first.localhost")).status).toBe(200);

  await page.goto("/");
  await expect(page.getByText("1 of 4 done")).toBeVisible();
  await page.getByRole("button", { name: "Sign out" }).click();
  await expect(page.getByLabel("API token")).toBeVisible();
  await page.goto("/p/first/production/web");
  await expect(page.getByLabel("API token")).toBeVisible();
});

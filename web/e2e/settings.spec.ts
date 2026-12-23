import { test, expect } from "./passify";

test("the name and theme are kept, and show before signing in", async ({ signedIn: page, another }) => {
  await page.goto("/settings/general");
  await page.getByLabel("Name", { exact: false }).first().fill("Test bench");
  await page.getByRole("radio", { name: /Paper/ }).click();
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await expect(page.getByRole("link", { name: "Test bench" })).toBeVisible();
  const other = await (await another()).newPage();
  await other.goto("/");
  await expect(other.locator(".login-card")).toContainText("Test bench");
  await page.reload();
  await expect(page.getByRole("radio", { name: /Paper/ })).toBeChecked();
});

test("the backup key can be shown and copied", async ({ signedIn: page }) => {
  await page.goto("/settings/backups");
  await page.getByRole("button", { name: "Show key" }).click();
  await page.getByRole("button", { name: /Copy/ }).last().click();
  await expect(page.getByText("Backup key copied")).toBeVisible();
});

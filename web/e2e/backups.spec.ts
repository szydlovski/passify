import { test, expect, dialog, sql } from "./passify";

test("a database is backed up, restored next to the old one, and over it", async ({ signedIn: page, api }) => {
  await api.project("safe");
  await api.service("safe", "db", { kind: "database", database: { engine: "postgres", version: "17-alpine" } });
  sql("safe", "db", "create table notes (body text); insert into notes values ('keep me')");

  await page.goto("/p/safe/production/db/backups");
  await page.getByLabel("database db").check();
  await page.getByRole("button", { name: "Save", exact: true }).click();
  await page.getByRole("button", { name: "Back up now" }).click();
  await expect(page.getByRole("row", { name: /OK .*database db.*verified/ })).toBeVisible({ timeout: 60_000 });

  sql("safe", "db", "update notes set body = 'ruined'");
  await page.getByRole("button", { name: "Restore…" }).click();
  await dialog(page).getByRole("button", { name: "Restore into db_restored" }).click();
  await expect.poll(() => { try { return sql("safe", "db", "select body from notes", "db_restored"); } catch { return ""; } }, { timeout: 60_000 }).toBe("keep me");
  expect(sql("safe", "db", "select body from notes")).toBe("ruined");

  await page.goto("/p/safe/production/db/backups");
  await page.getByRole("button", { name: "Restore…" }).click();
  await dialog(page).getByRole("radio", { name: "Replace an existing database" }).check();
  await dialog(page).getByRole("button", { name: /^(Restore|Replace)/ }).click();
  await expect.poll(() => { try { return sql("safe", "db", "select body from notes"); } catch { return ""; } }, { timeout: 60_000 }).toBe("keep me");
});

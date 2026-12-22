// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) 2026 ElcanoTek, Inc.
"use strict";

const { test, expect } = require("@playwright/test");
const { resetFixture, expectNoHorizontalOverflow, expectNoSeriousAxeViolations } = require("./helpers");

test.beforeEach(async ({ request }) => resetFixture(request));

test("expired session on admin detail shows one accessible dialog across parallel 401s and preserves return URL", async ({ page }) => {
  await page.route("**/api/v1/admin/**", (route) =>
    route.fulfill({
      status: 401,
      contentType: "application/json",
      body: JSON.stringify({ error: "not signed in", code: "no_session" }),
    })
  );

  // /admin/<slug> fires page detail + page switcher requests in parallel.
  await page.goto("/admin/long/client/q2-report?tab=versions");

  const dialogs = page.locator('dialog[data-session-expired="true"]');
  await expect(dialogs).toHaveCount(1);
  const dialog = dialogs.first();
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("heading", { name: "Your session has expired" })).toBeVisible();
  await expect(dialog).toContainText("Sign in again to continue. You'll return to this page.");

  const signIn = dialog.getByRole("link", { name: "Sign in again" });
  await expect(signIn).toBeVisible();
  await expect(signIn).toBeFocused();
  await expect(signIn).toHaveAttribute(
    "href",
    "/auth/login?next=%2Fadmin%2Flong%2Fclient%2Fq2-report%3Ftab%3Dversions"
  );

  await expectNoHorizontalOverflow(page);
  await expectNoSeriousAxeViolations(page, "session expired dialog (dark)");

  // Check light theme contrast too (loaded via Flag's theme preference, not mid-transition).
  await page.evaluate(() => localStorage.setItem("flag-theme-preference", "light"));
  await page.reload();
  await expect(page.locator("html")).toHaveAttribute("data-theme", "light");
  await expect(dialogs).toHaveCount(1);
  await expectNoSeriousAxeViolations(page, "session expired dialog (light)");

  // Dismissing reveals a clean session-expired fallback panel (no raw "Unauthorized" / "not signed in").
  await page.keyboard.press("Escape");
  await expect(dialogs).toHaveCount(0);
  await expect(page.locator("#app")).toContainText("Your session has expired");
  await expect(page.locator("#app")).not.toContainText("not signed in");
  await expect(page.locator("#app")).not.toContainText("Unauthorized");
  await expect(page.locator("#app").getByRole("link", { name: "Sign in again" })).toHaveAttribute(
    "href",
    "/auth/login?next=%2Fadmin%2Flong%2Fclient%2Fq2-report%3Ftab%3Dversions"
  );
});

test("expired session during an admin form submission is non-destructive and preserves typed input", async ({ page }) => {
  await page.goto("/admin");
  await expect(page.getByRole("heading", { level: 1, name: "Client pages" })).toBeVisible();

  await page.locator(".page-heading__actions").getByRole("button", { name: "New page" }).click();
  const createDialog = page.getByRole("dialog", { name: "New page" });
  await expect(createDialog).toBeVisible();
  await createDialog.getByLabel("Slug").fill("northwind/draft-notes");
  await createDialog.getByLabel("Title (optional)").fill("Unsaved draft title");

  // Expire the session right before submission.
  await page.route("**/api/v1/admin/pages", (route) =>
    route.request().method() === "POST"
      ? route.fulfill({
          status: 401,
          contentType: "application/json",
          body: JSON.stringify({ error: "not signed in", code: "no_session" }),
        })
      : route.continue()
  );

  await createDialog.getByRole("button", { name: "Create page" }).click();

  const expired = page.locator('dialog[data-session-expired="true"]');
  await expect(expired).toHaveCount(1);
  await expect(expired).toBeVisible();
  await expect(expired.getByRole("link", { name: "Sign in again" })).toHaveAttribute(
    "href",
    "/auth/login?next=%2Fadmin"
  );

  // Dismissing the session-expired dialog leaves the open form and typed values intact.
  await expired.getByRole("button", { name: "Dismiss" }).click();
  await expect(expired).toHaveCount(0);
  await expect(createDialog).toBeVisible();
  await expect(createDialog.getByLabel("Slug")).toHaveValue("northwind/draft-notes");
  await expect(createDialog.getByLabel("Title (optional)")).toHaveValue("Unsaved draft title");
  await expect(createDialog).toContainText("Your session has expired. Sign in again to continue.");
  await expect(createDialog).not.toContainText("not signed in");
});

test("non-401 errors (403, 500, network) never show the session-expired dialog", async ({ page }) => {
  await page.route("**/api/v1/admin/templates", (route) =>
    route.fulfill({
      status: 403,
      contentType: "application/json",
      body: JSON.stringify({ error: "Elcano staff only", code: "not_admin" }),
    })
  );
  await page.goto("/admin/templates");
  await expect(page.locator("#app")).toContainText("Elcano staff only");
  await expect(page.locator('dialog[data-session-expired="true"]')).toHaveCount(0);

  await page.unroute("**/api/v1/admin/templates");
  await page.route("**/api/v1/admin/portals", (route) =>
    route.fulfill({
      status: 500,
      contentType: "application/json",
      body: JSON.stringify({ error: "internal error", code: "internal_error" }),
    })
  );
  await page.goto("/admin/portals");
  await expect(page.locator("#app")).toContainText("Couldn't load partner portals");
  await expect(page.locator('dialog[data-session-expired="true"]')).toHaveCount(0);
});

test("session-expired dialog localizes copy and preserves language preference (Spanish and RTL Arabic)", async ({ page }) => {
  await page.route("**/api/v1/admin/templates", (route) =>
    route.fulfill({
      status: 401,
      contentType: "application/json",
      body: JSON.stringify({ error: "not signed in", code: "no_session" }),
    })
  );

  await page.goto("/admin/templates?lang=es");
  const dialog = page.locator('dialog[data-session-expired="true"]');
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("heading", { name: "Tu sesión ha caducado" })).toBeVisible();
  await expect(dialog.getByRole("link", { name: "Volver a iniciar sesión" })).toHaveAttribute(
    "href",
    "/auth/login?next=%2Fadmin%2Ftemplates%3Flang%3Des&lang=es"
  );

  await page.goto("/admin/templates?lang=ar");
  await expect(page.locator("html")).toHaveAttribute("dir", "rtl");
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("heading", { name: "انتهت صلاحية جلستك" })).toBeVisible();
  await expect(dialog.getByRole("link", { name: "تسجيل الدخول مجدداً" })).toHaveAttribute(
    "href",
    "/auth/login?next=%2Fadmin%2Ftemplates%3Flang%3Dar&lang=ar"
  );
  await expectNoHorizontalOverflow(page);
  await expectNoSeriousAxeViolations(page, "session expired dialog (RTL Arabic)");
});

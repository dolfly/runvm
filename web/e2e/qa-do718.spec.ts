import { test, expect } from "@playwright/test";

// TO (rd_test) independent UI cross-checks for DO-718, written without
// reference to the implementation's own e2e: deepest-level JSON toggling,
// deep-linked icon view, search in icon view, zip (not gz) archive preview
// and extract, mkdir inside a subdirectory, and empty-dir visibility in the
// tree panel (the dev tests only assert the list body).

const USER = "admin";
const PASS = "secret123";

// docs/ dir, docs/inner.txt "zip inner content", top.md "# zip md title"
const ZIP_B64 =
  "UEsDBBQAAAAAAFCnll0AAAAAAAAAAAAAAAAFAAAAZG9jcy9QSwMEFAAAAAAAUKeWXcK6lokRAAAAEQAAAA4AAABkb2NzL2lubmVyLnR4dHppcCBpbm5lciBjb250ZW50UEsDBBQAAAAAAFCnll126k5oDwAAAA8AAAAGAAAAdG9wLm1kIyB6aXAgbWQgdGl0bGUKUEsBAhQDFAAAAAAAUKeWXQAAAAAAAAAAAAAAAAUAAAAAAAAAAAAQAP1BAAAAAGRvY3MvUEsBAhQDFAAAAAAAUKeWXcK6lokRAAAAEQAAAA4AAAAAAAAAAAAAAIABIwAAAGRvY3MvaW5uZXIudHh0UEsBAhQDFAAAAAAAUKeWXXbqTmgPAAAADwAAAAYAAAAAAAAAAAAAAIABYAAAAHRvcC5tZFBLBQYAAAAAAwADAKMAAACTAAAAAAA=";

async function login(page: import("@playwright/test").Page) {
  await page.goto("/");
  await expect(page.locator(".login-col")).toBeVisible();
  await page.locator('input[autocomplete="username"]').fill(USER);
  await page.locator('input[type="password"]').fill(PASS);
  await page.locator(".login-btn").click();
  await expect(page.locator(".topbar")).toBeVisible({ timeout: 15000 });
}

test("qa: json tree toggles at the deepest level and around the root", async ({ page }) => {
  await login(page);
  await page.evaluate(async () => {
    await fetch("/api/resources/file", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        name: "deep.json",
        content: JSON.stringify({ l1: { l2: { l3: { l4: { l5: { leaf: 42 } } } } } }),
      }),
    });
  });
  await page.goto("/resources/files");
  await page.locator(".files-list-body tr", { hasText: "deep.json" }).click();
  await expect(page.locator(".json-tree")).toBeVisible();

  // defaultDepth=2 and the root object is depth 0: l1's container is depth 1
  // (open), l2's container is depth 2 — the first closed level.
  const l2Key = page.locator(".json-tree .jk", { hasText: "l2" }).first();
  const l3Key = page.locator(".json-tree .jk", { hasText: "l3" }).first();
  const l4Key = page.locator(".json-tree .jk", { hasText: "l4" }).first();
  const l5Key = page.locator(".json-tree .jk", { hasText: "l5" }).first();
  const leafKey = page.locator(".json-tree .jk", { hasText: "leaf" }).first();
  await expect(l2Key).toBeVisible();
  await expect(l3Key).toBeHidden();

  // Expand the chain down to the deepest container, then toggle the deepest.
  await page.locator(".json-tree .jline", { has: page.locator(".jk", { hasText: "l2" }) }).first().click();
  await expect(l3Key).toBeVisible();
  await page.locator(".json-tree .jline", { has: page.locator(".jk", { hasText: "l3" }) }).first().click();
  await expect(l4Key).toBeVisible();
  await page.locator(".json-tree .jline", { has: page.locator(".jk", { hasText: "l4" }) }).first().click();
  await expect(l5Key).toBeVisible();
  await page.locator(".json-tree .jline", { has: page.locator(".jk", { hasText: "l5" }) }).first().click();
  await expect(leafKey).toBeVisible();
  // Collapse the deepest container and re-expand it (the original bug: it
  // could never be opened again).
  await page.locator(".json-tree .jline", { has: page.locator(".jk", { hasText: "l5" }) }).first().click();
  await expect(leafKey).toBeHidden();
  await page.locator(".json-tree .jline", { has: page.locator(".jk", { hasText: "l5" }) }).first().click();
  await expect(leafKey).toBeVisible();

  // Collapse the root's child (l1's container): everything below hides;
  // re-expanding restores the inner state (l5 was left open, so the leaf is
  // immediately visible).
  await page.locator(".json-tree .jline", { has: page.locator(".jk", { hasText: "l1" }) }).first().click();
  await expect(l2Key).toBeHidden();
  await page.locator(".json-tree .jline", { has: page.locator(".jk", { hasText: "l1" }) }).first().click();
  await expect(leafKey).toBeVisible();
});

test("qa: icon view deep link renders grid and search filters icons", async ({ page }) => {
  await login(page);
  // Deep link straight into icon view — no toggle click involved.
  await page.goto("/resources/files?path=user&view=icons");
  await expect(page.locator(".files-icons")).toBeVisible();
  // Reload keeps the icon view (state lives in the URL).
  await page.reload();
  await expect(page.locator(".files-icons")).toBeVisible();

  // Search filters the icon grid too, not just the table. Search scope is
  // the current directory's direct children, so enter docs/ first.
  await page.locator(".files-icons .file-icon-name", { hasText: "docs" }).click();
  await expect(page.locator(".files-icons")).toBeVisible();
  await page.locator(".files-list-pane .editor-bar .search input").fill("e2e.json");
  await expect(page.locator(".files-icons .file-icon-name")).toHaveCount(1);
  await expect(page.locator(".files-icons .file-icon-name").first()).toHaveText("e2e.json");
  await page.locator(".files-list-pane .editor-bar .search input").fill("no-such-file-zz");
  await expect(page.locator(".files-icons")).toHaveCount(0);
});

test("qa: zip archive two-column preview, member read, extract (UI)", async ({ page }) => {
  await login(page);
  await page.evaluate(async (b64) => {
    const bytes = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
    const fd = new FormData();
    fd.append("file", new Blob([bytes]), "pack.zip");
    fd.append("target", "pack.zip");
    await fetch("/api/upload", { method: "POST", body: fd });
  }, ZIP_B64);

  await page.goto("/resources/files");
  await page.locator(".files-list-body tr", { hasText: "pack.zip" }).click();
  await expect(page.locator(".archive-split")).toBeVisible();

  // Left column: member summary (name/size/type), including the dir entry.
  await expect(page.locator(".archive-list")).toContainText("docs");
  await expect(page.locator(".archive-list")).toContainText("docs/inner.txt");
  await expect(page.locator(".archive-list")).toContainText("top.md");

  // Clicking a member shows its content on the right; a md member renders.
  await page.locator(".archive-list-body tr", { hasText: "docs/inner.txt" }).click();
  await expect(page.locator(".archive-view")).toContainText("zip inner content");
  await page.locator(".archive-list-body tr", { hasText: "top.md" }).click();
  await expect(page.locator(".archive-view .prose")).toContainText("zip md title");

  // Extract into the current directory via the UI button.
  await page.locator(".files-view-pane .editor-bar button", { hasText: "解压到当前目录" }).click();
  await expect(page.locator(".toast.ok")).toBeVisible({ timeout: 10000 });
  await expect(page.locator(".files-list-body")).toContainText("docs");
  await expect(page.locator(".files-list-body")).toContainText("top.md");
});

test("qa: mkdir inside a subdirectory lands in that subdirectory", async ({ page }) => {
  await login(page);
  await page.goto("/resources/files");
  // enter the pre-seeded docs/ dir, then create a nested folder there
  await page.locator(".files-list-body tr", { hasText: "docs" }).click();
  await page.locator(".files-list-pane .editor-bar button", { hasText: "新建文件夹" }).click();
  await page.locator(".dialog input").fill("sub/nested");
  await page.locator(".dialog button", { hasText: "创建" }).click();
  await expect(page.locator(".toast.ok")).toBeVisible({ timeout: 10000 });
  await expect(page.locator(".files-list-body")).toContainText("sub");
  // it must be docs/sub, not root-level sub
  await page.locator(".files-list-pane .editor-bar button[title='..']").click();
  await expect(page.locator(".files-list-body")).not.toContainText("sub");
});

test("qa: empty folder is visible in the tree panel, not just the list", async ({ page }) => {
  await login(page);
  await page.evaluate(async () => {
    await fetch("/api/resources/mkdir", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ name: "emptydir/inner" }),
    });
  });
  await page.goto("/resources/files");
  const tree = page.locator(".file-tree");
  await expect(tree).toContainText("emptydir");
  // expand the tree node: the empty inner dir must show too
  await tree.locator("text=emptydir").first().click();
  await expect(tree).toContainText("inner");
});

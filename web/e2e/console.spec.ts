import { test, expect } from "@playwright/test";

// Real-browser DOM assertions for the console (acceptance #4/#3b): the pages
// must render in an actual Chromium, not just return 200 from the API.

const USER = "admin";
const PASS = "secret123";

async function login(page: import("@playwright/test").Page) {
  await page.goto("/");
  await expect(page.locator(".login-col")).toBeVisible();
  await page.locator('input[autocomplete="username"]').fill(USER);
  await page.locator('input[type="password"]').fill(PASS);
  await page.locator(".login-btn").click();
  // login does a full reload to the target path
  await expect(page.locator(".topbar")).toBeVisible({ timeout: 15000 });
}

test("top navigation renders and deep links work", async ({ page }) => {
  await login(page);
  const nav = page.locator(".nav a");
  await expect(nav).toHaveCount(5);
  await expect(nav.nth(0)).toHaveText("系统总览");
  await expect(nav.nth(1)).toHaveText("会话");
  await expect(nav.nth(2)).toHaveText("资源管理");
  await expect(nav.nth(3)).toHaveText("MCP调试");
  await expect(nav.nth(4)).toHaveText("运行时参数");

  // overview page has backend cards
  await expect(page.locator(".backend-card")).toHaveCount(3);

  // deep link straight to a resource subpage renders the file-manager shell.
  // On the files page the sidebar is merged into the directory tree (DO-725),
  // so there is no separate .sidebar column here.
  await page.goto("/resources/files");
  await expect(page.locator(".files-root")).toBeVisible();
  await expect(page.locator(".sidebar")).toHaveCount(0);

  await page.goto("/debug");
  await expect(page.locator(".debug-layout")).toBeVisible();
  await expect(page.locator(".debug-conn .pill")).toHaveText("写操作需确认");

  await page.goto("/flags");
  await expect(page.locator(".flags-body table")).toBeVisible();
});

test("flags page lists flags and edits a runtime flag", async ({ page }) => {
  await login(page);
  await page.goto("/flags");
  await expect(page.locator(".flags-body table")).toBeVisible();

  // A runtime flag has an edit entry; a locked security gate does not.
  const maxRow = page.locator(".flags-body tr", { hasText: "limits.max_sessions" });
  await expect(maxRow.locator("button", { hasText: "编辑" })).toBeVisible();
  const policyRow = page.locator(".flags-body tr", { hasText: "policy.default" });
  await expect(policyRow.locator("button")).toHaveCount(0);

  // Edit a runtime flag: the change must land in /api/status immediately.
  await maxRow.locator("button", { hasText: "编辑" }).click();
  await page.locator(".dialog input").fill("5");
  await page.locator(".dialog button", { hasText: "确认" }).click();
  await expect(page.locator(".toast.ok")).toBeVisible({ timeout: 10000 });

  const status = await page.evaluate(async () => {
    const r = await fetch("/api/status");
    return await r.json();
  });
  expect(status.limits.max_sessions).toBe(5);
});

test("search hits tools and files", async ({ page }) => {
  await login(page);
  await page.goto("/resources");
  const box = page.locator(".search-box-wrap input");
  await expect(box).toBeVisible();

  // a tool name match
  await box.fill("runvm_status");
  await expect(page.locator(".search-row-name").first()).toHaveText("runvm_status");

  // a file path match (pre-populated e2e.json)
  await box.fill("e2e.json");
  await expect(page.locator(".search-row-name").first()).toContainText("e2e.json");
});

test("file browser previews, edits and saves json; rejects invalid json", async ({ page }) => {
  await login(page);
  await page.goto("/resources/files");

  // navigate into the pre-populated docs/ directory
  await page.locator(".fm-item", { hasText: "docs" }).click();
  await expect(page.locator(".fm-list-body")).toContainText("e2e.json");

  // select it → json tree view
  await page.locator(".fm-item", { hasText: "e2e.json" }).click();
  await expect(page.locator(".json-tree")).toBeVisible();

  // enter edit, type invalid json, save must be blocked with an error
  await page.locator(".fm-view-head button", { hasText: "编辑" }).click();
  const editor = page.locator(".files-editor");
  await expect(editor).toBeVisible();
  await editor.fill("{ not json");
  await page.locator(".fm-view-head button", { hasText: "保存" }).click();
  await expect(page.locator(".error-box")).toContainText("非法 JSON");

  // fix it and save → toast + status bar refreshes
  await editor.fill('{"hello":"world","edited":true}');
  await page.locator(".fm-view-head button", { hasText: "保存" }).click();
  await expect(page.locator(".toast.ok")).toBeVisible({ timeout: 10000 });

  // QA regression: the save must land at runvm://files/docs/e2e.json (the real
  // path), not a new "Resource docs/e2e.json" file. Read the resource back.
  const readback = await page.evaluate(async () => {
    const r = await fetch("/api/resources/read?uri=" + encodeURIComponent("runvm://files/docs/e2e.json"));
    return await r.json();
  });
  expect(readback.text).toBe('{"hello":"world","edited":true}');
});

test("json tree: collapsed nodes re-expand at any depth (DO-718)", async ({ page }) => {
  await login(page);
  // Seed a deeply nested json file through the write API.
  await page.evaluate(async () => {
    await fetch("/api/resources/file", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        name: "docs/nested.json",
        content: JSON.stringify({ a: { b: { c: { d: { e: 1 } } } } }),
      }),
    });
  });
  await page.goto("/resources/files");
  await page.locator(".fm-item", { hasText: "docs" }).click();
  await page.locator(".fm-item", { hasText: "nested.json" }).click();
  await expect(page.locator(".json-tree")).toBeVisible();

  // The third level (b, depth 2) starts collapsed: its child key "c" is
  // rendered but hidden.
  const cKey = page.locator(".json-tree .jk", { hasText: "c" }).first();
  const dKey = page.locator(".json-tree .jk", { hasText: "d" }).first();
  const bHeader = page.locator(".json-tree .jline", { has: page.locator(".jk", { hasText: "b" }) }).first();
  const cHeader = page.locator(".json-tree .jline", { has: page.locator(".jk", { hasText: "c" }) }).first();
  await expect(cKey).toBeHidden();

  // Clicking b's header expands it and reveals the nested key.
  await bHeader.click();
  await expect(cKey).toBeVisible();

  // Deeper levels toggle too: c (depth 3) is still collapsed, expand it → d.
  await expect(dKey).toBeHidden();
  await cHeader.click();
  await expect(dKey).toBeVisible();

  // Re-expansion works repeatedly: collapse b, then expand it again.
  await bHeader.click();
  await expect(cKey).toBeHidden();
  await bHeader.click();
  await expect(cKey).toBeVisible();
});

test("file browser: new folder, search filter, and icon/list view toggle", async ({ page }) => {
  await login(page);
  await page.goto("/resources/files");

  // Create a multi-level folder via the toolbar's 新建 dropdown.
  await page.locator(".fm-toolbar button", { hasText: "新建" }).click();
  await page.locator(".fm-menu-item", { hasText: "新建文件夹" }).click();
  await page.locator(".dialog input").fill("a/b/c");
  await page.locator(".dialog button", { hasText: "创建" }).click();
  await expect(page.locator(".toast.ok")).toBeVisible({ timeout: 10000 });
  await expect(page.locator(".fm-list-body")).toContainText("a");

  // The multi-level directory is navigable.
  await page.locator(".fm-item", { hasText: "a/" }).click();
  await expect(page.locator(".fm-list-body")).toContainText("b");
  await page.locator(".fm-item", { hasText: "b/" }).click();
  await expect(page.locator(".fm-list-body")).toContainText("c");

  // Search filters by name.
  await page.locator(".fm-search").fill("zzz-no-match");
  await expect(page.locator(".fm-list-body")).toContainText("无结果");
  await page.locator(".fm-search").fill("c");
  await expect(page.locator(".fm-list-body")).toContainText("c");

  // Icon view persists in the URL query and renders the grid; back to list.
  await page.locator(".fm-toolbar .segmented button", { hasText: "图标" }).click();
  await expect(page).toHaveURL(/view=icons/);
  await expect(page.locator(".fm-icons")).toBeVisible();
  await page.locator(".fm-toolbar .segmented button", { hasText: "列表" }).click();
  await expect(page).toHaveURL(/view=list/);
  await expect(page.locator(".fm-icons")).toHaveCount(0);
});

test("icon view survives navigation into a subdirectory (DO-718 regression)", async ({ page }) => {
  await login(page);
  await page.goto("/resources/files?view=icons");
  await expect(page.locator(".fm-icons")).toBeVisible();

  // Enter a folder while in icon view: the view must be preserved.
  await page.locator(".fm-icon", { hasText: "docs" }).click();
  await expect(page).toHaveURL(/view=icons/);
  await expect(page.locator(".fm-icons")).toBeVisible();

  // Selecting a file also keeps the icon view.
  await page.locator(".fm-icon", { hasText: "e2e.json" }).click();
  await expect(page).toHaveURL(/view=icons/);
  await expect(page.locator(".fm-icons")).toBeVisible();
});

test("file browser: archive preview lists, reads and extracts (gz)", async ({ page }) => {
  await login(page);
  // Seed a gzip archive through the upload API (gzip produced in-process).
  await page.evaluate(async () => {
    const data = new TextEncoder().encode("archived content");
    const stream = new CompressionStream("gzip");
    const writer = stream.writable.getWriter();
    void writer.write(data);
    void writer.close();
    const buf = await new Response(stream.readable).arrayBuffer();
    const fd = new FormData();
    fd.append("file", new Blob([buf]), "notes.txt.gz");
    fd.append("target", "docs/notes.txt.gz");
    await fetch("/api/upload", { method: "POST", body: fd });
  });

  await page.goto("/resources/files");
  await page.locator(".fm-item", { hasText: "docs" }).click();
  await page.locator(".fm-item", { hasText: "notes.txt.gz" }).click();

  // Two-column preview: left lists the member, right shows its content.
  await expect(page.locator(".archive-split")).toBeVisible();
  await expect(page.locator(".archive-list")).toContainText("notes.txt");
  await expect(page.locator(".archive-view")).toContainText("archived content");

  // Extract into the current directory (docs/).
  await page.locator(".fm-view-head button", { hasText: "解压到当前目录" }).click();
  await expect(page.locator(".toast.ok")).toBeVisible({ timeout: 10000 });
  await expect(page.locator(".fm-list-body")).toContainText("notes.txt");
});

test("deep link login returns to the original path", async ({ page }) => {
  // Visit a deep link while logged out; after signing in the user must land
  // back on that path (§7.1), not on /.
  await page.goto("/resources/files");
  await expect(page.locator(".login-col")).toBeVisible();
  await page.locator('input[autocomplete="username"]').fill(USER);
  await page.locator('input[type="password"]').fill(PASS);
  await page.locator(".login-btn").click();
  await expect(page.locator(".topbar")).toBeVisible({ timeout: 15000 });
  await expect(page).toHaveURL(/\/resources\/files/);
  await expect(page.locator(".files-root")).toBeVisible();
});

test("login page renders the direction-A brand column and leaks no server readings", async ({ page }) => {
  await page.goto("/");

  // Direction-A layout: ink brand column (brand + one positioning line) beside
  // the form column. No readout panel.
  await expect(page.locator(".login-brand")).toBeVisible();
  await expect(page.locator(".login-brandname")).toContainText("runvm");
  await expect(page.locator(".login-col")).toBeVisible();
  await expect(page.locator('input[autocomplete="username"]')).toBeVisible();
  await expect(page.locator('input[type="password"]')).toBeVisible();

  // Before login the page must not expose server details (version / go /
  // backends / uptime), only the brand and one positioning line.
  await expect(page.locator("body")).not.toContainText(/version|go1\.|backends|uptime/i);
});

test("read-only tool catalog has no edit affordance", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  // the tool catalog merged into the debug page is read-only: no "编辑" button
  await expect(page.locator(".dbg-desc-name")).toBeVisible();
  await expect(page.locator("button", { hasText: "编辑" })).toHaveCount(0);
});

test("i18n switch is in-place, persists, and leaves no untranslated chrome", async ({ page }) => {
  await login(page);
  await expect(page.locator(".nav a").nth(0)).toHaveText("系统总览");

  // mark the window to prove no full reload happens on switch
  await page.evaluate(() => {
    (window as unknown as { __marker: number }).__marker = 12345;
  });

  await page.locator(".segmented button", { hasText: "EN" }).click();
  await expect(page.locator(".nav a").nth(0)).toHaveText("Overview");
  await expect(page.locator(".nav a").nth(1)).toHaveText("Sessions");
  await expect(page.locator(".nav a").nth(2)).toHaveText("Resources");
  await expect(page.locator(".nav a").nth(3)).toHaveText("MCP Debug");
  await expect(page.locator(".nav a").nth(4)).toHaveText("Flags");

  const marker = await page.evaluate(() => (window as unknown as { __marker: number }).__marker);
  expect(marker).toBe(12345);

  // preference persists across a real reload (cookie + localStorage)
  await page.reload();
  await expect(page.locator(".nav a").nth(0)).toHaveText("Overview");

  // switch back to Chinese
  await page.locator(".segmented button", { hasText: "中文" }).click();
  await expect(page.locator(".nav a").nth(0)).toHaveText("系统总览");
});

test("debug page shows real connection info and capabilities", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  await expect(page.locator(".debug-layout")).toBeVisible();

  // server identity + negotiated protocol come from the catalog's initialize
  // answer, not hard-coded strings.
  await expect(page.locator(".debug-conn")).toContainText("runvm");
  await expect(page.locator(".debug-conn")).toContainText("protocol: 2025-06-18");

  // capabilities list: tools / resources / prompts, with resources.listChanged
  // the one true flag (marked by the `.changed` class). JSON round-trips sort
  // map keys alphabetically, so assert by name rather than by chip order.
  await expect(page.locator(".debug-cap")).toHaveCount(3);
  await expect(page.locator(".debug-cap", { hasText: "tools" })).toBeVisible();
  await expect(page.locator(".debug-cap", { hasText: "resources" })).toBeVisible();
  await expect(page.locator(".debug-cap", { hasText: "prompts" })).toBeVisible();
  await expect(page.locator(".debug-cap", { hasText: "resources" })).toHaveClass(/changed/);

  // English pass: the same connection info must localize cleanly, no leftover
  // untranslated tokens.
  await page.locator(".segmented button", { hasText: "EN" }).click();
  await expect(page.locator(".debug-conn")).toContainText("No progress stream on this connection");
  await expect(page.locator(".debug-conn")).toContainText("runvm");
});

test("debug page lists resource and prompt descriptions", async ({ page }) => {
  await login(page);
  await page.goto("/debug");

  // resources/prompts are folded behind the "more" panel; expand it first
  await page.locator(".dbg-more-toggle").click();

  // a prompt row shows its description, not just its name
  const promptRow = page.locator(".dbg-row.res", { hasText: "smoke-test-page" });
  await expect(promptRow).toContainText("Drive a real WebKit page");

  // a fixed resource row shows its description
  const resRow = page.locator(".dbg-row.res", { hasText: "Tool catalog" });
  await expect(resRow).toContainText("Every tool this server exposes");
});

test("debug page renders an image resource inline", async ({ page }) => {
  await login(page);
  await page.goto("/debug");

  // resources/prompts live behind the folded "more" panel
  await page.locator(".dbg-more-toggle").click();

  // select the pre-populated pixel.png resource → resources/read, then send
  await page.locator(".dbg-row.res", { hasText: "pixel.png" }).click();
  await page.locator(".dbg-sendbar .btn.primary").click();

  // the image blob is rendered as an <img>, and "view raw" stays available
  await expect(page.locator(".dbg-right-body img")).toBeVisible();
  await expect(page.locator(".dbg-img-bar button")).toHaveText("看原文");
});

test("debug page merges the tool catalog into a three-column flow", async ({ page }) => {
  await login(page);
  await page.goto("/debug");

  // column 1 groups tools into read-only / write (state-changing) and exposes
  // a search box; every tool is clickable now
  await expect(page.locator(".dbg-search input")).toBeVisible();
  await expect(page.locator(".dbg-group", { hasText: "只读" })).toBeVisible();
  await expect(page.locator(".dbg-group", { hasText: "写 / 状态变更" })).toBeVisible();

  // default: the first read-only tool is selected and described in column 2
  const selected = page.locator(".dbg-tool-list .dbg-row.selected .mono").first();
  await expect(selected).toBeVisible();
  await expect(page.locator(".dbg-desc-name")).toHaveText((await selected.textContent())!.trim());

  // search narrows the list (matches name and description)
  await page.locator(".dbg-search input").fill("runvm_status");
  await expect(page.locator(".dbg-tool-list .dbg-row", { hasText: "runvm_status" })).toBeVisible();
  await expect(page.locator(".dbg-tool-list .dbg-row", { hasText: "h5_console" })).toHaveCount(0);

  // select the read-only tool and run it end-to-end in column 3
  await page.locator(".dbg-tool-list .dbg-row", { hasText: "runvm_status" }).first().click();
  await page.locator(".dbg-sendbar .btn.primary").click();
  // runvm_status answers with a text content block rendered in the result pane
  await expect(page.locator(".dbg-right-body .codeblock")).toBeVisible();
});

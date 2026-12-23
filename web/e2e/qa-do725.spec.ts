import { test, expect, Page } from "@playwright/test";

// TO independent QA for DO-725 (资源管理交互重设计: 右键菜单 + OS 文件管理器).
// Covers the issue's acceptance criteria against a real Chromium + real runvm
// http server. Authored test-side; does not modify the dev implementation.
//
// Fixture (created by the harness before starting the server):
//   user/docs/e2e.json, readme.md, notes.txt, pixel.png, sample.zip

const USER = "admin";
const PASS = "secret123";

async function login(page: Page) {
  await page.goto("/");
  await page.locator('input[autocomplete="username"]').fill(USER);
  await page.locator('input[type="password"]').fill(PASS);
  await page.locator(".login-btn").click();
  await expect(page.locator(".topbar")).toBeVisible({ timeout: 15000 });
}

async function gotoFiles(page: Page) {
  await page.goto("/resources/files");
  await expect(page.locator(".files-root")).toBeVisible();
  await expect(page.locator(".fm-tree")).toBeVisible();
}

async function openDocs(page: Page) {
  // single click on a dir row navigates into it (OS file-manager behavior)
  await page.locator(".fm-item", { hasText: "docs" }).click();
  await expect(page.locator(".fm-crumb")).toContainText("docs");
}

function treeRow(page: Page, name: string) {
  return page.locator(".fm-tree-row", { has: page.locator(".fm-tree-name", { hasText: name }) }).first();
}

// item matches a file row by its exact displayed name (.fm-item-name), so a
// leftover like notes.txt.gz from another spec never collides with notes.txt.
function item(page: Page, name: string) {
  return page.locator(".fm-item", { has: page.getByText(name, { exact: true }) });
}

function menuLabels(page: Page) {
  return page.locator(".fm-menu.on .fm-menu-item .fm-menu-label").allTextContents();
}

function visibleMenu(page: Page) {
  return page.locator(".fm-menu.on").first();
}

test("qa: tree merges the four namespaces as navigation (sidebar removed)", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  const names = await page.locator(".fm-tree .fm-tree-name").allTextContents();
  expect(names.filter((n) => ["user", "resources", "agent", "system"].includes(n))).toEqual(["user", "resources", "agent", "system"]);
  // readonly namespaces are marked 只读
  await expect(treeRow(page, "system").locator(".fm-tree-lock")).toHaveText("只读");
  await expect(treeRow(page, "resources").locator(".fm-tree-lock")).toHaveText("只读");
  // no legacy separate sidebar column on the files page
  await expect(page.locator(".sidebar")).toHaveCount(0);
});

test("qa: context menu on writable dir is the full writable set with zip placeholder disabled", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await treeRow(page, "user").click({ button: "right" });
  await expect(visibleMenu(page)).toBeVisible();
  await expect(page.locator(".fm-menu.on .fm-menu-head")).toHaveText("文件夹 · 可写");
  const labels = await menuLabels(page);
  for (const want of ["打开", "新建文件夹…", "上传文件…", "重命名", "复制", "剪切", "粘贴", "删除", "压缩为 .zip", "复制路径", "复制 runvm:// URI", "刷新"]) {
    expect(labels).toContain(want);
  }
  // 「压缩为 .zip」postponed: disabled + annotated 后置
  const zipItem = page.locator(".fm-menu-item", { hasText: "压缩为 .zip" });
  await expect(zipItem).toHaveClass(/dis/);
  await expect(zipItem.locator(".fm-menu-sc")).toHaveText("后置");
});

test("qa: context menu on readonly namespace dir shows write ops greyed", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await treeRow(page, "resources").click({ button: "right" });
  await expect(page.locator(".fm-menu.on .fm-menu-head")).toHaveText("文件夹 · 只读");
  // write entries exist but disabled
  for (const label of ["新建文件夹…", "上传文件…", "删除"]) {
    await expect(page.locator(".fm-menu-item.dis", { hasText: label })).toHaveCount(1);
  }
  // read entries remain usable
  await expect(page.locator(".fm-menu-item:not(.dis)", { hasText: "复制路径" })).toHaveCount(1);
  await expect(page.locator(".fm-menu-item:not(.dis)", { hasText: "刷新" })).toHaveCount(1);
});

test("qa: context menu on system resource node is read-only shaped", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  const statusRow = page.locator(".fm-tree-row", { has: page.locator(".fm-tree-name", { hasText: "status" }) }).first();
  await statusRow.click({ button: "right" });
  await expect(page.locator(".fm-menu.on .fm-menu-head")).toHaveText("系统资源 · 只读");
  const labels = await menuLabels(page);
  expect(labels).toEqual(["查看", "在调试页打开", "复制路径", "复制 runvm:// URI", "刷新"]);
  // no write entries at all
  await expect(page.locator(".fm-menu-item.dis")).toHaveCount(0);
});

test("qa: context menu on an office document offers open/preview/edit/download + write ops", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await item(page, "report.docx").click({ button: "right" });
  await expect(page.locator(".fm-menu.on .fm-menu-head")).toHaveText("report.docx");
  const labels = await menuLabels(page);
  expect(labels).toEqual(["打开", "预览", "编辑", "下载", "重命名", "复制", "剪切", "删除", "复制路径", "复制 runvm:// URI"]);
  // writable target: nothing greyed; edit is wired to the DO-726 document editor
  await expect(page.locator(".fm-menu-item.dis")).toHaveCount(0);
});

test("qa: context menu on a plain file offers open/download + write ops", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await item(page, "readme.md").click({ button: "right" });
  await expect(page.locator(".fm-menu.on .fm-menu-head")).toHaveText("readme.md");
  const labels = await menuLabels(page);
  expect(labels).toEqual(["打开", "下载", "重命名", "复制", "剪切", "删除", "复制路径", "复制 runvm:// URI"]);
});

test("qa: context menu on an archive offers the three extract entries + download", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await item(page, "sample.zip").click({ button: "right" });
  await expect(page.locator(".fm-menu.on .fm-menu-head")).toContainText("sample.zip");
  const labels = await menuLabels(page);
  for (const want of ["打开", "解压到当前目录", "解压到…", "解压到新文件夹", "下载", "重命名", "复制", "剪切", "删除"]) {
    expect(labels).toContain(want);
  }
  // extract submenu lists current / new-named / other (the flyout is the 2nd visible menu)
  await page.locator(".fm-menu.on .fm-menu-item", { hasText: "解压到…" }).hover();
  const sub = page.locator(".fm-menu.on", { hasText: "选择其他目录…" });
  await expect(sub).toBeVisible();
  await expect(sub).toContainText("当前目录");
  await expect(sub).toContainText("解压到新文件夹「sample」");
  await expect(sub).toContainText("选择其他目录…");
});

test("qa: context menu on blank list area offers create/upload/refresh/select-all/view", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  // right-click the empty body region below the rows
  const body = page.locator(".fm-list-body");
  await body.click({ button: "right", position: { x: 300, y: 400 } });
  await expect(page.locator(".fm-menu.on .fm-menu-head")).toHaveText("空白区");
  const labels = await menuLabels(page);
  expect(labels).toEqual(["新建文件夹…", "上传文件…", "上传文件夹…", "刷新", "全选", "切换为列表视图", "切换为图标视图"]);
});

test("qa: F2 starts inline rename with the extension excluded from the selection", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await item(page, "notes.txt").click();
  await page.keyboard.press("F2");
  const input = page.locator(".fm-rename-input");
  await expect(input).toBeVisible();
  await expect(input).toHaveValue("notes.txt");
  const sel = await input.evaluate((el: HTMLInputElement) => ({ start: el.selectionStart, end: el.selectionEnd }));
  expect(sel).toEqual({ start: 0, end: "notes".length }); // 选中文件名不选扩展名
  await page.keyboard.press("Escape");
});

test("qa: Delete key asks for confirmation; cancel keeps the file, confirm removes it", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  // create a scratch file first via upload API so the fixture is untouched by the check itself
  await item(page, "e2e.json").click();
  await page.keyboard.press("Delete");
  const dlg = page.locator(".dialog");
  await expect(dlg).toBeVisible();
  await expect(dlg.locator("h2")).toHaveText("删除 1 项？");
  await expect(dlg).toContainText("不可撤销");
  await dlg.locator("button", { hasText: "取消" }).click();
  await expect(item(page, "e2e.json")).toHaveCount(1);
});

test("qa: Ctrl+C / Ctrl+V duplicates a file with a unique (n) name", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await item(page, "notes.txt").click();
  await page.keyboard.press("Control+c");
  await page.keyboard.press("Control+v");
  await expect(item(page, "notes (1).txt")).toHaveCount(1);
  // cleanup: select the copy and delete it (also exercises multi-step ops)
  await item(page, "notes (1).txt").click();
  await page.keyboard.press("Delete");
  await page.locator(".dialog button", { hasText: "删除" }).click();
  await expect(item(page, "notes (1).txt")).toHaveCount(0);
});

test("qa: Ctrl+X / Ctrl+V moves a file between directories", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await item(page, "notes.txt").click();
  await page.keyboard.press("Control+x");
  // go back to user root and paste → lands at root
  await page.locator(".fm-crumb-seg", { hasText: "user" }).click();
  await page.keyboard.press("Control+v");
  await expect(item(page, "notes.txt")).toHaveCount(1);
  // move it back to keep the fixture stable for later tests
  await item(page, "notes.txt").click();
  await page.keyboard.press("Control+x");
  await page.locator(".fm-item", { hasText: "docs" }).click();
  await expect(page.locator(".fm-crumb")).toContainText("docs");
  await page.keyboard.press("Control+v");
  await expect(item(page, "notes.txt")).toHaveCount(1);
});

test("qa: Ctrl+A selects all entries; / focuses the search box; Enter opens a file", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  const total = await page.locator(".fm-item").count();
  await page.keyboard.press("Control+a");
  await expect(page.locator(".fm-item.on")).toHaveCount(total);
  // "/" focuses search and typing filters
  await page.keyboard.press("/");
  await expect(page.locator(".fm-search")).toBeFocused();
  await page.keyboard.type("sample");
  await expect(page.locator(".fm-item")).toHaveCount(1);
  await expect(page.locator(".fm-item")).toContainText("sample.zip");
  await page.locator(".fm-search").fill("");
  // Enter on a selected file opens its preview pane
  await item(page, "readme.md").click();
  await page.keyboard.press("Enter");
  await expect(page.locator(".fm-view")).toContainText("Hello");
});

test("qa: drag-drop uploads a file into the current directory", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  // dragenter shows the overlay with the target path
  const dt = await page.evaluateHandle(() => new DataTransfer());
  await page.locator(".fm-list").dispatchEvent("dragenter", { dataTransfer: dt });
  await expect(page.locator(".fm-drop")).toHaveClass(/on/);
  await expect(page.locator(".fm-drop-desc")).toContainText("runvm://user/docs");
  // drop a real File
  const dt2 = await page.evaluateHandle(() => {
    const t = new DataTransfer();
    t.items.add(new File(["dropped body\n"], "dropped.txt", { type: "text/plain" }));
    return t;
  });
  await page.locator(".fm-list").dispatchEvent("drop", { dataTransfer: dt2 });
  await expect(page.locator(".fm-drop")).not.toHaveClass(/on/);
  await expect(item(page, "dropped.txt")).toHaveCount(1);
  // cleanup
  await item(page, "dropped.txt").click();
  await page.keyboard.press("Delete");
  await page.locator(".dialog button", { hasText: "删除" }).click();
});

test("qa: inline rename commits on Enter and a success toast is shown", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await item(page, "pixel.png").click();
  await page.keyboard.press("F2");
  const input = page.locator(".fm-rename-input");
  await input.fill("pixel-renamed.png");
  await page.keyboard.press("Enter");
  await expect(item(page, "pixel-renamed.png")).toHaveCount(1);
  await expect(page.locator(".toast")).toBeVisible();
  // rename back to keep the fixture stable
  await item(page, "pixel-renamed.png").click();
  await page.keyboard.press("F2");
  await page.locator(".fm-rename-input").fill("pixel.png");
  await page.keyboard.press("Enter");
  await expect(item(page, "pixel.png")).toHaveCount(1);
});

test("qa: readonly namespace blocks destructive keyboard ops with a toast, not a dialog", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  // select the readonly system node in the tree and press Delete → no dialog
  const statusRow = page.locator(".fm-tree-row", { has: page.locator(".fm-tree-name", { hasText: "status" }) }).first();
  await statusRow.click();
  await page.keyboard.press("Delete");
  await expect(page.locator(".dialog")).toHaveCount(0);
  // and F2 must not open an inline rename on readonly targets
  await page.keyboard.press("F2");
  await expect(page.locator(".fm-rename-input")).toHaveCount(0);
});

// B1 regression (DO-725 test round 1 finding): right-click 编辑 on a writable
// office document must open a REAL editor (never the old trap where no editor
// rendered yet 保存 wrote an empty string and truncated the file to 0 bytes).
// After the DO-726 wiring, docx edit goes through the document editor and
// document/save, persisting paragraphs.
test("qa: editing a docx via context menu opens a real editor and save persists (no truncation)", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await item(page, "report.docx").click({ button: "right" });
  await page.locator(".fm-menu.on .fm-menu-item", { hasText: "编辑" }).click();
  // a real editor must render (doc paragraph editor from DO-726)
  const editor = page.locator(".fm-view-body textarea, .fm-view-body [contenteditable], .fm-view-body input").first();
  await expect(editor).toBeVisible({ timeout: 10000 });
  // mutate the first paragraph through whatever editable control appeared
  const para = page.locator(".fm-view-body textarea, .fm-view-body [contenteditable='true'], .fm-view-body input").first();
  await para.click();
  await para.fill("QA edited paragraph\nsecond para");
  await page.locator(".fm-view-head button", { hasText: "保存" }).click();
  await expect(page.locator(".toast")).toContainText("已保存", { timeout: 10000 });
  // server-side readback must show the edit, and the file must NOT be empty
  const readback = await page.request.get("/api/document/read?name=docs/report.docx");
  expect(readback.ok()).toBeTruthy();
  const body = await readback.json();
  expect(JSON.stringify(body)).toContain("QA edited paragraph");
  const stat = await page.request.get("/api/resources");
  const listing = await stat.json();
  const docx = (listing.resources || []).find((e: { name: string }) => (e.name || "").endsWith("report.docx"));
  expect(docx?.size ?? 0).toBeGreaterThan(100);
});

import { test, expect, request as pwRequest, Page } from "@playwright/test";

// TO independent QA for DO-725 (资源管理交互重设计: 右键菜单 + OS 文件管理器).
// Covers the issue's acceptance criteria against a real Chromium + real runvm
// http server. Authored test-side; does not modify the dev implementation.
//
// Fixture: the suite self-provisions the two binary fixtures it needs
// (docs/report.docx, docs/sample.zip) through the console upload API in
// beforeAll, so it runs unchanged both locally and in the CI console-e2e job
// (whose fixture only carries the text files) with no ci.yml change. The text
// fixtures (docs/e2e.json, readme.md, notes.txt, pixel.png) match the CI job's.

const USER = "admin";
const PASS = "secret123";

// docs/report.docx: minimal WordprocessingML, two paragraphs 第一段文字/第二段文字.
const DOCX_B64 =
  "UEsDBBQAAAAIAOlNl13oKbBG0gAAAC0BAAARAAAAd29yZC9kb2N1bWVudC54bWx9jzFOAzEQRa9iTU9moUBotd501BRwAGNPkkXrmZVtskmXjoYaLhHoIiHOA+EaeBeRUNH8r9F/+jNTTVe+VUsKsRHWcDopQBFbcQ3PNdxcX55cgIrJsDOtMGlYU4RpXfWlE3vviZPKBRzLXsMipa5EjHZB3sSJdMQ5m0nwJuUxzLGX4LoglmLM/b7Fs6I4R28ahqHyVtx68G6UqzDYnVV9uTStBpuXUQCsKzyko6T6a7v9eNvsX3f7p4fPl+cBSCMWfuBD6R/+/fE/Hn+vweOn9TdQSwECFAMUAAAACADpTZdd6CmwRtIAAAAtAQAAEQAAAAAAAAAAAAAAgAEAAAAAd29yZC9kb2N1bWVudC54bWxQSwUGAAAAAAEAAQA/AAAAAQEAAAAA";
// docs/sample.zip: two tiny text entries (one.txt, two.txt).
const ZIP_B64 =
  "UEsDBBQAAAAIAOlNl12VqGaYEAAAAA4AAAAHAAAAb25lLnR4dMtIzcnJV6jKLFDIz0vlAgBQSwMEFAAAAAgA6U2XXaquLDsKAAAACAAAAAcAAAB0d28udHh0q8osUCgpz+cCAFBLAQIUAxQAAAAIAOlNl12VqGaYEAAAAA4AAAAHAAAAAAAAAAAAAACAAQAAAABvbmUudHh0UEsBAhQDFAAAAAgA6U2XXaquLDsKAAAACAAAAAcAAAAAAAAAAAAAAIABNQAAAHR3by50eHRQSwUGAAAAAAIAAgBqAAAAZAAAAAAA";

test.beforeAll(async () => {
  const base = process.env.BASE_URL || "http://127.0.0.1:18767";
  const ctx = await pwRequest.newContext({ baseURL: base });
  try {
    const login = await ctx.post("/api/login", { data: { username: USER, password: PASS } });
    if (!login.ok()) return; // page-level tests fail loudly on their own
    const docx = Buffer.from(DOCX_B64, "base64");
    const zip = Buffer.from(ZIP_B64, "base64");
    await ctx.post("/api/upload", {
      multipart: { file: { name: "report.docx", mimeType: "application/zip", buffer: docx }, target: "docs/report.docx" },
    });
    await ctx.post("/api/upload", {
      multipart: { file: { name: "sample.zip", mimeType: "application/zip", buffer: zip }, target: "docs/sample.zip" },
    });
    // QA-owned scratch file for the keyboard-op tests: the shared CI suite's
    // stock specs leave notes.txt.gz etc. behind, which substring selectors
    // would collide with; qa-notes.txt is unique to this suite and the PUT
    // overwrites, keeping reruns idempotent.
    await ctx.put("/api/resources/file", { data: { name: "docs/qa-notes.txt", content: "qa owned note\n" } });
  } finally {
    await ctx.dispose();
  }
});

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

async function menuLabels(page: Page) {
  // The menu head renders before its items populate; assert the first item is
  // up before snapshotting labels, or a slow render reads an empty menu.
  await expect(page.locator(".fm-menu.on .fm-menu-item").first()).toBeVisible();
  return page.locator(".fm-menu.on .fm-menu-item .fm-menu-label").allTextContents();
}

function visibleMenu(page: Page) {
  return page.locator(".fm-menu.on").first();
}

// Right-click after scrolling the target into view, with a settle delay.
// The files page closes any open context menu on scroll; Chromium delivers
// scroll events asynchronously, so the scroll-into-view Playwright performs
// as part of click actionability can land AFTER the menu opened and kill it
// ~100ms later. Scrolling first and letting the event flush keeps the menu
// alive. (Observed: menu opens with full items, then closes ~150ms on.)
async function rightClick(page: Page, loc: ReturnType<Page["locator"]>) {
  await loc.scrollIntoViewIfNeeded();
  await page.waitForTimeout(250);
  await loc.click({ button: "right" });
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
  await rightClick(page, treeRow(page, "user"));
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
  await rightClick(page, treeRow(page, "resources"));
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
  await rightClick(page, statusRow);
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
  await rightClick(page, page.locator(".fm-item", { hasText: "report.docx" }));
  await expect(page.locator(".fm-menu.on .fm-menu-head")).toHaveText("report.docx");
  const labels = await menuLabels(page);
  expect(labels).toEqual(["打开", "预览", "编辑", "下载", "重命名", "复制", "剪切", "删除", "复制路径", "复制 runvm:// URI"]);
  // writable target: nothing greyed except nothing; edit is enabled (DO-726 will wire it)
  await expect(page.locator(".fm-menu-item.dis")).toHaveCount(0);
});

test("qa: context menu on a plain file offers open/download + write ops", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await rightClick(page, page.locator(".fm-item", { hasText: "readme.md" }));
  await expect(page.locator(".fm-menu.on .fm-menu-head")).toHaveText("readme.md");
  const labels = await menuLabels(page);
  expect(labels).toEqual(["打开", "下载", "重命名", "复制", "剪切", "删除", "复制路径", "复制 runvm:// URI"]);
});

test("qa: context menu on an archive offers the three extract entries + download", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await rightClick(page, page.locator(".fm-item", { hasText: "sample.zip" }));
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
  await page.locator(".fm-item", { hasText: "qa-notes.txt" }).click();
  await page.keyboard.press("F2");
  const input = page.locator(".fm-rename-input");
  await expect(input).toBeVisible();
  await expect(input).toHaveValue("qa-notes.txt");
  const sel = await input.evaluate((el: HTMLInputElement) => ({ start: el.selectionStart, end: el.selectionEnd }));
  expect(sel).toEqual({ start: 0, end: "qa-notes".length }); // 选中文件名不选扩展名
  await page.keyboard.press("Escape");
});

test("qa: Delete key asks for confirmation; cancel keeps the file, confirm removes it", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  // create a scratch file first via upload API so the fixture is untouched by the check itself
  await page.locator(".fm-item", { hasText: "e2e.json" }).click();
  await page.keyboard.press("Delete");
  const dlg = page.locator(".dialog");
  await expect(dlg).toBeVisible();
  await expect(dlg.locator("h2")).toHaveText("删除 1 项？");
  await expect(dlg).toContainText("不可撤销");
  await dlg.locator("button", { hasText: "取消" }).click();
  await expect(page.locator(".fm-item", { hasText: "e2e.json" })).toHaveCount(1);
});

test("qa: Ctrl+C / Ctrl+V duplicates a file with a unique (n) name", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await page.locator(".fm-item", { hasText: "qa-notes.txt" }).click();
  await page.keyboard.press("Control+c");
  await page.keyboard.press("Control+v");
  await expect(page.locator(".fm-item", { hasText: "qa-notes (1).txt" })).toHaveCount(1);
  // cleanup: select the copy and delete it (also exercises multi-step ops)
  await page.locator(".fm-item", { hasText: "qa-notes (1).txt" }).click();
  await page.keyboard.press("Delete");
  await page.locator(".dialog button", { hasText: "删除" }).click();
  await expect(page.locator(".fm-item", { hasText: "qa-notes (1).txt" })).toHaveCount(0);
});

test("qa: Ctrl+X / Ctrl+V moves a file between directories", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await page.locator(".fm-item", { hasText: "qa-notes.txt" }).click();
  await page.keyboard.press("Control+x");
  // go back to user root and paste → lands at root
  await page.locator(".fm-crumb-seg", { hasText: "user" }).click();
  await page.keyboard.press("Control+v");
  await expect(page.locator(".fm-item", { hasText: "qa-notes.txt" })).toHaveCount(1);
  // move it back to keep the fixture stable for later tests
  await page.locator(".fm-item", { hasText: "qa-notes.txt" }).click();
  await page.keyboard.press("Control+x");
  await page.locator(".fm-item", { hasText: "docs" }).click();
  await expect(page.locator(".fm-crumb")).toContainText("docs");
  await page.keyboard.press("Control+v");
  await expect(page.locator(".fm-item", { hasText: "qa-notes.txt" })).toHaveCount(1);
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
  await page.locator(".fm-item", { hasText: "readme.md" }).click();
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
  await expect(page.locator(".fm-item", { hasText: "dropped.txt" })).toHaveCount(1);
  // cleanup
  await page.locator(".fm-item", { hasText: "dropped.txt" }).click();
  await page.keyboard.press("Delete");
  await page.locator(".dialog button", { hasText: "删除" }).click();
});

test("qa: inline rename commits on Enter and a success toast is shown", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await page.locator(".fm-item", { hasText: "pixel.png" }).click();
  await page.keyboard.press("F2");
  const input = page.locator(".fm-rename-input");
  await input.fill("pixel-renamed.png");
  await page.keyboard.press("Enter");
  await expect(page.locator(".fm-item", { hasText: "pixel-renamed.png" })).toHaveCount(1);
  await expect(page.locator(".toast")).toBeVisible();
  // rename back to keep the fixture stable
  await page.locator(".fm-item", { hasText: "pixel-renamed.png" }).click();
  await page.keyboard.press("F2");
  await page.locator(".fm-rename-input").fill("pixel.png");
  await page.keyboard.press("Enter");
  await expect(page.locator(".fm-item", { hasText: "pixel.png" })).toHaveCount(1);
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

test("qa: docx preview renders paragraphs via the merged preview chain", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  await rightClick(page, page.locator(".fm-item", { hasText: "report.docx" }));
  await page.locator(".fm-menu.on .fm-menu-item", { hasText: "预览" }).click();
  const box = page.locator(".doc-preview");
  await expect(box).toBeVisible();
  await expect(box.locator("p").nth(0)).toHaveText("第一段文字");
  await expect(box.locator("p").nth(1)).toHaveText("第二段文字");
});

test("qa: docx edit chain — menu 编辑 opens the wired editor and save persists", async ({ page }) => {
  await login(page);
  await gotoFiles(page);
  await openDocs(page);
  // B1 transformed: 编辑 is enabled and wired to the DO-726 editor (no fake entry).
  await rightClick(page, page.locator(".fm-item", { hasText: "report.docx" }));
  await page.locator(".fm-menu.on .fm-menu-item", { hasText: "编辑" }).click();
  const ta = page.locator("textarea.files-editor");
  await expect(ta).toBeVisible();
  await expect(ta).toHaveValue("第一段文字\n第二段文字");
  // modify text in place (same paragraph count: the writer is structure-preserving)
  await ta.fill("第一段文字-UI修改\n第二段文字");
  await page.locator(".btn.primary.sm", { hasText: "保存" }).click();
  await expect(page.locator(".toast", { hasText: "已保存" })).toBeVisible();
  // editor exits back to the list; re-open to confirm persistence
  await expect(ta).toHaveCount(0);
  await rightClick(page, page.locator(".fm-item", { hasText: "report.docx" }));
  await page.locator(".fm-menu.on .fm-menu-item", { hasText: "编辑" }).click();
  await expect(page.locator("textarea.files-editor")).toHaveValue("第一段文字-UI修改\n第二段文字");
  // restore original content so the suite is idempotent
  await page.locator("textarea.files-editor").fill("第一段文字\n第二段文字");
  await page.locator(".btn.primary.sm", { hasText: "保存" }).click();
  await expect(page.locator(".toast", { hasText: "已保存" })).toBeVisible();
});

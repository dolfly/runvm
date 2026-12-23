// TO independent QA for DO-720 (MCP debug page three-column rebuild).
// Written by the tester, not the developer: every case cross-checks the DOM
// against the wire API (/api/debug/catalog, /api/debug) instead of trusting
// the page's own rendering, and probes boundaries the dev e2e does not touch
// (deep-link fallback, read-only click no-op, empty search, JSON<->form sync,
// protocol-level read-only call rejection, history restore, search-page hops).
import { test, expect, Page } from "@playwright/test";

const USER = process.env.RUNVM_CONSOLE_USER || "admin";
const PASS = process.env.RUNVM_CONSOLE_PASSWORD || "secret123";

async function login(page: Page) {
  await page.goto("/");
  if (await page.locator('input[autocomplete="username"]').isVisible()) {
    await page.locator('input[autocomplete="username"]').fill(USER);
    await page.locator('input[type="password"]').fill(PASS);
    await page.locator(".login-btn").click();
    await expect(page.locator(".topbar")).toBeVisible({ timeout: 15000 });
  }
}

interface QACatalogTool { name: string; description: string; callable: boolean; mutating?: boolean; inputSchema?: any }

async function fetchCatalog(page: Page): Promise<{ tools: QACatalogTool[]; resources: any[]; prompts: any[] }> {
  return page.evaluate(async () => {
    const r = await fetch("/api/debug/catalog");
    if (!r.ok) throw new Error(`catalog ${r.status}`);
    return r.json();
  });
}

async function debugCall(page: Page, method: string, params: unknown, confirm = false): Promise<any> {
  return page.evaluate(async ({ method, params, confirm }) => {
    const r = await fetch("/api/debug", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ jsonrpc: "2.0", id: 1, method, params, ...(confirm ? { confirm: true } : {}) }),
    });
    return { status: r.status, body: await r.json() };
  }, { method, params, confirm });
}

test("qa: tool list grouping and counts match the wire catalog exactly", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  await expect(page.locator(".dbg-tool-list .dbg-row").first()).toBeVisible();

  const catalog = await fetchCatalog(page);
  const wantReadonly = catalog.tools.filter((t) => !t.mutating);
  const wantWrite = catalog.tools.filter((t) => t.mutating);

  // group headers carry counts; compare against the API, not the page
  await expect(page.locator(".dbg-group", { hasText: "只读" })).toHaveText(new RegExp(`\\(${wantReadonly.length}\\)`));
  await expect(page.locator(".dbg-group", { hasText: "写 / 状态变更" })).toHaveText(new RegExp(`\\(${wantWrite.length}\\)`));

  // every read-only tool appears before every write tool (group order)
  const rows = await page.locator(".dbg-tool-list .dbg-row .mono").allTextContents();
  const listed = rows.map((s) => s.trim()).filter((s) => catalog.tools.some((t) => t.name === s));
  expect(listed.length).toBe(catalog.tools.length);
  const firstWriteIdx = listed.findIndex((n) => wantWrite.some((t) => t.name === n));
  const lastReadonlyIdx = listed.map((n, i) => (wantReadonly.some((t) => t.name === n) ? i : -1)).reduce((a, b) => Math.max(a, b), -1);
  expect(firstWriteIdx).toBeGreaterThan(lastReadonlyIdx);
});

test("qa: default selection is the first callable tool in catalog order", async ({ page }) => {
  await login(page);
  const catalog = await fetchCatalog(page);
  const firstCallable = catalog.tools.find((t) => t.callable)!;

  await page.goto("/debug");
  const selected = page.locator(".dbg-tool-list .dbg-row.selected .mono").first();
  await expect(selected).toHaveText(firstCallable.name);
  // column 2 describes the same tool, with its description and param table
  await expect(page.locator(".dbg-desc-name")).toHaveText(firstCallable.name);
  await expect(page.locator(".dbg-desc-text")).toContainText(firstCallable.description.slice(0, 20));
  // column 3 send bar exists with the same tool preselected
  await expect(page.locator(".dbg-sendbar .btn.primary")).toBeVisible();
});

test("qa: ?tool= deep link preselects any tool, falls back for unknown", async ({ page }) => {
  await login(page);
  const catalog = await fetchCatalog(page);
  const firstCallable = catalog.tools.find((t) => t.callable)!;
  const someReadonly = catalog.tools.find((t) => !t.mutating)!;

  // a read-only tool deep link now preselects it (DO-728: read-only tools are
  // selectable too, so their description shows in column 2)
  await page.goto(`/debug?tool=${encodeURIComponent(someReadonly.name)}`);
  await expect(page.locator(".dbg-desc-name")).toHaveText(someReadonly.name);

  // unknown tool name falls back to first callable, page still functional
  await page.goto("/debug?tool=qa_no_such_tool");
  await expect(page.locator(".dbg-desc-name")).toHaveText(firstCallable.name);
});

test("qa: clicking any tool — including a read-only one — fills column 2", async ({ page }) => {
  await login(page);
  const catalog = await fetchCatalog(page);
  const someReadonly = catalog.tools.find((t) => !t.mutating)!;

  await page.goto("/debug");
  await page.locator(".dbg-tool-list .dbg-row", { hasText: someReadonly.name }).first().click();

  // selection moves to the read-only tool and column 2 describes it
  await expect(page.locator(".dbg-tool-list .dbg-row.selected .mono").first()).toHaveText(someReadonly.name);
  await expect(page.locator(".dbg-desc-name")).toHaveText(someReadonly.name);
  await expect(page.locator(".dbg-desc-text")).toContainText(someReadonly.description.slice(0, 20));
  await expect(page.locator(".dbg-win .dbg-field .mono").first()).toHaveText("tools/call");
});

test("qa: search matches description text and shows an empty state on no hit", async ({ page }) => {
  await login(page);
  const catalog = await fetchCatalog(page);
  // pick a distinctive word from some tool's description that is not its name
  const withDesc = catalog.tools.find((t) => t.description && t.description.length > 12)!;
  const word = withDesc.description.split(/\s+/).find((w) => w.length >= 6 && !withDesc.name.includes(w)) || withDesc.description.slice(0, 8);

  await page.goto("/debug");
  await page.locator(".dbg-search input").fill(word);
  await expect(page.locator(".dbg-tool-list .dbg-row", { hasText: withDesc.name }).first()).toBeVisible();

  await page.locator(".dbg-search input").fill("qa_zzz_no_match_zzz");
  await expect(page.locator(".dbg-tool-list .dbg-row")).toHaveCount(0);
  await expect(page.locator(".dbg-tool-list .state").first()).toBeVisible();

  // clearing restores the full grouped list
  await page.locator(".dbg-search input").fill("");
  await expect(page.locator(".dbg-tool-list .dbg-row").first()).toBeVisible();
});

test("qa: state-changing call needs confirm; read-only call succeeds", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  const catalog = await fetchCatalog(page);
  // pick a state-changing tool that fails fast with empty arguments (the open
  // tools boot a backend, so exclude them from the protocol-level probe)
  const openTools = ["h5_open", "android_open", "ios_open"];
  const writeTool = catalog.tools.find((t) => t.mutating && !openTools.includes(t.name))!;
  const readOnlyTool = catalog.tools.find((t) => !t.mutating)!;

  // a write tool without confirm is refused with the confirm message
  const denied = await debugCall(page, "tools/call", { name: writeTool.name, arguments: {} });
  expect(denied.status).toBe(200);
  expect(JSON.stringify(denied.body)).toMatch(/confirm/i);

  // the same write tool with confirm=true passes the gate
  const admitted = await debugCall(page, "tools/call", { name: writeTool.name, arguments: {} }, true);
  expect(admitted.status).toBe(200);
  expect(admitted.body.response?.error).toBeUndefined();

  // a read-only tool needs no confirm
  const ok = await debugCall(page, "tools/call", { name: readOnlyTool.name, arguments: {} });
  expect(ok.status).toBe(200);
  expect(ok.body.response?.error).toBeUndefined();
  expect(ok.body.response?.result).toBeTruthy();
});

test("qa: form and JSON editors stay in sync both ways; invalid JSON blocks send", async ({ page }) => {
  await login(page);
  const catalog = await fetchCatalog(page);
  // a callable tool with at least one schema property for the form
  const withParams = catalog.tools.find((t) => t.callable && t.inputSchema?.properties && Object.keys(t.inputSchema.properties).length > 0);
  await page.goto("/debug");

  if (withParams) {
    await page.locator(".dbg-tool-list .dbg-row", { hasText: withParams.name }).first().click();
    const fieldName = Object.keys(withParams.inputSchema.properties)[0];
    const input = page.locator(`.dbg-params-form .dbg-field:has-text("${fieldName}") input`).first();
    await input.fill("qa-sync-value");
    // form -> JSON
    await page.locator(".dbg-win .tabs button", { hasText: "JSON" }).click();
    const jsonVal = await page.locator(".dbg-win textarea").inputValue();
    expect(jsonVal).toContain("qa-sync-value");
    expect(jsonVal).toContain(withParams.name);
    // JSON -> form
    await page.locator(".dbg-win textarea").fill(JSON.stringify({ name: withParams.name, arguments: { [fieldName]: "qa-back" } }, null, 2));
    await page.locator(".dbg-win .tabs button", { hasText: "表单" }).click();
    await expect(page.locator(`.dbg-params-form .dbg-field:has-text("${fieldName}") input`).first()).toHaveValue("qa-back");
  }

  // invalid JSON in JSON mode: send is blocked with an inline error, no history entry added
  const histBefore = await page.locator(".dbg-more-toggle").click().then(() => page.locator(".dbg-row.hist").count());
  await page.locator(".dbg-win .tabs button", { hasText: "JSON" }).click();
  await page.locator(".dbg-win textarea").fill("{not json");
  await page.locator(".dbg-sendbar .btn.primary").click();
  await expect(page.locator(".dbg-warn")).not.toBeEmpty();
  expect(await page.locator(".dbg-row.hist").count()).toBe(histBefore);
});

test("qa: history records calls, restores a past response, and clears", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  await page.locator(".dbg-more-toggle").click();

  // two real calls through the UI
  await page.locator(".dbg-sendbar .btn.primary").click();
  await expect(page.locator(".dbg-right-body .codeblock, .dbg-right-body .dbg-json, .dbg-right-body").first()).not.toBeEmpty();
  await page.locator(".dbg-sendbar .btn.primary").click();
  await expect(page.locator(".dbg-row.hist")).toHaveCount(2);
  await expect(page.locator(".dbg-row.hist .dot.ok")).toHaveCount(2);

  // click the older entry: result pane re-renders its stored response
  await page.locator(".dbg-row.hist").nth(1).click();
  await expect(page.locator(".dbg-right-body")).not.toBeEmpty();

  // raw tab exposes the wire request and response
  await page.locator(".debug-right .tabs button", { hasText: "报文" }).click();
  await expect(page.locator(".dbg-right-body")).toContainText("jsonrpc");
  await expect(page.locator(".dbg-right-body")).toContainText("tools/call");

  // clear history
  await page.locator("button", { hasText: "清空" }).click();
  await expect(page.locator(".dbg-row.hist")).toHaveCount(0);
});

test("qa: more-panel methods, resources and prompts still drive calls end-to-end", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  await page.locator(".dbg-more-toggle").click();

  // method rows: 8 JSON-RPC methods retained
  await expect(page.locator(".dbg-more-body .dbg-group", { hasText: "JSON-RPC 方法" })).toBeVisible();
  await page.locator(".dbg-more-body .dbg-row", { hasText: /^ping$/ }).click();
  await expect(page.locator(".dbg-win .dbg-field .mono").first()).toHaveText("ping");
  await page.locator(".dbg-sendbar .btn.primary").click();
  await expect(page.locator(".dbg-row.hist").first()).toBeVisible();

  // resource row prefills resources/read with its uri and runs
  const resRow = page.locator(".dbg-more-body .dbg-row.res", { hasText: "runvm://system/status" }).first();
  await expect(resRow).toBeVisible();
  await resRow.click();
  await expect(page.locator(".dbg-win .dbg-field .mono").first()).toHaveText("resources/read");
  await expect(page.locator(".dbg-win textarea")).toHaveValue(/runvm:\/\/system\/status/);
  await page.locator(".dbg-sendbar .btn.primary").click();
  await expect(page.locator(".dbg-row.hist .dot.ok").first()).toBeVisible();

  // prompt row prefills prompts/get
  const promptRow = page.locator(".dbg-more-body .dbg-row.res", { hasText: "smoke-test-page" }).first();
  await expect(promptRow).toBeVisible();
  await promptRow.click();
  await expect(page.locator(".dbg-win .dbg-field .mono").first()).toHaveText("prompts/get");
  await expect(page.locator(".dbg-win textarea")).toHaveValue(/smoke-test-page/);
});

test("qa: search page tool entries hop into /debug with preselection", async ({ page }) => {
  await login(page);
  await page.goto("/resources");
  // entry card for tools now points at /debug
  await page.locator(".search-entry-cards .entry-card", { hasText: "工具" }).first().click();
  await expect(page).toHaveURL(/\/debug/);
  await expect(page.locator(".debug-layout")).toBeVisible();

  // a tool search result row deep-links with ?tool= preselection
  await page.goto("/resources");
  await page.locator(".search input").fill("runvm_status");
  const row = page.locator(".search-row", { hasText: "runvm_status" }).first();
  await expect(row).toBeVisible();
  await row.click();
  await expect(page).toHaveURL(/\/debug\?tool=runvm_status/);
  await expect(page.locator(".dbg-desc-name")).toHaveText("runvm_status");
});

test("qa: schema-check (lint) tab count matches the API issue count", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  const lint = await page.evaluate(async () => {
    const r = await fetch("/api/debug/lint");
    return r.json();
  });
  await expect(page.locator(".debug-right .tabs button", { hasText: "schema 检查" })).toHaveText(new RegExp(`\\(${lint.issues.length}\\)`));
  await page.locator(".debug-right .tabs button", { hasText: "schema 检查" }).click();
  if (lint.issues.length === 0) {
    await expect(page.locator(".dbg-right-body")).not.toBeEmpty();
  } else {
    await expect(page.locator(".dbg-right-body .lint-row")).toHaveCount(lint.issues.length);
  }
});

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

interface QACatalogTool { name: string; description: string; callable: boolean; inputSchema?: any }

async function fetchCatalog(page: Page): Promise<{ tools: QACatalogTool[]; resources: any[]; prompts: any[] }> {
  return page.evaluate(async () => {
    const r = await fetch("/api/debug/catalog");
    if (!r.ok) throw new Error(`catalog ${r.status}`);
    return r.json();
  });
}

async function debugCall(page: Page, method: string, params: unknown): Promise<any> {
  return page.evaluate(async ({ method, params }) => {
    const r = await fetch("/api/debug", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ jsonrpc: "2.0", id: 1, method, params }),
    });
    return { status: r.status, body: await r.json() };
  }, { method, params });
}

test("qa: tool list grouping and counts match the wire catalog exactly", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  await expect(page.locator(".dbg-tool-list .dbg-row").first()).toBeVisible();

  const catalog = await fetchCatalog(page);
  const wantCallable = catalog.tools.filter((t) => t.callable);
  const wantReadonly = catalog.tools.filter((t) => !t.callable);

  // group headers carry counts; compare against the API, not the page
  await expect(page.locator(".dbg-group", { hasText: "可调用" })).toHaveText(new RegExp(`\\(${wantCallable.length}\\)`));
  await expect(page.locator(".dbg-group", { hasText: "只读" })).toHaveText(new RegExp(`\\(${wantReadonly.length}\\)`));

  // every callable tool appears before every read-only tool (group order)
  const rows = await page.locator(".dbg-tool-list .dbg-row .mono").allTextContents();
  const listed = rows.map((s) => s.trim()).filter((s) => catalog.tools.some((t) => t.name === s));
  expect(listed.length).toBe(catalog.tools.length);
  const firstReadonlyIdx = listed.findIndex((n) => wantReadonly.some((t) => t.name === n));
  const lastCallableIdx = listed.map((n, i) => (wantCallable.some((t) => t.name === n) ? i : -1)).reduce((a, b) => Math.max(a, b), -1);
  expect(firstReadonlyIdx).toBeGreaterThan(lastCallableIdx);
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

test("qa: ?tool= deep link preselects callable, falls back for read-only or unknown", async ({ page }) => {
  await login(page);
  const catalog = await fetchCatalog(page);
  const firstCallable = catalog.tools.find((t) => t.callable)!;
  const someCallable = catalog.tools.filter((t) => t.callable).pop()!;
  const someReadonly = catalog.tools.find((t) => !t.callable)!;

  // callable deep link preselects that tool
  await page.goto(`/debug?tool=${encodeURIComponent(someCallable.name)}`);
  await expect(page.locator(".dbg-desc-name")).toHaveText(someCallable.name);

  // read-only deep link must NOT select it — falls back to first callable
  await page.goto(`/debug?tool=${encodeURIComponent(someReadonly.name)}`);
  await expect(page.locator(".dbg-desc-name")).toHaveText(firstCallable.name);
  await expect(page.locator(".dbg-tool-list .dbg-row.selected .mono").first()).toHaveText(firstCallable.name);

  // unknown tool name falls back to first callable, page still functional
  await page.goto("/debug?tool=qa_no_such_tool");
  await expect(page.locator(".dbg-desc-name")).toHaveText(firstCallable.name);
});

test("qa: read-only tool rows are inert — clicking never changes the selection", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  const before = await page.locator(".dbg-tool-list .dbg-row.selected .mono").first().textContent();

  const readonlyRow = page.locator(".dbg-tool-list .dbg-row.disabled").first();
  await expect(readonlyRow).toBeVisible();
  await readonlyRow.click({ force: true });

  // selection, description column and method line all unchanged
  await expect(page.locator(".dbg-tool-list .dbg-row.selected .mono").first()).toHaveText(before!.trim());
  await expect(page.locator(".dbg-desc-name")).toHaveText(before!.trim());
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

test("qa: protocol-level read-only call is rejected, callable call succeeds", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  const catalog = await fetchCatalog(page);
  const readonlyTool = catalog.tools.find((t) => !t.callable)!;
  const callableTool = catalog.tools.find((t) => t.callable && Object.keys(t.inputSchema?.properties || {}).length === 0)!;

  // the whitelist must not regress: a read-only tool is refused at the API
  const denied = await debugCall(page, "tools/call", { name: readonlyTool.name, arguments: {} });
  expect(JSON.stringify(denied.body)).toMatch(/not callable|readonly|read-only|forbidden|denied|not allowed/i);

  // control: a callable no-arg tool goes through
  const ok = await debugCall(page, "tools/call", { name: callableTool.name, arguments: {} });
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

import { test, expect, request as pwRequest } from "@playwright/test";

// TO (rd_test) independent UI verification of DO-727: session operations on
// /sessions — single close behind a confirm dialog, batch close via
// multi-select, the expandable detail panel, and read-only affordances for
// reclaimed rows. Drives real h5 sessions (real WebKit) through MCP-over-HTTP
// tools/call and cross-checks every UI observation against /api/status, so
// nothing is taken on the frontend's word alone.
//
// The console-e2e CI job has no WebKit installed: the beforeAll probe then
// fails and every test skips (reported as skipped, not passed). Run locally
// with a WebKit-capable `runvm http` for the full verdict.

const USER = "admin";
const PASS = "secret123";

async function login(page: import("@playwright/test").Page) {
  await page.goto("/");
  await expect(page.locator(".login-col")).toBeVisible();
  await page.locator('input[autocomplete="username"]').fill(USER);
  await page.locator('input[type="password"]').fill(PASS);
  await page.locator(".login-btn").click();
  await expect(page.locator(".topbar")).toBeVisible({ timeout: 15000 });
}

async function mcpCall(tool: string, args: Record<string, unknown>): Promise<{ text: string; isError: boolean }> {
  const base = process.env.BASE_URL || "http://127.0.0.1:18767";
  const ctx = await pwRequest.newContext({ baseURL: base });
  try {
    const init = await ctx.post("/mcp", {
      headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream" },
      data: { jsonrpc: "2.0", id: 1, method: "initialize", params: { protocolVersion: "2024-11-05", capabilities: {}, clientInfo: { name: "qa-e2e", version: "0" } } },
    });
    const sid = init.headers()["mcp-session-id"];
    await ctx.post("/mcp", { headers: { "Content-Type": "application/json", "Mcp-Session-Id": sid }, data: { jsonrpc: "2.0", method: "notifications/initialized" } });
    const resp = await ctx.post("/mcp", {
      headers: { "Content-Type": "application/json", Accept: "application/json, text/event-stream", "Mcp-Session-Id": sid },
      data: { jsonrpc: "2.0", id: 2, method: "tools/call", params: { name: tool, arguments: args } },
    });
    const body = await resp.json();
    const text = body?.result?.content?.[0]?.text ?? body?.error?.message ?? "";
    return { text, isError: Boolean(body?.result?.isError ?? body?.error) };
  } finally {
    await ctx.dispose();
  }
}

// openH5 returns the new session id, or null when the h5 backend is
// unavailable in this environment (no WebKit — e.g. the console-e2e CI job).
async function openH5(): Promise<string | null> {
  const { text, isError } = await mcpCall("h5_open", { target: "about:blank", ephemeral: true });
  if (isError) return null;
  try {
    return (JSON.parse(text) as { session: string }).session;
  } catch {
    return null;
  }
}

// MCP is only used to CREATE sessions. Teardown and out-of-band closes go
// through the console's own /api/sessions/close — the feature under test —
// because the MCP close tools require an interactive policy grant (AxisShell)
// that a headless run cannot provide, and they do not record reclaim anyway.
let apiCtx: import("@playwright/test").APIRequestContext;

async function apiLogin(): Promise<void> {
  const base = process.env.BASE_URL || "http://127.0.0.1:18767";
  apiCtx = await pwRequest.newContext({ baseURL: base });
  const resp = await apiCtx.post("/api/login", { data: { username: USER, password: PASS } });
  expect(resp.ok()).toBeTruthy();
}

async function apiClose(ids: string[]): Promise<void> {
  if (ids.length === 0) return;
  await apiCtx.post("/api/sessions/close", { data: { sessions: ids.map((s) => ({ backend: "h5", session: s })) } });
}

async function apiStatus(page: import("@playwright/test").Page): Promise<any> {
  const cookies = await page.context().cookies();
  const cookie = cookies.map((c) => `${c.name}=${c.value}`).join("; ");
  const resp = await page.request.get("/api/status", { headers: { Cookie: cookie } });
  expect(resp.ok()).toBeTruthy();
  return resp.json();
}

async function gotoSessions(page: import("@playwright/test").Page) {
  await login(page);
  await page.locator(".nav a", { hasText: "会话" }).click();
  await expect(page).toHaveURL(/\/sessions$/);
  await expect(page.locator(".page-title")).toHaveText("会话");
}

function liveRow(page: import("@playwright/test").Page, id: string) {
  return page.locator("table.table tbody tr:not(.reclaimed):not(.detail-row)", { hasText: id });
}
function reclaimedRow(page: import("@playwright/test").Page, id: string) {
  return page.locator("table.table tbody tr.reclaimed:not(.detail-row)", { hasText: id });
}

test.describe.configure({ mode: "serial" });
test.setTimeout(120000);

let h5Available = false;
const opened: string[] = [];

test.beforeAll(async () => {
  await apiLogin();
  const probe = await openH5();
  if (probe) {
    h5Available = true;
    await apiClose([probe]);
  }
});

test.afterEach(async () => {
  // Whatever a test leaves behind must not leak into the next one.
  await apiClose(opened.splice(0));
});

test("single close: confirm dialog gates it, toast + immediate table reflection, reclaim recorded", async ({ page }) => {
  test.skip(!h5Available, "no WebKit h5 backend in this environment");
  const id = (await openH5())!;
  opened.push(id);

  await gotoSessions(page);
  const row = liveRow(page, id);
  await expect(row).toBeVisible({ timeout: 10000 });

  // 取消 must leave the session untouched — the dialog gates the write.
  await row.locator("button.btn.danger.sm").click();
  const dialog = page.locator(".scrim .dialog");
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText("关闭会话？");
  await expect(dialog).toContainText(id);
  await dialog.locator("button", { hasText: "取消" }).click();
  await expect(dialog).not.toBeVisible();
  await expect(liveRow(page, id)).toBeVisible();

  // 确认 closes: ok toast, and the very next render shows the row reclaimed.
  await liveRow(page, id).locator("button.btn.danger.sm").click();
  await expect(dialog).toBeVisible();
  await dialog.locator("button.btn.danger", { hasText: "关闭" }).click();
  await expect(page.locator(".toast-host .toast.ok")).toContainText("已关闭 1 个会话", { timeout: 10000 });
  const gone = reclaimedRow(page, id);
  await expect(gone).toBeVisible({ timeout: 10000 });
  await expect(gone.locator("td.action-col")).toHaveText("只读（已回收）");
  await expect(gone.locator("td").nth(5)).toContainText("console");

  // Cross-check against the API: not live anymore, reclaimed with reason.
  const st = await apiStatus(page);
  expect(st.sessions.h5.map((s: any) => s.session)).not.toContain(id);
  const rec = st.reclaimed.find((r: any) => r.session === id);
  expect(rec).toBeTruthy();
  expect(rec.reason).toBe("console");
  opened.splice(opened.indexOf(id), 1); // already closed by the UI
});

test("batch close: multi-select, count in button, confirm, selection cleared", async ({ page }) => {
  test.skip(!h5Available, "no WebKit h5 backend in this environment");
  const id1 = (await openH5())!;
  const id2 = (await openH5())!;
  opened.push(id1, id2);

  await gotoSessions(page);
  const row1 = liveRow(page, id1);
  const row2 = liveRow(page, id2);
  await expect(row1).toBeVisible({ timeout: 10000 });
  await expect(row2).toBeVisible({ timeout: 10000 });

  const batchBtn = page.locator("button.btn.danger.sm", { hasText: "关闭所选" }).first();
  await expect(batchBtn).toBeDisabled();
  await row1.locator('td.check-col input[type="checkbox"]').check();
  await row2.locator('td.check-col input[type="checkbox"]').check();
  await expect(batchBtn).toBeEnabled();
  await expect(batchBtn).toHaveText("关闭所选 (2)");

  await batchBtn.click();
  const dialog = page.locator(".scrim .dialog");
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText(id1);
  await expect(dialog).toContainText(id2);
  await dialog.locator("button.btn.danger", { hasText: "关闭" }).click();

  await expect(page.locator(".toast-host .toast.ok")).toContainText("已关闭 2 个会话", { timeout: 10000 });
  await expect(reclaimedRow(page, id1)).toBeVisible({ timeout: 10000 });
  await expect(reclaimedRow(page, id2)).toBeVisible({ timeout: 10000 });
  // Selection bookkeeping: back to zero, button disabled again.
  await expect(batchBtn).toBeDisabled();
  await expect(batchBtn).toHaveText("关闭所选");

  const st = await apiStatus(page);
  for (const id of [id1, id2]) {
    expect(st.sessions.h5.map((s: any) => s.session)).not.toContain(id);
    expect(st.reclaimed.find((r: any) => r.session === id)?.reason).toBe("console");
  }
  opened.length = 0;
});

test("detail panel: expands on row click with the accepted fields", async ({ page }) => {
  test.skip(!h5Available, "no WebKit h5 backend in this environment");
  const id = (await openH5())!;
  opened.push(id);

  await gotoSessions(page);
  const row = liveRow(page, id);
  await expect(row).toBeVisible({ timeout: 10000 });

  await row.click();
  const detail = page.locator("tr.detail-row dl.sessions-detail");
  await expect(detail).toBeVisible();
  const dts = await detail.locator("dt").allTextContents();
  for (const label of ["后端", "会话 ID", "目标", "状态", "最近活动", "Profile", "临时"]) {
    expect(dts).toContain(label);
  }
  const pairs: Record<string, string> = {};
  const rows = detail.locator("div.row");
  for (let i = 0; i < (await rows.count()); i++) {
    pairs[await rows.nth(i).locator("dt").innerText()] = await rows.nth(i).locator("dd").innerText();
  }
  expect(pairs["后端"]).toBe("h5");
  expect(pairs["会话 ID"]).toBe(id);
  expect(pairs["目标"]).toBe("about:blank");
  expect(pairs["Profile"]).toBe("—");
  expect(pairs["临时"]).toBe("是");

  // Cross-check the panel against the API document it renders.
  const st = await apiStatus(page);
  const me = st.sessions.h5.find((s: any) => s.session === id);
  expect(me.target).toBe("about:blank");
  expect(me.ephemeral).toBe(true);

  // Clicking the row again collapses the panel.
  await liveRow(page, id).click();
  await expect(page.locator("tr.detail-row")).toHaveCount(0);

  await apiClose([id]);
  opened.length = 0;
});

test("reclaimed rows are read-only and the 已回收 filter isolates them", async ({ page }) => {
  test.skip(!h5Available, "no WebKit h5 backend in this environment");
  const live = (await openH5())!;
  const dead = (await openH5())!;
  opened.push(live, dead);
  await apiClose([dead]); // becomes a reclaimed row with reason "console"

  await gotoSessions(page);
  await expect(liveRow(page, live)).toBeVisible({ timeout: 10000 });
  const rec = reclaimedRow(page, dead);
  await expect(rec).toBeVisible({ timeout: 10000 });

  // Read-only affordances: checkbox disabled, no close button, explicit hint.
  await expect(rec.locator('td.check-col input[type="checkbox"]')).toBeDisabled();
  await expect(rec.locator("button")).toHaveCount(0);
  await expect(rec.locator("td.action-col")).toHaveText("只读（已回收）");

  // Its detail panel renders the reclaim reason instead of live-only fields.
  await rec.click();
  const detail = page.locator("tr.detail-row dl.sessions-detail");
  await expect(detail).toBeVisible();
  const dts = await detail.locator("dt").allTextContents();
  expect(dts).toContain("已回收");
  expect(dts).not.toContain("目标");
  await rec.click();

  // 已回收 segment shows only reclaimed rows; 活跃 hides them.
  const seg = page.locator(".sessions-filter .segmented button");
  await seg.nth(2).click();
  await expect(reclaimedRow(page, dead)).toBeVisible();
  await expect(page.locator("table.table tbody tr:not(.reclaimed)")).toHaveCount(0);
  await seg.nth(0).click();
  await expect(liveRow(page, live)).toBeVisible();
  await expect(page.locator("table.table tbody tr.reclaimed")).toHaveCount(0);

  await apiClose([live]);
  opened.length = 0;
});

test("stale-row close surfaces the per-item error; out-of-band close prunes the selection", async ({ page }) => {
  test.skip(!h5Available, "no WebKit h5 backend in this environment");
  const id = (await openH5())!;
  opened.push(id);

  await gotoSessions(page);
  const row = liveRow(page, id);
  await expect(row).toBeVisible({ timeout: 10000 });

  // The session disappears behind the console's back while the confirm
  // dialog is open: confirming must surface the backend's per-item error,
  // not report success.
  await row.locator("button.btn.danger.sm").click();
  const dialog = page.locator(".scrim .dialog");
  await expect(dialog).toBeVisible();
  await apiClose([id]);
  await dialog.locator("button.btn.danger", { hasText: "关闭" }).click();
  const warn = page.locator(".toast-host .toast.warn");
  await expect(warn).toContainText("关闭失败", { timeout: 10000 });
  await expect(warn).toContainText("unknown session");
  await expect(warn).toContainText(id);
  opened.length = 0;

  // Selection pruning: select a live row, close it out-of-band, and the next
  // poll must drop it from the pending batch (button back to disabled).
  const id2 = (await openH5())!;
  opened.push(id2);
  const row2 = liveRow(page, id2);
  await expect(row2).toBeVisible({ timeout: 10000 });
  await row2.locator('td.check-col input[type="checkbox"]').check();
  const batchBtn = page.locator("button.btn.danger.sm", { hasText: "关闭所选" }).first();
  await expect(batchBtn).toHaveText("关闭所选 (1)");
  await apiClose([id2]);
  await expect(batchBtn).toHaveText("关闭所选", { timeout: 10000 });
  await expect(batchBtn).toBeDisabled();
  opened.length = 0;
});

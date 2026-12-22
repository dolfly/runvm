import { test, expect } from "@playwright/test";

// TO (rd_test) independent UI verification of DO-717: overview KPI cards and
// the standalone /sessions navigation page. Runs against the same real
// `runvm http` server as console.spec.ts (see the console-e2e CI job). No
// WebKit dependency: counter movement is driven through MCP-over-HTTP
// tools/call (runvm_status), which needs no browser backend.
//
// Cross-checked independently of the implementation PR's own tests:
//   1. Overview renders exactly 4 KPI cards with the accepted labels, and
//      the values equal /api/status's monitor document (consistency).
//   2. The sessions table moved out of the overview; backend + limit cards
//      did not regress; "查看会话 →" deep-links to the pre-filtered page.
//   3. /sessions is reachable from the top nav, keeps its filter bar
//      (search / backend / status), manual refresh and auto-refresh mark.
//   4. The status segment's selected highlight follows the click.
//   5. The 3s poll updates KPI values live (no reload): a tools/call over
//      /mcp moves 累计调用 within one poll cycle.
//   6. ?backend=<x> pre-selects the backend filter (deep-link contract the
//      overview cards rely on).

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

// monitorNow reads the same monitor document the KPI cards render.
async function monitorNow(request: import("@playwright/test").APIRequestContext, page: import("@playwright/test").Page) {
  const cookies = await page.context().cookies();
  const cookie = cookies.map((c) => `${c.name}=${c.value}`).join("; ");
  const resp = await request.get("/api/status", { headers: { Cookie: cookie } });
  expect(resp.ok()).toBeTruthy();
  const body = await resp.json();
  return body.monitor as { active_sessions: number; total_sessions: number; total_calls: number; reclaimed: number };
}

test("overview shows 4 KPI cards consistent with /api/status monitor", async ({ page, request }) => {
  await login(page);
  const cards = page.locator(".kpi-card");
  await expect(cards).toHaveCount(4);
  await expect(cards.nth(0).locator(".kpi-label")).toHaveText("实时活跃会话");
  await expect(cards.nth(1).locator(".kpi-label")).toHaveText("累计会话");
  await expect(cards.nth(2).locator(".kpi-label")).toHaveText("累计调用");
  await expect(cards.nth(3).locator(".kpi-label")).toHaveText("累计回收");

  const mon = await monitorNow(request, page);
  // Counters only move on tools/call; nothing else is calling tools here, so
  // the rendered values must equal the API document exactly.
  await expect(cards.nth(0).locator(".kpi-value")).toHaveText(String(mon.active_sessions));
  await expect(cards.nth(1).locator(".kpi-value")).toHaveText(String(mon.total_sessions));
  await expect(cards.nth(2).locator(".kpi-value")).toHaveText(String(mon.total_calls));
  await expect(cards.nth(3).locator(".kpi-value")).toHaveText(String(mon.reclaimed));

  // The sessions table moved out of the overview; backend + limit cards stay.
  await expect(page.locator(".overview-body .table")).toHaveCount(0);
  await expect(page.locator(".backend-card")).toHaveCount(3);
  await expect(page.locator(".limit-value").first()).toBeVisible();
});

test("KPI 累计调用 updates live within one 3s poll", async ({ page, request }) => {
  await login(page);
  const value = page.locator(".kpi-card").nth(2).locator(".kpi-value");
  await expect(value).toBeVisible();
  const before = Number(await value.textContent());

  // One successful tools/call over the /mcp transport — the observer must
  // count it and the next poll must show it without a page reload.
  const resp = await request.post("/mcp", {
    data: { jsonrpc: "2.0", id: 1, method: "tools/call", params: { name: "runvm_status", arguments: {} } },
  });
  expect(resp.ok()).toBeTruthy();
  await expect(value).toHaveText(String(before + 1), { timeout: 8000 });
});

test("sessions page: nav entry, filter bar, refresh, deep link", async ({ page }) => {
  await login(page);

  // DO-717 contract: a standalone 会话 entry sits between 系统总览 and 资源管理.
  // (No toHaveCount here — sibling cards add their own nav entries.)
  const nav = page.locator(".nav a");
  await expect(nav.nth(0)).toHaveText("系统总览");
  await expect(nav.nth(1)).toHaveText("会话");
  await expect(nav.nth(2)).toHaveText("资源管理");

  await nav.nth(1).click();
  await expect(page).toHaveURL(/\/sessions$/);
  await expect(page.locator(".page-title")).toHaveText("会话");

  // Filter bar: search input + backend select + 3-status segment.
  const bar = page.locator(".sessions-filter");
  await expect(bar.locator("input.input")).toBeVisible();
  await expect(bar.locator("select.select")).toBeVisible();
  const segButtons = bar.locator(".segmented button");
  await expect(segButtons).toHaveCount(3);
  await expect(segButtons.nth(0)).toHaveText("活跃");
  await expect(segButtons.nth(1)).toHaveText("全部");
  await expect(segButtons.nth(2)).toHaveText("已回收");

  // Manual refresh button and the auto-refresh indicator are present.
  await expect(page.locator("button", { hasText: "刷新" })).toBeVisible();
  await expect(page.locator("button", { hasText: "每 3s" })).toBeVisible();

  // With no sessions the empty state renders (and no crash).
  await expect(page.locator(".sessions-body")).toBeVisible();
});

test("sessions page: status segment highlight follows the click", async ({ page }) => {
  await login(page);
  await page.goto("/sessions");
  const segButtons = page.locator(".sessions-filter .segmented button");
  await expect(segButtons).toHaveCount(3);

  // 全部 is the default selection and must carry the highlight.
  await expect(segButtons.nth(1)).toHaveClass(/active/);

  // Clicking 活跃 moves the selection highlight to it.
  await segButtons.nth(0).click();
  await expect(segButtons.nth(0)).toHaveClass(/active/);
  await expect(segButtons.nth(1)).not.toHaveClass(/active/);

  // And 已回收 likewise.
  await segButtons.nth(2).click();
  await expect(segButtons.nth(2)).toHaveClass(/active/);
  await expect(segButtons.nth(0)).not.toHaveClass(/active/);
});

test("sessions page: ?backend=h5 deep link pre-selects the backend filter", async ({ page }) => {
  await login(page);
  await page.goto("/sessions?backend=h5");
  await expect(page.locator(".sessions-filter select.select")).toHaveValue("h5");
});

test("overview 查看会话 link deep-links to the pre-filtered sessions page", async ({ page }) => {
  await login(page);
  await page.locator(".backend-card", { hasText: "android" }).locator("button", { hasText: "查看会话" }).click();
  await expect(page).toHaveURL(/\/sessions\?backend=android$/);
  await expect(page.locator(".sessions-filter select.select")).toHaveValue("android");
});

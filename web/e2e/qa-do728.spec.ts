// TO independent QA for DO-728 (debug page: every tool callable + read-only
// description fix + write-confirm gate). Written by the tester, not the
// developer: cases target the card's three acceptance criteria through the
// real UI, spying on the wire to prove what the page actually sends:
//   1. any tool click (incl. read-only) fills column 2 — covered in
//      qa-do720.spec.ts; here we pin the column-2 read/write pills instead
//   2. a state-changing call pops a confirm dialog; cancel sends NOTHING on
//      the wire; confirm sends exactly one /api/debug request whose body
//      carries top-level confirm:true, and the result is echoed
//   3. history distinguishes read/write calls with badges and keeps the
//      elapsed-time readout
//   4. the debug-window tool dropdown offers every catalog tool, not only
//      read-only ones ("所有工具可调试调用" at the form level)
import { test, expect, Page, Request } from "@playwright/test";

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

// watchDebugCalls records every POST /api/debug request body the page sends.
function watchDebugCalls(page: Page): { bodies: any[]; dispose: () => void } {
  const bodies: any[] = [];
  const onReq = (r: Request) => {
    if (r.method() === "POST" && r.url().includes("/api/debug")) {
      try {
        bodies.push(r.postDataJSON());
      } catch {
        bodies.push({ unparseable: r.postData() });
      }
    }
  };
  page.on("request", onReq);
  return { bodies, dispose: () => page.off("request", onReq) };
}

async function selectTool(page: Page, name: string) {
  await page.locator(".dbg-tool-list .dbg-row", { hasText: name }).first().click();
  await expect(page.locator(".dbg-desc-name")).toHaveText(name);
}

test("qa728: write call pops confirm; cancel sends nothing; confirm sends confirm:true once and echoes", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  const watch = watchDebugCalls(page);

  await selectTool(page, "runvm_close_all");
  await page.locator(".dbg-more-toggle").click();

  // send -> confirm dialog with danger button, tool name and params in body
  await page.locator(".dbg-sendbar .btn.primary").click();
  const dlg = page.locator(".scrim .dialog");
  await expect(dlg).toBeVisible();
  await expect(dlg).toContainText("确认调用写工具");
  await expect(dlg).toContainText("runvm_close_all");
  const confirmBtn = dlg.locator("button.danger", { hasText: "确认执行" });
  await expect(confirmBtn).toBeVisible();

  // cancel -> dialog closes, zero requests on the wire, zero history entries
  await dlg.locator("button", { hasText: "取消" }).click();
  await expect(page.locator(".scrim .dialog")).toHaveCount(0);
  expect(watch.bodies.length).toBe(0);
  await expect(page.locator(".dbg-row.hist")).toHaveCount(0);

  // send again -> confirm -> exactly one request, carrying top-level confirm:true
  await page.locator(".dbg-sendbar .btn.primary").click();
  await page.locator(".scrim .dialog button.danger", { hasText: "确认执行" }).click();

  await expect(page.locator(".dbg-row.hist")).toHaveCount(1, { timeout: 15000 });
  expect(watch.bodies.length).toBe(1);
  expect(watch.bodies[0].method).toBe("tools/call");
  expect(watch.bodies[0].params?.name).toBe("runvm_close_all");
  expect(watch.bodies[0].confirm).toBe(true);

  // result echoed in the right pane; history row carries the 写 badge + ok dot
  await expect(page.locator(".dbg-right-body")).not.toBeEmpty();
  await expect(page.locator(".dbg-row.hist .pill", { hasText: "写" }).first()).toBeVisible();
  await expect(page.locator(".dbg-row.hist .dot.ok").first()).toBeVisible();

  // elapsed-time readout rendered next to the send button (fmtMs, e.g. "3 ms")
  await expect(page.locator(".dbg-sendbar .mute.mono")).toContainText(/ms/);

  watch.dispose();
});

test("qa728: read-only call skips the dialog, sends no confirm flag, gets 读 badge", async ({ page }) => {
  await login(page);
  await page.goto("/debug");
  const watch = watchDebugCalls(page);

  await selectTool(page, "runvm_status");
  await page.locator(".dbg-more-toggle").click();
  await page.locator(".dbg-sendbar .btn.primary").click();

  // no dialog ever appears; result lands directly
  await expect(page.locator(".dbg-row.hist")).toHaveCount(1, { timeout: 15000 });
  await expect(page.locator(".scrim .dialog")).toHaveCount(0);

  expect(watch.bodies.length).toBe(1);
  expect(watch.bodies[0].params?.name).toBe("runvm_status");
  expect(watch.bodies[0].confirm).toBeUndefined();

  // history badge distinguishes the read call; result pane echoes the response
  await expect(page.locator(".dbg-row.hist .pill", { hasText: "读" }).first()).toBeVisible();
  await expect(page.locator(".dbg-right-body")).not.toBeEmpty();

  watch.dispose();
});

test("qa728: column-2 pill marks write tools vs read-only tools", async ({ page }) => {
  await login(page);
  await page.goto("/debug");

  await selectTool(page, "runvm_status");
  await expect(page.locator(".dbg-desc-head .pill")).toHaveText("只读");

  await selectTool(page, "runvm_write");
  await expect(page.locator(".dbg-desc-head .pill")).toHaveText("写 / 状态变更");

  // connection bar no longer claims read-only; it advertises the confirm gate
  await expect(page.locator(".debug-conn .pill")).toHaveText("写操作需确认");
});

test("qa728: debug-window tool dropdown offers every catalog tool", async ({ page }) => {
  await login(page);
  const catalog = await page.evaluate(async () => {
    const r = await fetch("/api/debug/catalog");
    return r.json();
  });

  await page.goto("/debug");
  const options = await page.locator(".dbg-win select option").allTextContents();
  expect(options.length).toBe(catalog.tools.length);
  for (const t of catalog.tools) {
    expect(options).toContain(t.name);
  }
  // write tools that previously had no call entry are now selectable
  expect(options).toContain("runvm_write");
  expect(options).toContain("webbrain");
  expect(options).toContain("runvm_close_all");
});

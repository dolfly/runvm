// TO independent QA for DO-723 (/api/debug invalid JSON → HTTP 200 + empty body).
// Written by the tester, not the developer: drives the wire endpoint with raw
// request bytes the page itself never produces (broken/truncated/empty/non-UTF8
// bodies, wrong-shape JSON), cross-checks the auth boundary, and verifies the
// debug page renders JSON-RPC error responses in the Result tab — both a real
// server error and the exact parse-error body this fix produces (injected).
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

interface RawDebugResult {
  status: number;
  contentType: string | null;
  text: string;
  json: any;
  parseError: string | null;
}

// rawDebug posts arbitrary bytes to /api/debug from the logged-in page and
// reports whether the body is parseable JSON — the old bug returned HTTP 200
// with an empty body, which JSON.parse cannot read.
async function rawDebug(page: Page, body: string): Promise<RawDebugResult> {
  return page.evaluate(async (b64) => {
    const bytes = Uint8Array.from(atob(b64), (c) => c.charCodeAt(0));
    const r = await fetch("/api/debug", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: bytes,
    });
    const text = await r.text();
    let json: any = null;
    let parseError: string | null = null;
    try {
      json = JSON.parse(text);
    } catch (e) {
      parseError = String(e);
    }
    return { status: r.status, contentType: r.headers.get("content-type"), text, json, parseError };
  }, Buffer.from(body, "utf8").toString("base64"));
}

function expectParseErrorShape(r: RawDebugResult, rawEcho: string) {
  expect(r.status, `status for ${JSON.stringify(rawEcho)}`).toBe(200);
  expect(r.contentType).toContain("application/json");
  expect(r.text.length, "body must not be empty (DO-723 regression)").toBeGreaterThan(0);
  expect(r.parseError, `body must be parseable JSON, got ${JSON.stringify(r.text.slice(0, 120))}`).toBeNull();
  expect(r.json.response?.error?.code).toBe(-32700);
  expect(String(r.json.response?.error?.message ?? "").length).toBeGreaterThan(0);
  // raw bytes are echoed as a string so the envelope stays serializable
  expect(typeof r.json.request).toBe("string");
}

test("qa: issue reproduction — '{not json' yields a parseable -32700 JSON-RPC error", async ({ page }) => {
  await login(page);
  const r = await rawDebug(page, "{not json");
  expectParseErrorShape(r, "{not json");
  expect(r.json.request).toBe("{not json");
  expect(String(r.json.response.error.message)).toMatch(/invalid JSON/i);
});

test("qa: boundary bodies — empty, truncated, non-UTF8 all yield -32700, never an empty body", async ({ page }) => {
  await login(page);
  const empty = await rawDebug(page, "");
  expectParseErrorShape(empty, "empty body");

  const truncated = await rawDebug(page, '{"jsonrpc":"2.0","id":7,"method":"tools/');
  expectParseErrorShape(truncated, "truncated JSON");
  expect(truncated.json.request).toBe('{"jsonrpc":"2.0","id":7,"method":"tools/');

  // 0xFF 0xFE is not valid UTF-8; the old json.RawMessage echo made the whole
  // response unencodable here too, not just on broken syntax.
  const nonUtf8 = await page.evaluate(async () => {
    const r = await fetch("/api/debug", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: new Uint8Array([0xff, 0xfe, 0x7b]),
    });
    const text = await r.text();
    let json: any = null;
    try { json = JSON.parse(text); } catch { /* empty body lands here */ }
    return { status: r.status, text, json };
  });
  expect(nonUtf8.status).toBe(200);
  expect(nonUtf8.json?.response?.error?.code).toBe(-32700);
});

test("qa: valid JSON with wrong shape returns -32600, distinct from a parse error", async ({ page }) => {
  await login(page);
  const r = await rawDebug(page, "123");
  expect(r.status).toBe(200);
  expect(r.parseError).toBeNull();
  expect(r.json.response?.error?.code).toBe(-32600);
  expect(String(r.json.response?.error?.message ?? "").length).toBeGreaterThan(0);
});

test("qa: valid envelope still proxies normally (no regression on the happy path)", async ({ page }) => {
  await login(page);
  const r = await rawDebug(page, JSON.stringify({ jsonrpc: "2.0", id: 1, method: "tools/list", params: {} }));
  expect(r.status).toBe(200);
  expect(r.parseError).toBeNull();
  expect(Array.isArray(r.json.response?.result?.tools)).toBe(true);
  expect(r.json.response?.error).toBeUndefined();
});

test("qa: auth boundary unchanged — no session cookie still rejects with 401", async ({ page }) => {
  await login(page);
  const status = await page.evaluate(async () => {
    const r = await fetch("/api/debug", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: "{not json",
      credentials: "omit",
    });
    return r.status;
  });
  expect(status).toBe(401);
});

async function sendResourcesRead(page: Page, uri: string) {
  await page.goto("/debug");
  await expect(page.locator(".dbg-tool-list .dbg-row").first()).toBeVisible();
  await page.locator(".dbg-more-toggle").click();
  await page.locator(".dbg-more-body .dbg-row").filter({ hasText: /^resources\/read$/ }).click();
  await page.locator(".dbg-win textarea").fill(JSON.stringify({ uri }));
  await page.locator(".dbg-sendbar button.btn.primary").click();
}

test("qa: Result tab renders a real JSON-RPC error as text, never blank", async ({ page }) => {
  await login(page);
  await sendResourcesRead(page, "runvm://files/user/qa-do723-no-such-file.txt");
  const body = page.locator(".dbg-right-body");
  await expect(body).toContainText("-32602", { timeout: 15000 });
  await expect(body).toContainText(/unknown uri|no such|not found/i);
  // the Raw tab keeps the full error envelope readable too
  await page.locator(".dbg-result .tabs button", { hasText: "报文" }).click();
  await expect(page.locator(".dbg-right-body")).toContainText('"error"');
});

test("qa: Result tab renders the exact parse-error body this fix produces (injected response)", async ({ page }) => {
  // The page always sends well-formed envelopes, so the -32700 wire body is
  // injected at the fetch layer: this is byte-for-byte what the fixed server
  // answers to an invalid JSON debug request (verified by curl in rd_test).
  await page.route("**/api/debug", (route) => {
    if (route.request().method() !== "POST") return route.continue();
    return route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({
        request: "{not json",
        response: { jsonrpc: "2.0", error: { code: -32700, message: "invalid JSON" } },
      }),
    });
  });
  await login(page);
  await page.goto("/debug");
  await expect(page.locator(".dbg-tool-list .dbg-row").first()).toBeVisible();
  await page.locator(".dbg-more-toggle").click();
  await page.locator(".dbg-more-body .dbg-row").filter({ hasText: /^tools\/list$/ }).click();
  await page.locator(".dbg-sendbar button.btn.primary").click();
  const body = page.locator(".dbg-right-body");
  await expect(body).toContainText("-32700", { timeout: 15000 });
  await expect(body).toContainText("invalid JSON");
});

import { test, expect } from "@playwright/test";

// TO independent QA for DO-721 (login page, direction A). Cases are designed
// against the card's acceptance criteria and JO's direction-A mockup
// (runvm-console-proto.html / shot-1280-a-login.png), not against the
// developer's own test suite:
//   1. visual 1:1 with DESIGN.md + the direction-A mockup
//   2. Enter submit / ?next= deep-link return / inline error must not regress
//   3. no server readings leak before login
//   4. a11y & keyboard reachability must not regress (focus ring, role=alert)

const USER = "admin";
const PASS = "secret123";

const user = (page: import("@playwright/test").Page) => page.locator('input[autocomplete="username"]');
const pass = (page: import("@playwright/test").Page) => page.locator('input[type="password"]');

test("QA: Enter key submits from both fields and explicit ?next= wins", async ({ page }) => {
  await page.goto("/?next=/debug");
  await expect(page.locator(".login-col")).toBeVisible();
  await user(page).fill(USER);
  await pass(page).fill(PASS);
  await pass(page).press("Enter");
  // full reload onto the deep link (§7.1)
  await expect(page.locator(".topbar")).toBeVisible({ timeout: 15000 });
  await expect(page).toHaveURL(/\/debug$/);
  await expect(page.locator(".debug-layout")).toBeVisible();
});

test("QA: failed login shows inline role=alert error, keeps inputs, refocuses password", async ({ page }) => {
  await page.goto("/");
  await user(page).fill(USER);
  await pass(page).fill("wrong-password");
  await page.locator(".login-btn").click();

  const err = page.locator(".login-err");
  await expect(err).toBeVisible();
  await expect(err).toHaveAttribute("role", "alert");
  await expect(err).not.toBeEmpty();
  // NOTE (TO finding, pre-existing since DO-143, out of this card's scope):
  // the surface text is the bare status word "unauthorized" — req() maps any
  // 401 to ApiError(401, "unauthorized") without reading the body, so the
  // server's "invalid credentials" and the mockup's「用户名或密码错误」never
  // reach the UI. Tracked as a follow-up, not blocked here.
  // inputs are not cleared; focus returns to the password field (DESIGN §7.1)
  await expect(user(page)).toHaveValue(USER);
  await expect(pass(page)).toHaveValue("wrong-password");
  await expect(pass(page)).toBeFocused();
  // controls re-enabled for retry
  await expect(page.locator(".login-btn")).toBeEnabled();
});

test("QA: submitting state disables button and inputs (loading)", async ({ page }) => {
  // Hold the login response so the in-flight state is observable.
  await page.route("**/api/login", async (route) => {
    await new Promise((r) => setTimeout(r, 800));
    await route.fulfill({ status: 401, body: "invalid credentials" });
  });
  await page.goto("/");
  await user(page).fill(USER);
  await pass(page).fill("x");
  await page.locator(".login-btn").click();
  await expect(page.locator(".login-btn")).toBeDisabled();
  await expect(user(page)).toBeDisabled();
  await expect(pass(page)).toBeDisabled();
  // after the failure the form is usable again
  await expect(page.locator(".login-err")).toBeVisible();
  await expect(page.locator(".login-btn")).toBeEnabled();
});

test("QA: language switch on the login page re-renders in place and persists", async ({ page }) => {
  await page.goto("/");
  await expect(page.locator(".login-title")).toHaveText("登录控制台");
  await page.locator(".login-foot .segmented button", { hasText: "EN" }).click();
  await expect(page.locator(".login-title")).toHaveText("Sign in to console");
  await expect(page.locator(".login-tag")).toHaveText("Browser automation console");
  expect(await page.evaluate(() => localStorage.getItem("runvm.lang"))).toBe("en");
  await page.locator(".login-foot .segmented button", { hasText: "中文" }).click();
  await expect(page.locator(".login-title")).toHaveText("登录控制台");
  expect(await page.evaluate(() => localStorage.getItem("runvm.lang"))).toBe("zh-CN");
});

test("QA: keyboard hints match the direction-A mockup wording", async ({ page }) => {
  await page.goto("/");
  const spans = page.locator(".login-hint > span");
  // mockup: 「按 <kbd>Enter</kbd> 提交」/「<kbd>Tab</kbd> 切换字段」 — the kbd sits
  // inside the sentence, the key name must not appear twice.
  await expect(spans.nth(0)).toHaveText("按 Enter 提交");
  await expect(spans.nth(0).locator(".kbd")).toHaveText("Enter");
  await expect(spans.nth(1)).toHaveText("Tab 切换字段");
  await expect(spans.nth(1).locator(".kbd")).toHaveText("Tab");
});

test("QA: direction-A layout metrics match the mockup (1280px)", async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await page.goto("/");
  const brand = page.locator(".login-brand");
  await expect(brand).toBeVisible();
  expect((await brand.boundingBox())!.width).toBe(440);
  const pad = await brand.evaluate((n) => getComputedStyle(n).padding);
  expect(pad).toBe("48px 40px");
  expect((await page.locator(".login-col").boundingBox())!.width).toBe(360);
  // mockup .login-btn{margin-top:20px}; DESIGN §7.1 间距 20px
  const btnMt = await page.locator(".login-btn").evaluate((n) => getComputedStyle(n).marginTop);
  expect(btnMt).toBe("20px");
  // brand ink panel, warm-white canvas, tagline muted
  const brandBg = await brand.evaluate((n) => getComputedStyle(n).backgroundColor);
  expect(brandBg).toBe("rgb(32, 29, 29)"); // --c-ink #201d1d
  const wrapBg = await page.locator(".login-wrap").evaluate((n) => getComputedStyle(n).backgroundColor);
  expect(wrapBg).toBe("rgb(253, 252, 252)"); // --c-canvas #fdfcfc
});

test("QA: no gradient and no shadow anywhere on the login page", async ({ page }) => {
  await page.goto("/");
  for (const sel of [".login-wrap", ".login-brand", ".login-form", ".login-col", ".login-field .input", ".login-btn"]) {
    const cs = await page.locator(sel).first().evaluate((n) => {
      const s = getComputedStyle(n);
      return { shadow: s.boxShadow, image: s.backgroundImage };
    });
    expect(cs.shadow, sel).toBe("none");
    expect(cs.image, sel).toBe("none");
  }
});

test("QA: tab order reaches every control and shows the 2px accent focus ring", async ({ page }) => {
  await page.goto("/");
  // login form renders after the async boot (status 401 -> render) — wait for it
  // before driving keyboard focus, otherwise the first Tab lands on <body>.
  await expect(page.locator(".login-col")).toBeVisible();
  const order: string[] = [];
  for (let i = 0; i < 5; i++) {
    await page.keyboard.press("Tab");
    order.push(await page.evaluate(() => {
      const a = document.activeElement as HTMLInputElement;
      if (!a) return "none";
      const key = a.tagName === "BUTTON" ? a.textContent : (a.autocomplete || a.type);
      return `${a.tagName}[${key}]`;
    }));
  }
  // user -> pass -> login button -> lang 中文 -> lang EN (hint/footer text is not focusable)
  expect(order[0]).toBe("INPUT[username]");
  expect(order[1]).toBe("INPUT[current-password]");
  expect(order[2]).toBe("BUTTON[登录]");
  expect(order[3]).toBe("BUTTON[中文]");
  expect(order[4]).toBe("BUTTON[EN]");
  // focus ring: 2px solid accent (DESIGN §11 / a11y requirement)
  const outline = await page.evaluate(() => {
    const s = getComputedStyle(document.activeElement as HTMLElement);
    return { w: s.outlineWidth, st: s.outlineStyle };
  });
  expect(outline.w).toBe("2px");
  expect(outline.st).toBe("solid");
});

test("QA: narrow viewport hides the brand column and the form still logs in", async ({ page }) => {
  await page.setViewportSize({ width: 500, height: 800 });
  await page.goto("/");
  await expect(page.locator(".login-brand")).toBeHidden();
  await expect(page.locator(".login-col")).toBeVisible();
  await user(page).fill(USER);
  await pass(page).fill(PASS);
  await pass(page).press("Enter");
  await expect(page.locator(".topbar")).toBeVisible({ timeout: 15000 });
});

test("QA: unauthenticated API and page leak no server readings", async ({ page, request }) => {
  // network layer: /api/status without a session is a bare 401
  const resp = await request.get("/api/status");
  expect(resp.status()).toBe(401);
  const body = await resp.text();
  expect(body).not.toMatch(/version|go1\.|backends|uptime|linux|amd64/i);
  // page layer: nothing server-derived is rendered before login
  await page.goto("/");
  await expect(page.locator("body")).not.toContainText(/version|go1\.|backends|uptime|linux\/amd64/i);
});

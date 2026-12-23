#!/usr/bin/env python3
"""TO browser smoke test for DO-726 (document preview + edit), Playwright.

Drives the real console UI end-to-end: login, tree navigation, preview of
docx/xlsx/pptx/pdf, docx edit + save through the UI, xlsx edit + save,
read-only affordances for pptx/pdf, and the resources/ download fallback.

Usage:
  RUNVM_BIN=./bin/runvm python3 scripts/e2e_document_browser_qa.py <fixture_dir>
"""
import json
import os
import subprocess
import sys
import tempfile
import time
import urllib.request

from playwright.sync_api import sync_playwright

BIN = os.environ.get("RUNVM_BIN", "./bin/runvm")
FIX = os.path.abspath(sys.argv[1] if len(sys.argv) > 1 else "/tmp/do726-fixtures")

PASS, FAILS = 0, []


def check2(name, ok, detail=""):
    global PASS
    if ok:
        PASS += 1
        print(f"[PASS] {name}" + (f" — {detail}" if detail else ""))
    else:
        FAILS.append(name)
        print(f"[FAIL] {name}" + (f" — {detail}" if detail else ""))


def free_port():
    import socket
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


def main():
    resdir = tempfile.mkdtemp(prefix="runvm-qa726ui-res-")
    datadir = tempfile.mkdtemp(prefix="runvm-qa726ui-data-")
    port = free_port()
    base = f"http://127.0.0.1:{port}"
    env = dict(os.environ, RUNVM_RESOURCES_DIR=resdir, RUNVM_DATA_DIR=datadir,
               RUNVM_CONSOLE_USER="admin", RUNVM_CONSOLE_PASSWORD="secret123",
               RUNVM_HTTP_ADDR=f"127.0.0.1:{port}", RUNVM_POLICY_DEFAULT="allow")
    proc = subprocess.Popen([BIN, "http"], env=env,
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        for _ in range(120):
            try:
                urllib.request.urlopen(base + "/healthz", timeout=1)
                break
            except Exception:
                time.sleep(0.25)
        else:
            raise RuntimeError("server did not come up")

        # upload fixtures via API (same as the API-level suite)
        req = urllib.request.Request(
            base + "/api/login",
            data=json.dumps({"username": "admin", "password": "secret123"}).encode(),
            headers={"Content-Type": "application/json"}, method="POST")
        cookie = urllib.request.urlopen(req).headers.get("Set-Cookie").split(";")[0]
        for name in ("a.docx", "b.xlsx", "c.pptx", "d.pdf"):
            data = open(os.path.join(FIX, name), "rb").read()
            boundary = "----qa726ui"
            body = (
                f"--{boundary}\r\nContent-Disposition: form-data; name=\"target\"\r\n\r\n{name}\r\n"
                f"--{boundary}\r\nContent-Disposition: form-data; name=\"file\"; filename=\"{name}\"\r\n"
                "Content-Type: application/octet-stream\r\n\r\n"
            ).encode() + data + f"\r\n--{boundary}--\r\n".encode()
            req = urllib.request.Request(base + "/api/upload", data=body, method="POST",
                                         headers={"Content-Type": f"multipart/form-data; boundary={boundary}",
                                                  "Cookie": cookie})
            urllib.request.urlopen(req)

        # plant an artifact docx under the read-only resources/ namespace
        artdir = os.path.join(datadir, "artifacts", "pdf", "qa")
        os.makedirs(artdir, exist_ok=True)
        with open(os.path.join(artdir, "report.docx"), "wb") as f:
            f.write(open(os.path.join(FIX, "a.docx"), "rb").read())

        with sync_playwright() as p:
            browser = p.chromium.launch(headless=True)
            ctx = browser.new_context(locale="en-US")
            page = ctx.new_page()
            console_errors = []
            page.on("console", lambda m: console_errors.append(m.text) if m.type == "error" else None)

            # ---- login ----
            page.goto(base + "/?lang=en")
            page.wait_for_load_state("networkidle")
            page.fill("input[autocomplete='username']", "admin")
            page.fill("input[type='password']", "secret123")
            page.click("button.login-btn")
            page.wait_for_load_state("networkidle")
            page.wait_for_timeout(1200)
            # the landing page is the Overview dashboard; the file manager
            # lives under /resources/files
            page.goto(base + "/resources/files")
            page.wait_for_load_state("networkidle")
            page.wait_for_selector(".tree-node", timeout=15000)
            check2("UI1 login + file tree renders", page.locator(".tree-node").count() > 0)

            def click_file(name):
                page.click(f".tree-node:has(.tree-name:text-is('{name}'))")
                page.wait_for_timeout(700)

            # ---- docx preview ----
            click_file("a.docx")
            page.wait_for_selector(".doc-preview", timeout=10000)
            html = page.inner_html(".doc-preview")
            check2("UI2 docx preview renders text", "QA 报告" in html and "表头A" in html)
            check2("UI3 docx edit button visible (writable)",
                   page.locator("button:has-text('Edit')").count() == 1)

            # ---- docx edit + save through the UI ----
            page.click("button:has-text('Edit')")
            page.wait_for_selector("textarea.files-editor", timeout=10000)
            ta = page.locator("textarea.files-editor")
            content = ta.input_value()
            ta.fill("UI编辑-" + content)
            page.click("button:has-text('Save')")
            page.wait_for_selector(".doc-preview", timeout=10000)
            html = page.inner_html(".doc-preview")
            check2("UI4 docx UI save persists", "UI编辑" in html)
            # reopen from server via API to confirm bytes changed server-side
            req = urllib.request.Request(base + "/api/document/read?name=a.docx",
                                         headers={"Cookie": cookie})
            paras = json.loads(urllib.request.urlopen(req).read()).get("paragraphs", [])
            check2("UI5 server sees UI edit", any(p.startswith("UI编辑-") for p in paras))

            # ---- xlsx preview (formula display) + edit ----
            click_file("b.xlsx")
            page.wait_for_selector(".doc-table", timeout=10000)
            html = page.inner_html(".doc-table")
            check2("UI6 xlsx preview table renders", "苹果" in html and "2.5" in html)
            check2("UI7 xlsx preview shows formula as =f", "=B2*C2" in html)
            page.click("button:has-text('Edit')")
            page.wait_for_selector(".sheet-grid", timeout=10000)
            cells = page.locator(".sheet-grid input.sheet-cell")
            n = cells.count()
            check2("UI8 xlsx edit grid renders", n >= 16, f"cells={n}")
            cells.nth(1).fill("42")  # B1
            page.click("button:has-text('Save')")
            page.wait_for_selector(".doc-table", timeout=10000)
            req = urllib.request.Request(base + "/api/document/read?name=b.xlsx",
                                         headers={"Cookie": cookie})
            grid = json.loads(urllib.request.urlopen(req).read()).get("grid", [])
            check2("UI9 xlsx UI save persists", grid[0][1] == "42", f"B1={grid[0][1]!r}")

            # ---- pptx read-only ----
            click_file("c.pptx")
            page.wait_for_selector("section.slide", timeout=10000)
            slides = page.locator("section.slide").count()
            check2("UI10 pptx preview slides render", slides == 3, f"slides={slides}")
            check2("UI11 pptx has no edit button",
                   page.locator("button:has-text('Edit')").count() == 0)
            check2("UI12 pptx keeps download",
                   page.locator("button:has-text('Download')").count() == 1)

            # ---- pdf read-only iframe ----
            click_file("d.pdf")
            page.wait_for_selector("iframe.pdf-frame", timeout=10000)
            check2("UI13 pdf renders in iframe", True)
            check2("UI14 pdf has no edit button",
                   page.locator("button:has-text('Edit')").count() == 0)

            # ---- resources/ namespace office doc: download fallback, no 400 ----
            page.goto(base + "/resources/files")
            page.wait_for_load_state("networkidle")
            page.wait_for_selector(".tree-node", timeout=15000)
            # navigate into resources/pdf/qa — tree dirs are clickable by name
            for d in ("resources", "pdf", "qa"):
                node = page.locator(f".tree-node:has(.tree-name:text-is('{d}'))").first
                if node.count() == 0:
                    break
                node.click()
                page.wait_for_timeout(500)
            rep = page.locator(".tree-node:has(.tree-name:text-is('report.docx'))")
            if rep.count() > 0:
                rep.first.click()
                page.wait_for_timeout(800)
                body_html = page.content()
                check2("UI15 resources/ docx: no preview error banner",
                       "Load failed" not in body_html and "error.load_failed" not in body_html)
                check2("UI16 resources/ docx: download fallback (no doc preview)",
                       page.locator(".doc-preview").count() == 0
                       and page.locator("button:has-text('Download')").count() >= 1)
            else:
                check2("UI15 resources/ docx listed in tree", False, "report.docx node not found")

            real_errors = [e for e in console_errors if "401" not in e]
            check2("UI17 no console errors during session (pre-login 401s ignored)",
                   len(real_errors) == 0, "; ".join(real_errors[:3]))
            page.screenshot(path="/tmp/do726-ui-final.png", full_page=False)
            browser.close()
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            proc.kill()

    print()
    if FAILS:
        print(f"FAILED: {len(FAILS)} check(s)")
        for f in FAILS:
            print(" -", f)
        return 1
    print(f"ALL UI CHECKS PASSED ({PASS})")
    return 0


if __name__ == "__main__":
    sys.exit(main())

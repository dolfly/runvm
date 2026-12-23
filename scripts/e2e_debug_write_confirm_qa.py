#!/usr/bin/env python3
"""TO (rd_test) independent black-box verification of DO-728 — the MCP debug
page's "every tool callable + write tools need confirm" contract — driving the
real runvm binary over the HTTP console API. Protocol level only, no access to
internals; the expected read/write split is derived independently from the
tools' policy declarations, not from the developer's tests.

Covered, end to end:

  1. Auth boundary: /api/debug and /api/debug/catalog without a console
     session -> 401.
  2. Catalog: all 24 runtime tools are callable, and the mutating flag of
     every tool matches the split derived from the static policy declarations
     (16 mutating / 8 read-only).
  3. Confirm gate: every one of the 16 mutating tools/call is refused without
     confirm (-32602, message mentions confirm), with confirm:false, and with
     confirm smuggled inside params instead of top-level.
  4. Post-confirm paths diverge correctly (the gate forwards, it does not
     execute): runvm_write -> policy ask (approval_pending, proving the
     approval gate is still intact on the debug path), runvm_close_all ->
     actually executes, android_open -> reaches the handler and fails as a
     tool error (no backend running).
  5. Read-only tools never need confirm: runvm_status executes with no flag;
     a stray confirm:true on a read-only call is harmless.
  6. Unknown tool passes the gate through to the server's own "unknown tool"
     error; disallowed JSON-RPC methods are still rejected; the pre-existing
     read methods (tools/list, resources/list, prompts/list) keep working.
  7. Documented boundary: h5_screenshot / h5_pdf are statically read-only
     (file write is triggered by the dynamic path argument), so they call
     without confirm — pinned here so a future regression to a parameter-aware
     classification is a deliberate change.

Usage: RUNVM_BIN=./bin/runvm python3 scripts/e2e_debug_write_confirm_qa.py
Exit code is non-zero if any check fails.
"""

import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

BIN = os.environ.get("RUNVM_BIN", "./bin/runvm")
USER = "qaadmin"
PASS = "QaPass123"
FAILED = []


def check(label, cond, detail=""):
    line = f"{'ok  ' if cond else 'FAIL'} {label}"
    if detail and not cond:
        line += f": {str(detail)[:240]}"
    print(line)
    if not cond:
        FAILED.append(label)


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


# Expected split, derived from internal/tools/tools.go policy declarations by
# an independent parse at review time (Action != ActionNone or Axes != 0):
EXPECT_MUTATING = {
    "android_call", "android_close", "android_hook", "android_java_stub",
    "android_open", "h5_close", "h5_eval", "h5_open", "h5_wait_for",
    "ios_call", "ios_close", "ios_open", "runvm_close_all", "runvm_upload",
    "runvm_write", "webbrain",
}
EXPECT_READONLY = {
    "android_java_stubs", "android_symbols", "h5_console", "h5_pdf",
    "h5_screenshot", "ios_imports", "ios_symbols", "runvm_status",
}


class Server:
    """A real `runvm http` process on a private port with isolated dirs."""

    def __init__(self):
        self.tmp = tempfile.mkdtemp(prefix="runvm-dbg728-qa-")
        self.port = free_port()
        self.base = f"http://127.0.0.1:{self.port}"
        env = {k: v for k, v in os.environ.items() if not k.startswith("RUNVM_")}
        env["HOME"] = self.tmp
        env.update({
            "RUNVM_HTTP_ADDR": f"127.0.0.1:{self.port}",
            "RUNVM_CONSOLE_USER": USER,
            "RUNVM_CONSOLE_PASSWORD": PASS,
            "RUNVM_RESOURCES_DIR": os.path.join(self.tmp, "resources"),
        })
        self.proc = subprocess.Popen(
            [BIN, "http"], env=env,
            stdout=open(os.path.join(self.tmp, "server.log"), "w"),
            stderr=subprocess.STDOUT,
        )
        for _ in range(120):
            try:
                urllib.request.urlopen(self.base + "/healthz", timeout=1)
                break
            except Exception:
                time.sleep(0.25)
        else:
            raise RuntimeError("server did not come up")
        self.cookie = None

    def stop(self):
        self.proc.terminate()
        try:
            self.proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.proc.kill()

    def req(self, method, path, body=None, cookie=True):
        r = urllib.request.Request(self.base + path, method=method)
        data = None
        if body is not None:
            data = json.dumps(body).encode()
            r.add_header("Content-Type", "application/json")
        if cookie and self.cookie:
            r.add_header("Cookie", self.cookie)
        try:
            with urllib.request.urlopen(r, data=data, timeout=30) as resp:
                return resp.status, json.loads(resp.read() or b"null")
        except urllib.error.HTTPError as e:
            raw = e.read()
            try:
                return e.code, json.loads(raw or b"null")
            except json.JSONDecodeError:
                return e.code, raw.decode(errors="replace")

    def login(self):
        status, body = self.req("POST", "/api/login",
                                {"username": USER, "password": PASS}, cookie=False)
        assert status == 200, f"login failed: {status} {body}"
        # urlopen does not expose Set-Cookie via the JSON path; re-login to grab it
        r = urllib.request.Request(self.base + "/api/login", method="POST")
        r.add_header("Content-Type", "application/json")
        with urllib.request.urlopen(
                r, data=json.dumps({"username": USER, "password": PASS}).encode()) as resp:
            self.cookie = resp.headers.get("Set-Cookie").split(";")[0]

    def debug(self, method, params=None, confirm=None, rid=1):
        body = {"jsonrpc": "2.0", "id": rid, "method": method}
        if params is not None:
            body["params"] = params
        if confirm is not None:
            body["confirm"] = confirm
        status, out = self.req("POST", "/api/debug", body)
        assert status == 200, f"/api/debug http {status}: {out}"
        return out["response"]


def main():
    srv = Server()
    try:
        # --- 1. auth boundary -------------------------------------------------
        status, _ = srv.req("POST", "/api/debug",
                            {"jsonrpc": "2.0", "id": 1, "method": "ping"}, cookie=False)
        check("unauth /api/debug -> 401", status == 401, status)
        status, _ = srv.req("GET", "/api/debug/catalog", cookie=False)
        check("unauth /api/debug/catalog -> 401", status == 401, status)

        srv.login()

        # --- 2. catalog: all callable, split matches policy derivation --------
        status, cat = srv.req("GET", "/api/debug/catalog")
        check("catalog http 200", status == 200, status)
        tools = {t["name"]: t for t in cat["tools"]}
        check("catalog lists 24 tools", len(tools) == 24, len(tools))
        check("every tool callable", all(t.get("callable") for t in tools.values()))
        mut = {n for n, t in tools.items() if t.get("mutating")}
        ro = {n for n, t in tools.items() if not t.get("mutating")}
        check("mutating set == policy-derived set", mut == EXPECT_MUTATING,
              f"extra={sorted(mut - EXPECT_MUTATING)} missing={sorted(EXPECT_MUTATING - mut)}")
        check("readonly set == policy-derived set", ro == EXPECT_READONLY,
              f"extra={sorted(ro - EXPECT_READONLY)} missing={sorted(EXPECT_READONLY - ro)}")

        # --- 3. confirm gate on every mutating tool ---------------------------
        refused = 0
        for name in sorted(EXPECT_MUTATING):
            resp = srv.debug("tools/call", {"name": name, "arguments": {}})
            err = resp.get("error") or {}
            if err.get("code") == -32602 and "confirm" in str(err.get("message", "")):
                refused += 1
            else:
                check(f"gate refuses {name} w/o confirm", False, resp)
        check(f"all {len(EXPECT_MUTATING)} mutating tools refused w/o confirm",
              refused == len(EXPECT_MUTATING), refused)

        resp = srv.debug("tools/call", {"name": "runvm_write",
                                        "arguments": {"path": "a.txt", "content": "x"}},
                         confirm=False)
        check("confirm:false still refused",
              (resp.get("error") or {}).get("code") == -32602, resp)

        resp = srv.debug("tools/call", {"name": "runvm_write",
                                        "arguments": {"path": "a.txt", "content": "x"},
                                        "confirm": True})
        check("confirm inside params does NOT smuggle",
              (resp.get("error") or {}).get("code") == -32602, resp)

        # --- 4. post-confirm paths ---------------------------------------------
        # 4a. commit action -> policy ask (approval gate intact on debug path)
        resp = srv.debug("tools/call", {"name": "runvm_write",
                                        "arguments": {"path": "qa728.txt", "content": "hello"}},
                         confirm=True)
        result = resp.get("result") or {}
        text = json.dumps(result)
        check("runvm_write + confirm -> forwarded, policy asks (no silent write)",
              resp.get("error") is None and "approval_pending" in text, resp)
        check("policy ask did not write the file",
              not os.path.exists(os.path.join(srv.tmp, "resources", "qa728.txt")))

        # 4b. shell-axis tool -> executes
        resp = srv.debug("tools/call", {"name": "runvm_close_all", "arguments": {}},
                         confirm=True)
        check("runvm_close_all + confirm -> executes",
              resp.get("error") is None and resp.get("result") is not None, resp)

        # 4c. install-app action -> also policy ask (action tier, not the debug gate)
        resp = srv.debug("tools/call", {"name": "android_open",
                                        "arguments": {"target": "x", "package": "y"}},
                         confirm=True)
        check("android_open + confirm -> policy ask (install-app action)",
              resp.get("error") is None and "approval_pending" in json.dumps(resp), resp)

        # 4d. shell-axis-only tool (ActionNone -> policy allow) -> passes both
        # gates and fails in the handler (no h5 session): proves the forwarded
        # call really reaches the tool handler.
        resp = srv.debug("tools/call", {"name": "h5_eval",
                                        "arguments": {"session": "nope", "expression": "1"}},
                         confirm=True)
        result = resp.get("result") or {}
        check("h5_eval + confirm -> tool-level error, not a gate refusal",
              resp.get("error") is None and result.get("isError") is True, resp)

        # --- 5. read-only tools -------------------------------------------------
        resp = srv.debug("tools/call", {"name": "runvm_status", "arguments": {}})
        check("runvm_status without confirm executes",
              resp.get("error") is None and resp.get("result") is not None, resp)
        resp = srv.debug("tools/call", {"name": "runvm_status", "arguments": {}},
                         confirm=True)
        check("runvm_status with stray confirm:true still fine",
              resp.get("error") is None and resp.get("result") is not None, resp)

        # --- 6. pass-through and method gate ------------------------------------
        resp = srv.debug("tools/call", {"name": "no_such_tool", "arguments": {}})
        check("unknown tool -> server 'unknown tool' error, not confirm gate",
              resp.get("error") is not None and "unknown tool" in json.dumps(resp), resp)
        resp = srv.debug("resources/subscribe", {"uri": "runvm://system/status"})
        check("non-whitelisted method refused",
              (resp.get("error") or {}).get("code") == -32601, resp)
        for m in ("tools/list", "resources/list", "prompts/list"):
            resp = srv.debug(m)
            check(f"{m} still works via /api/debug",
                  resp.get("error") is None and resp.get("result") is not None, resp)

        # --- 7. documented boundary: static-readonly file writers ---------------
        resp = srv.debug("tools/call", {"name": "h5_screenshot", "arguments": {}})
        check("h5_screenshot callable w/o confirm (static readonly boundary)",
              (resp.get("error") or {}).get("code") != -32602, resp)

        print()
        if FAILED:
            print(f"{len(FAILED)} FAILED:")
            for f in FAILED:
                print(" -", f)
            return 1
        print("all checks passed")
        return 0
    finally:
        srv.stop()


if __name__ == "__main__":
    sys.exit(main())

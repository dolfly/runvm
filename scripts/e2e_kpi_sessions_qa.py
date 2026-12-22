#!/usr/bin/env python3
"""TO (rd_test) independent black-box verification of DO-717: overview KPI
counters + sessions page backend surface.

Drives the real runvm binary over stdio MCP and the HTTP console/MCP API —
protocol level only, no access to internals. Written independently of the
implementation PR's own unit tests. Covered:

  A. Fresh-process counters start at zero and the read paths agree:
       runvm://system/monitor ≡ runvm_status "monitor" section, and the
       confirmed legacy alias mechanism (runvm://status) still resolves
       while the never-released flat form runvm://monitor stays unknown
       (the confirmed DO-716 consolidation spec aliases only
       status/tools/files/screenshot/pdf).
  B. tools/call success counting: each successful call increments
     total_calls by exactly one across every read path.
  C. Counter boundaries: a failed tools/call, and every non-tools/call
     method (tools/list, resources/list, resources/read, prompts/list,
     an unknown method), leave total_calls untouched.
  D. Session counting with a real h5 session: h5_open increments
     total_sessions and active_sessions; h5_screenshot / h5_close count as
     calls; a clean close is NOT a reclaim (reclaimed stays 0) and
     total_sessions is cumulative (does not drop on close).
  E. Idle reclaim feeds the 4th KPI: with RUNVM_IDLE_TIMEOUT=2s an
     untouched h5 session is reclaimed within seconds; reclaimed becomes 1,
     active drops to 0, and total_sessions stays cumulative.
  F. Console HTTP surface: /api/status exposes the same monitor document;
     the /mcp transport shares the same call observer (an HTTP tools/call
     increments the same counter); /sessions serves the SPA shell (deep
     link); /api/status values stay numeric.

Usage: RUNVM_BIN=./bin/runvm python3 scripts/e2e_kpi_sessions_qa.py
Exit code is non-zero if any check fails.
"""

import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

BIN = os.environ.get("RUNVM_BIN", "./bin/runvm")
FAILED = []

# Same repo e2e pattern: relax the approval gate for the test child only.
os.environ.setdefault("RUNVM_POLICY_DEFAULT", "allow")

PAGE = os.path.join(os.path.dirname(__file__), "..", "examples", "h5", "page.html")
PAGE = os.path.abspath(PAGE)


def check(label, cond, detail=""):
    line = f"{'ok  ' if cond else 'FAIL'} {label}"
    if detail:
        line += f": {str(detail)[:200]}"
    print(line)
    if not cond:
        FAILED.append(label)


def base_env(tmp, extra=None):
    env = {k: v for k, v in os.environ.items() if not k.startswith("RUNVM_")}
    env["HOME"] = tmp
    env["RUNVM_RESOURCES_DIR"] = os.path.join(tmp, "resources")
    env["RUNVM_DATA_DIR"] = os.path.join(tmp, "data")
    env["RUNVM_POLICY_DEFAULT"] = "allow"
    if extra:
        env.update(extra)
    return env


class Stdio:
    def __init__(self, env):
        self.p = subprocess.Popen(
            [BIN], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL, text=True, bufsize=1, env=env,
        )
        self.id = 0
        self.request("initialize", {
            "protocolVersion": "2024-11-05",
            "capabilities": {},
            "clientInfo": {"name": "qa-kpi", "version": "0"},
        })

    def request(self, method, params=None):
        self.id += 1
        rid = self.id
        msg = {"jsonrpc": "2.0", "id": rid, "method": method}
        if params is not None:
            msg["params"] = params
        self.p.stdin.write(json.dumps(msg) + "\n")
        self.p.stdin.flush()
        while True:
            line = self.p.stdout.readline()
            if not line:
                raise SystemExit("server closed stdout")
            reply = json.loads(line)
            if reply.get("id") == rid:
                return reply

    def call(self, tool, **args):
        reply = self.request("tools/call", {"name": tool, "arguments": args})
        result = reply.get("result", {})
        if result.get("isError"):
            raise SystemExit(f"{tool} failed: {result}")
        return result["content"][0]["text"]

    def read_resource(self, uri):
        reply = self.request("resources/read", {"uri": uri})
        if "error" in reply:
            return None, reply["error"]
        contents = reply.get("result", {}).get("contents", [])
        return (contents[0] if contents else {}), None

    def monitor(self):
        """The runvm://system/monitor document as a dict."""
        content, err = self.read_resource("runvm://system/monitor")
        if err:
            raise SystemExit(f"system/monitor unreadable: {err}")
        return json.loads(content["text"])

    def status_monitor(self):
        """The monitor section of runvm_status."""
        return json.loads(self.call("runvm_status"))["monitor"]

    def close(self):
        try:
            self.p.stdin.close()
            self.p.wait(timeout=15)
        except Exception:
            self.p.kill()


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


def http_json(port, path, method="GET", body=None, cookie=None):
    url = f"http://127.0.0.1:{port}{path}"
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method)
    if body is not None:
        req.add_header("Content-Type", "application/json")
    if cookie:
        req.add_header("Cookie", cookie)
    with urllib.request.urlopen(req, timeout=20) as resp:
        set_cookie = resp.headers.get("Set-Cookie", "")
        return resp.status, json.loads(resp.read() or b"{}"), set_cookie


def mcp_http(port, method, params=None, rid=1):
    """One JSON-RPC call over the /mcp Streamable HTTP transport (no token —
    loopback test server)."""
    url = f"http://127.0.0.1:{port}/mcp"
    body = {"jsonrpc": "2.0", "id": rid, "method": method}
    if params is not None:
        body["params"] = params
    req = urllib.request.Request(url, data=json.dumps(body).encode(), method="POST")
    req.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(req, timeout=60) as resp:
        return json.loads(resp.read() or b"{}")


def part_a_fresh(c):
    print("== A. fresh counters at zero, three read paths agree ==")
    mon = c.monitor()
    check("A1 system/monitor counters all zero on a fresh process",
          mon.get("active_sessions") == 0 and mon.get("total_sessions") == 0
          and mon.get("total_calls") == 0 and mon.get("reclaimed") == 0, mon)
    alias, err = c.read_resource("runvm://status")
    check("A2 confirmed legacy alias runvm://status still resolves",
          err is None and alias.get("text"), err or "empty")
    _, err = c.read_resource("runvm://monitor")
    check("A2 never-released flat runvm://monitor stays unknown (confirmed spec)",
          err is not None, "unexpectedly readable")
    st = c.status_monitor()
    check("A3 runvm_status monitor section identical to system/monitor", st == mon, st)


def part_b_success_count(c):
    print("== B. successful tools/call increments total_calls ==")
    # NOTE: every status_monitor() probe is itself a tools/call and moves the
    # counter, so expectations are tracked explicitly and the counter is read
    # back only via resources/read (which must not count).
    before = c.monitor()["total_calls"]
    c.call("runvm_status")                                  # +1
    m1 = c.monitor()
    check("B1 one success -> total_calls +1",
          m1["total_calls"] == before + 1, m1)
    # A runvm_status result embeds the monitor snapshot taken when the call
    # started (the observer increments after the handler returns), so the
    # embedded value trails the canonical resource by exactly this call.
    st = c.status_monitor()                                # +1 (the probe itself)
    check("B1 status monitor is the at-call-start snapshot (trails by its own call)",
          st["total_calls"] == before + 1, st)
    check("B1 canonical resource reflects the probe immediately after",
          c.monitor()["total_calls"] == before + 2, c.monitor())
    c.call("runvm_status")                                  # +1
    check("B2 exact cumulative count after the probes",
          c.monitor()["total_calls"] == before + 3, c.monitor())


def part_c_boundaries(c):
    print("== C. counter boundaries: failures and non-tools/call do not count ==")
    before = c.monitor()["total_calls"]
    # A failing tools/call (unknown session) must not count.
    reply = c.request("tools/call", {"name": "h5_close", "arguments": {"session": "no-such-session"}})
    check("C0 failing call is reported as an error result",
          reply.get("result", {}).get("isError") is True, reply.get("result", {}))
    check("C1 failed tools/call leaves total_calls unchanged",
          c.monitor()["total_calls"] == before, c.monitor())
    # Non-tools/call methods must not count.
    c.request("tools/list")
    c.request("resources/list")
    c.read_resource("runvm://system/status")
    c.request("prompts/list")
    reply = c.request("no/such.method")
    check("C2 unknown method is a JSON-RPC error", "error" in reply, reply)
    check("C3 non-tools/call methods leave total_calls unchanged",
          c.monitor()["total_calls"] == before, c.monitor())


def part_d_session_counting(c):
    print("== D. real h5 session: total_sessions/active, close is not reclaim ==")
    m0 = c.monitor()
    opened = json.loads(c.call("h5_open", target=PAGE, visible=True))
    sid = opened["session"]
    m1 = c.monitor()
    check("D1 h5_open -> total_sessions +1, active_sessions +1",
          m1["total_sessions"] == m0["total_sessions"] + 1
          and m1["active_sessions"] == m0["active_sessions"] + 1, m1)
    calls_before = c.monitor()["total_calls"]
    c.call("h5_screenshot", session=sid)
    check("D2 h5_screenshot success counts as one call",
          c.monitor()["total_calls"] == calls_before + 1, c.monitor())
    calls_before = c.monitor()["total_calls"]
    c.call("h5_close", session=sid)
    m2 = c.monitor()
    check("D3 h5_close success counts; active drops back",
          m2["total_calls"] == calls_before + 1
          and m2["active_sessions"] == m0["active_sessions"], m2)
    check("D3 a clean close is NOT a reclaim (reclaimed unchanged)",
          m2["reclaimed"] == m0["reclaimed"], m2)
    check("D4 total_sessions is cumulative (unchanged by close)",
          m2["total_sessions"] == m1["total_sessions"], m2)


def part_e_idle_reclaim(tmp):
    print("== E. idle reclaim feeds the 4th KPI (累计回收) ==")
    env = base_env(tmp, {"RUNVM_IDLE_TIMEOUT": "2s"})
    c = Stdio(env)
    try:
        opened = json.loads(c.call("h5_open", target=PAGE, visible=True))
        sid = opened["session"]
        deadline = time.time() + 30
        mon = {}
        while time.time() < deadline:
            mon = c.monitor()  # resources/read — must not itself count as a call
            if mon.get("reclaimed", 0) >= 1:
                break
            time.sleep(1)
        check("E1 untouched h5 session reclaimed within idle window",
              mon.get("reclaimed") == 1 and mon.get("active_sessions") == 0, mon)
        check("E2 total_sessions stays cumulative after reclaim",
              mon.get("total_sessions") == 1, mon)
        content, err = c.read_resource("runvm://system/sessions")
        sessions = json.loads(content["text"]) if err is None else {}
        reclaimed = sessions.get("reclaimed", [])
        check("E3 system/sessions shows the reclaim record (backend/session/reason)",
              len(reclaimed) == 1
              and reclaimed[0].get("backend") == "h5"
              and reclaimed[0].get("session") == sid
              and reclaimed[0].get("reason") == "idle", reclaimed)
    finally:
        c.close()


def part_f_console(tmp):
    print("== F. console HTTP: /api/status monitor, shared observer, /sessions shell ==")
    env = base_env(tmp, {
        "RUNVM_CONSOLE_USER": "admin",
        "RUNVM_CONSOLE_PASSWORD": "qa-pass-123",
    })
    port = free_port()
    proc = subprocess.Popen(
        [BIN, "http", "-addr", f"127.0.0.1:{port}"],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, env=env, text=True,
    )
    try:
        for _ in range(60):
            try:
                with urllib.request.urlopen(f"http://127.0.0.1:{port}/healthz", timeout=2) as r:
                    if r.status == 200:
                        break
            except Exception:
                time.sleep(0.25)
        else:
            check("F0 console http up", False, "healthz never answered")
            return
        status, _, set_cookie = http_json(port, "/api/login", "POST",
                                          {"username": "admin", "password": "qa-pass-123"})
        cookie = set_cookie.split(";")[0]
        check("F0 console login", status == 200 and cookie, status)

        status, body, _ = http_json(port, "/api/status", cookie=cookie)
        mon = body.get("monitor", {})
        check("F1 /api/status exposes monitor with 4 numeric counters",
              status == 200
              and all(isinstance(mon.get(k), int) for k in
                      ("active_sessions", "total_sessions", "total_calls", "reclaimed")),
              mon)

        # The /mcp transport must share the same call observer: an HTTP
        # tools/call increments the same counter the overview shows.
        calls_before = mon.get("total_calls")
        reply = mcp_http(port, "tools/call", {"name": "runvm_status", "arguments": {}})
        ok_call = not reply.get("result", {}).get("isError") and "result" in reply
        status, body, _ = http_json(port, "/api/status", cookie=cookie)
        check("F2 /mcp tools/call success increments the shared counter",
              ok_call and body["monitor"]["total_calls"] == calls_before + 1,
              body.get("monitor"))
        # Failed call over HTTP must not count either.
        reply = mcp_http(port, "tools/call", {"name": "h5_close",
                                              "arguments": {"session": "nope"}}, rid=2)
        status, body, _ = http_json(port, "/api/status", cookie=cookie)
        check("F2 /mcp failed call does not increment",
              body["monitor"]["total_calls"] == calls_before + 1, body.get("monitor"))
        # Console page loads (/api/status GETs) are not tools/call either.
        check("F2 console status polls do not inflate total_calls",
              body["monitor"]["total_calls"] == calls_before + 1, body.get("monitor"))

        # Session counting works on the HTTP transport too.
        ts_before = body["monitor"]["total_sessions"]
        reply = mcp_http(port, "tools/call", {"name": "h5_open",
                                              "arguments": {"target": PAGE, "visible": True}}, rid=3)
        text = reply.get("result", {}).get("content", [{}])[0].get("text", "")
        opened = json.loads(text) if text else {}
        status, body, _ = http_json(port, "/api/status", cookie=cookie)
        check("F3 h5_open over /mcp increments total_sessions + active_sessions",
              bool(opened.get("session"))
              and body["monitor"]["total_sessions"] == ts_before + 1
              and body["monitor"]["active_sessions"] == 1, body.get("monitor"))
        if opened.get("session"):
            mcp_http(port, "tools/call", {"name": "h5_close",
                                          "arguments": {"session": opened["session"]}}, rid=4)

        # The /sessions deep link serves the SPA shell, not a Go 404.
        req = urllib.request.Request(f"http://127.0.0.1:{port}/sessions")
        req.add_header("Cookie", cookie)
        with urllib.request.urlopen(req, timeout=10) as resp:
            html = resp.read().decode("utf-8", "replace")
            check("F4 GET /sessions serves the SPA shell (200, html)",
                  resp.status == 200 and "<div id=\"app\">" in html or "id=\"app\"" in html,
                  f"status={resp.status}")
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except Exception:
            proc.kill()


if __name__ == "__main__":
    if not os.path.exists(PAGE):
        print(f"example page missing: {PAGE}")
        sys.exit(2)
    tmp = tempfile.mkdtemp(prefix="runvm-kpi-qa-")
    try:
        env = base_env(tmp)
        c = Stdio(env)
        part_a_fresh(c)
        part_b_success_count(c)
        part_c_boundaries(c)
        part_d_session_counting(c)
        c.close()
        part_e_idle_reclaim(tmp)
        part_f_console(tmp)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    print()
    if FAILED:
        print(f"{len(FAILED)} check(s) FAILED:")
        for f in FAILED:
            print(" -", f)
        sys.exit(1)
    print("all checks passed")

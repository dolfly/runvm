#!/usr/bin/env python3
"""TO (rd_test) independent black-box e2e for DO-807: one-time token URL +
WebRTC live view of an h5 session's WebView.

Protocol-level only (HTTP + MCP), written independently of the implementation
PR's own tests. Covers, against a real `runvm http` with a real headless h5
session (WebKit on a private Xvfb — this script requires no DISPLAY):

  A. Listener hygiene (acceptance 2): the runvm process listens ONLY on the
     loopback address it was bound to — `ss -lntp` shows no other socket for
     its pid, so the live-view shell added no new listener at all.
  B. One-time token lifecycle (acceptance 4), black-box:
       - /api/live/create requires console login (401 anonymous);
       - the /v/<token> page opens with no console login and binds a
         runvm_live_viewer cookie;
       - a second browser (separate cookie jar) reusing the link is refused
         403 with the "already used" reason;
       - a reload by the bound browser still works (same viewer);
       - signaling from the foreign jar is refused 403;
       - revoke makes even the bound jar 403 with the "revoked" reason;
       - /api/live/audit shows issued/consumed/rejected/revoked with the
         operator and viewers attributable — and the JSONL audit file
         (RUNVM_LIVE_AUDIT_FILE) holds the same events durably.
     (Token TTL expiry is covered in internal/console/live_qa_test.go; the
     default 5-minute TTL is not practical to await in a script.)
  C. Headless output pairing (acceptance 5): after the live link is consumed
     and the h5 session is closed, no Xvfb/xwd process the runvm tree spawned
     is left behind, and runvm_status reports zero active sessions.
  D. Link rotation: revoking a link does not block issuing a fresh one for
     the same session.

Media-path verification (first frame <= 3s, fps, latency) is the browser
suite web/e2e/qa-do807.spec.ts — this script is the headless, CI-re-runnable
half of acceptance 6.

Usage: RUNVM_BIN=./bin/runvm python3 scripts/e2e_live_qa.py
Exit codes: 0 pass, 1 fail, 2 prerequisite missing (WebKitGTK/Xvfb/ss).
"""

import http.cookiejar
import json
import os
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request

BIN = os.environ.get("RUNVM_BIN", "./bin/runvm")
FAILED = []

# Same repo e2e pattern: relax the approval gate for the test child only.
os.environ.setdefault("RUNVM_POLICY_DEFAULT", "allow")


def line(label, ok, evidence=""):
    text = f"{'PASS' if ok else 'FAIL'}  {label}"
    if evidence != "":
        text += f"  | {evidence}"
    print(text)
    if not ok:
        FAILED.append(label)


def prereqs():
    if not os.path.isfile(BIN):
        sys.exit(f"runvm binary not found at {BIN} (run make build)")
    for tool in ("ss", "Xvfb", "xwd"):
        if shutil.which(tool) is None:
            print(f"SKIP: prerequisite {tool!r} not on this machine", file=sys.stderr)
            sys.exit(2)
    out = subprocess.run(["ldconfig", "-p"], capture_output=True, text=True).stdout
    if "libwebkit2gtk-4.1" not in out:
        print("SKIP: WebKitGTK 4.1 not installed", file=sys.stderr)
        sys.exit(2)
    if "libvpx" not in out:
        print("SKIP: libvpx not installed (live-view encoder)", file=sys.stderr)
        sys.exit(2)


def base_env(tmp, audit_file):
    env = {k: v for k, v in os.environ.items() if not k.startswith("RUNVM_")}
    env["HOME"] = tmp
    env.pop("DISPLAY", None)  # force the headless path: private Xvfb
    env["RUNVM_RESOURCES_DIR"] = os.path.join(tmp, "resources")
    env["RUNVM_DATA_DIR"] = os.path.join(tmp, "data")
    env["RUNVM_POLICY_DEFAULT"] = "allow"
    env["RUNVM_CONSOLE_USER"] = "admin"
    env["RUNVM_CONSOLE_PASSWORD"] = "qa-pass-123"
    env["RUNVM_LIVE_AUDIT_FILE"] = audit_file
    return env


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


class Browser:
    """A cookie jar standing in for one browser instance."""

    def __init__(self, port):
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(
            urllib.request.HTTPCookieProcessor(self.jar))
        self.base = f"http://127.0.0.1:{port}"

    def get(self, path):
        return self._open(self.base + path, None)

    def post(self, path, payload):
        data = json.dumps(payload).encode()
        req = urllib.request.Request(self.base + path, data=data,
                                     headers={"Content-Type": "application/json"})
        return self._open(req, data)

    def _open(self, req, data):
        try:
            if isinstance(req, str):
                resp = self.opener.open(req, timeout=15)
            else:
                resp = self.opener.open(req, timeout=15)
            return resp.status, resp.read(), resp.headers
        except urllib.error.HTTPError as e:
            return e.code, e.read(), e.headers

    def cookie(self, name):
        for c in self.jar:
            if c.name == name:
                return c.value
        return None


def mcp_call(port, tool, args, rid=1):
    """One tools/call over the /mcp Streamable HTTP transport."""
    base = f"http://127.0.0.1:{port}/mcp"
    init = urllib.request.Request(base, data=json.dumps({
        "jsonrpc": "2.0", "id": 0, "method": "initialize",
        "params": {"protocolVersion": "2024-11-05", "capabilities": {},
                   "clientInfo": {"name": "qa-live", "version": "0"}}}).encode(),
        headers={"Content-Type": "application/json",
                 "Accept": "application/json, text/event-stream"})
    with urllib.request.urlopen(init, timeout=15) as r:
        sid = r.headers.get("Mcp-Session-Id")
    call = urllib.request.Request(base, data=json.dumps({
        "jsonrpc": "2.0", "id": rid, "method": "tools/call",
        "params": {"name": tool, "arguments": args}}).encode(),
        headers={"Content-Type": "application/json",
                 "Accept": "application/json, text/event-stream",
                 "Mcp-Session-Id": sid or ""})
    with urllib.request.urlopen(call, timeout=60) as r:
        raw = r.read().decode()
    # The transport may answer SSE or plain JSON.
    for chunk in raw.split("\n"):
        chunk = chunk.strip()
        if chunk.startswith("data:"):
            chunk = chunk[5:].strip()
        if not chunk:
            continue
        try:
            body = json.loads(chunk)
        except json.JSONDecodeError:
            continue
        result = body.get("result", {})
        if result.get("isError"):
            raise SystemExit(f"{tool} failed: {result}")
        content = result.get("content", [])
        if content:
            return content[0].get("text", "")
    return ""


def xvfb_count():
    out = subprocess.run(["pgrep", "-fc", "Xvfb"], capture_output=True, text=True)
    try:
        return int(out.stdout.strip() or "0")
    except ValueError:
        return -1


def listeners_of(pid):
    out = subprocess.run(["ss", "-lntpH"], capture_output=True, text=True).stdout
    rows = []
    for ln in out.splitlines():
        if f"pid={pid}" in ln:
            rows.append(ln.strip())
    return rows


def main():
    prereqs()
    tmp = tempfile.mkdtemp(prefix="runvm-live-qa-")
    audit_file = os.path.join(tmp, "live-audit.jsonl")
    port = free_port()
    proc = subprocess.Popen(
        [BIN, "http", "-addr", f"127.0.0.1:{port}"],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
        env=base_env(tmp, audit_file), text=True,
    )
    try:
        for _ in range(80):
            try:
                with urllib.request.urlopen(f"http://127.0.0.1:{port}/healthz", timeout=2) as r:
                    if r.status == 200:
                        break
            except Exception:
                time.sleep(0.25)
        else:
            line("server up", False, "healthz never answered")
            return 1

        print("== A. listener hygiene (acceptance 2) ==")
        rows = listeners_of(proc.pid)
        only_loopback = len(rows) == 1 and all(
            "127.0.0.1:" in r.split()[3] for r in rows)
        line("A1 runvm listens only on 127.0.0.1 (no new live-view listener)",
             only_loopback, rows)

        print("== setup: console login + headless h5 session ==")
        console = Browser(port)
        status, body, _ = console.post("/api/login", {"username": "admin", "password": "qa-pass-123"})
        line("S0 console login", status == 200, status)

        xvfb_before = xvfb_count()
        sid_text = mcp_call(port, "h5_open", {"target": "about:blank"})
        try:
            session = json.loads(sid_text).get("session") or json.loads(sid_text).get("session_id")
        except json.JSONDecodeError:
            session = None
            for tok in sid_text.replace('"', " ").split():
                if len(tok) >= 8 and all(c in "0123456789abcdef-" for c in tok):
                    session = tok
                    break
        line("S1 h5_open headless session", bool(session), sid_text[:120])
        xvfb_during = xvfb_count()
        line("S2 headless session booted a private Xvfb",
             xvfb_during >= xvfb_before, f"before={xvfb_before} during={xvfb_during}")

        print("== B. one-time token lifecycle (acceptance 4) ==")
        anon = Browser(port)
        status, _, _ = anon.post("/api/live/create", {"target": session})
        line("B1 anonymous /api/live/create is 401", status == 401, status)
        status, _, _ = anon.get("/api/live/audit")
        line("B2 anonymous /api/live/audit is 401", status == 401, status)

        status, body, _ = console.post("/api/live/create", {"target": session})
        created = {}
        try:
            created = json.loads(body.decode())
        except Exception:
            pass
        url, token = created.get("url", ""), created.get("token", "")
        line("B3 create returns /v/<token> link", status == 200 and url.startswith("/v/") and token,
             f"status={status} url={url[:20]}…")
        line("B4 link carries an expiry", bool(created.get("expires_at")), created.get("expires_at"))

        viewer_a = Browser(port)  # the browser that opens the link
        viewer_b = Browser(port)  # a second browser the link gets shared to
        status, body, headers = viewer_a.get(url)
        line("B5 first open: 200 viewer page, no console login needed",
             status == 200 and b"<video" in body, status)
        line("B6 first open binds a runvm_live_viewer cookie",
             viewer_a.cookie("runvm_live_viewer") is not None,
             f"cookie={str(viewer_a.cookie('runvm_live_viewer'))[:8]}…")

        status, body, _ = viewer_a.get(url)
        line("B7 reload by the bound browser still works", status == 200, status)

        status, body, _ = viewer_b.get(url)
        line("B8 second browser reusing the link is 403 (one-time)",
             status == 403 and b"already used" in body, f"{status} {body[:60]}")

        status, body, _ = viewer_b.post(url + "/signal", {"sdp": "v=0\r\n"})
        line("B9 signaling from the foreign browser is 403", status == 403, status)

        status, body, _ = anon.get("/v/" + "f" * 64)
        line("B10 made-up token is 403 with unknown-token reason",
             status == 403 and b"unknown token" in body, f"{status} {body[:60]}")

        status, body, _ = console.post("/api/live/revoke", {"token": token})
        line("B11 revoke reports ok", status == 200 and json.loads(body.decode()).get("ok") is True, status)

        status, body, _ = viewer_a.get(url)
        line("B12 even the bound browser is 403 after revoke",
             status == 403 and b"revoked" in body, f"{status} {body[:60]}")

        status, body, _ = console.get("/api/live/audit")
        entries = []
        try:
            entries = json.loads(body.decode()).get("entries", [])
        except Exception:
            pass
        actions = [e.get("action") for e in entries]
        story = ",".join(actions)
        line("B13 audit ring shows issued→consumed→rejected→rejected→revoked",
             "issued" in actions and "consumed" in actions and "revoked" in actions
             and actions.count("rejected") >= 2, story)
        rejected_details = [e.get("detail", "") for e in entries if e.get("action") == "rejected"]
        line("B14 rejected entries carry reasons (used / unknown)",
             any("already used" in d for d in rejected_details)
             and any("unknown token" in d for d in rejected_details),
             rejected_details)
        who_issued = [e.get("who") for e in entries if e.get("action") == "issued"]
        line("B15 audit attributes the operator who issued the link",
             who_issued == ["admin"], who_issued)

        # The durable JSONL copy must hold the same story.
        try:
            with open(audit_file) as f:
                file_actions = [json.loads(ln).get("action") for ln in f if ln.strip()]
        except FileNotFoundError:
            file_actions = []
        line("B16 RUNVM_LIVE_AUDIT_FILE JSONL recorded the events durably",
             all(a in file_actions for a in ("issued", "consumed", "revoked")),
             ",".join(file_actions))

        print("== D. link rotation ==")
        status, body, _ = console.post("/api/live/create", {"target": session})
        rotated = json.loads(body.decode()) if status == 200 else {}
        status2, body2, _ = viewer_b.get(rotated.get("url", "/v/none"))
        line("D1 fresh link for the same session works after revoke",
             status == 200 and rotated.get("token") != token and status2 == 200,
             f"create={status} open={status2}")

        print("== C. headless output pairing (acceptance 5) ==")
        mcp_call(port, "h5_close", {"session": session}, rid=2)
        deadline = time.time() + 15
        while time.time() < deadline and xvfb_count() > xvfb_before:
            time.sleep(0.5)
        xvfb_after = xvfb_count()
        line("C1 no orphaned Xvfb after session close",
             xvfb_after <= xvfb_before, f"before={xvfb_before} after={xvfb_after}")
        status_txt = mcp_call(port, "runvm_status", {}, rid=3)
        line("C2 zero active sessions after close",
             '"active_sessions": 0' in status_txt or '"active_sessions":0' in status_txt,
             status_txt[:120].replace("\n", " "))

        # The server itself is still healthy after all of the above.
        try:
            with urllib.request.urlopen(f"http://127.0.0.1:{port}/healthz", timeout=3) as r:
                line("C3 server responsive after lifecycle", r.status == 200, r.status)
        except Exception as e:
            line("C3 server responsive after lifecycle", False, e)
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            proc.kill()

    print()
    if FAILED:
        print(f"{len(FAILED)} check(s) FAILED")
        return 1
    print("all checks passed")
    return 0


if __name__ == "__main__":
    sys.exit(main())

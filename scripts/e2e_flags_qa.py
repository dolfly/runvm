#!/usr/bin/env python3
"""TO (rd_test) independent black-box verification of DO-719
runvm://system/flags dynamic runtime flags, driving the real runvm binary
over the HTTP console API and streamable-HTTP MCP. Protocol level only — no
access to internals.

Covered, end to end:

  1. Auth boundary: GET/PUT /api/flags without a console session -> 401.
  2. Catalog: every documented flag is listed with name/value/type/
     mutability/persistent (+startup for runtime flags); the runtime /
     restart / locked classification matches docs/flags.md exactly.
  3. Secret hygiene: console.password and mcp.token report only
     "(set)"/"(unset)"; the configured plaintext password appears nowhere in
     the flags document.
  4. Immediate effect: PUT limits.max_sessions / limits.idle_timeout lands in
     GET /api/status and in resources/read runvm://system/flags without a
     restart (the "改后立即生效" acceptance point).
  5. Write boundary: restart-required flags, locked policy gates and
     credentials, and unknown names are all refused with 400; illegal values
     (negative / wrong JSON type / bad duration) are refused and leak nothing
     into the live value.
  6. Reset: writing the startup value back is reflected immediately.
  7. Alias parity: resources/read runvm://flags answers exactly like the
     pre-DO-719 main (unknown uri — docs/resource-namespace.md's alias table
     never listed flags, and the URI did not exist before this epic).

Usage: RUNVM_BIN=./bin/runvm python3 scripts/e2e_flags_qa.py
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
        line += f": {str(detail)[:200]}"
    print(line)
    if not cond:
        FAILED.append(label)


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


class Server:
    """A real `runvm http` process on a private port with isolated dirs."""

    def __init__(self):
        self.tmp = tempfile.mkdtemp(prefix="runvm-flags-qa-")
        self.port = free_port()
        self.base = f"http://127.0.0.1:{self.port}"
        env = {k: v for k, v in os.environ.items() if not k.startswith("RUNVM_")}
        env["HOME"] = self.tmp
        env.update({
            "RUNVM_HTTP_ADDR": f"127.0.0.1:{self.port}",
            "RUNVM_CONSOLE_USER": USER,
            "RUNVM_CONSOLE_PASSWORD": PASS,
            "RUNVM_MAX_SESSIONS": "8",
            "RUNVM_IDLE_TIMEOUT": "30m",
            "RUNVM_RESOURCES_DIR": os.path.join(self.tmp, "resources"),
            "RUNVM_DATA_DIR": os.path.join(self.tmp, "data"),
        })
        self.proc = subprocess.Popen(
            [BIN, "http"], env=env,
            stdout=open(os.path.join(self.tmp, "server.log"), "w"),
            stderr=subprocess.STDOUT)
        for _ in range(120):
            try:
                urllib.request.urlopen(self.base + "/healthz", timeout=1)
                return
            except Exception:
                time.sleep(0.25)
        raise RuntimeError("runvm http did not come up; see " + os.path.join(self.tmp, "server.log"))

    def stop(self):
        self.proc.terminate()
        try:
            self.proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.proc.kill()

    def req(self, method, path, body=None, cookie=None):
        data = json.dumps(body).encode() if body is not None else None
        r = urllib.request.Request(self.base + path, method=method, data=data)
        if data is not None:
            r.add_header("Content-Type", "application/json")
        if cookie:
            r.add_header("Cookie", cookie)
        try:
            resp = urllib.request.urlopen(r)
            return resp.status, json.loads(resp.read() or b"{}")
        except urllib.error.HTTPError as e:
            try:
                return e.code, json.loads(e.read() or b"{}")
            except Exception:
                return e.code, {}

    def login(self):
        r = urllib.request.Request(
            self.base + "/api/login", method="POST",
            data=json.dumps({"username": USER, "password": PASS}).encode(),
            headers={"Content-Type": "application/json"})
        resp = urllib.request.urlopen(r)
        return resp.status, resp.headers.get("Set-Cookie").split(";")[0]

    def mcp(self, payload, sid=None):
        h = {"Content-Type": "application/json",
             "Accept": "application/json, text/event-stream"}
        if sid:
            h["Mcp-Session-Id"] = sid
        r = urllib.request.Request(
            self.base + "/mcp", method="POST",
            data=json.dumps(payload).encode(), headers=h)
        resp = urllib.request.urlopen(r)
        body = resp.read().decode()
        data = None
        for line in body.splitlines():
            if line.startswith("data:"):
                data = json.loads(line[5:])
        if data is None:
            data = json.loads(body)
        return resp.headers.get("Mcp-Session-Id"), data


def main():
    srv = Server()
    try:
        # 1. Auth boundary.
        st, _ = srv.req("GET", "/api/flags")
        check("unauth GET /api/flags -> 401", st == 401, st)
        st, _ = srv.req("PUT", "/api/flags", {"name": "limits.max_sessions", "value": 3})
        check("unauth PUT /api/flags -> 401", st == 401, st)

        st, cookie = srv.login()
        check("console login 200", st == 200, st)

        # 2. Catalog completeness + classification (docs/flags.md §3).
        st, doc = srv.req("GET", "/api/flags", cookie=cookie)
        flags = {f["name"]: f for f in doc.get("flags", [])}
        check("GET /api/flags 200 + nonempty", st == 200 and len(flags) > 0, st)
        expected = {
            "limits.max_sessions", "limits.idle_timeout",
            "resources.max_size", "resources.dir", "data.dir", "policy.env",
            "policy.default", "policy.allow_shell", "policy.allow_upload",
            "policy.allow_credentials",
            "console.username", "console.password", "mcp.token",
        }
        check("flag catalog complete", expected <= set(flags), expected - set(flags))
        for n in ("limits.max_sessions", "limits.idle_timeout"):
            check(f"{n} mutability=runtime", flags.get(n, {}).get("mutability") == "runtime", flags.get(n))
        for n in ("resources.max_size", "resources.dir", "data.dir", "policy.env"):
            check(f"{n} mutability=restart", flags.get(n, {}).get("mutability") == "restart", flags.get(n))
        for n in ("policy.default", "policy.allow_shell", "policy.allow_upload",
                  "policy.allow_credentials", "console.username", "console.password", "mcp.token"):
            check(f"{n} mutability=locked", flags.get(n, {}).get("mutability") == "locked", flags.get(n))
        check("every flag annotated (type/persistent/description)",
              all("type" in f and "persistent" in f and "description" in f for f in flags.values()))

        # 3. Secret hygiene.
        check("password value masked", flags["console.password"]["value"] in ("(set)", "(unset)"),
              flags["console.password"]["value"])
        check("no plaintext password anywhere", PASS not in json.dumps(doc))
        check("startup recorded (max_sessions=8)", flags["limits.max_sessions"].get("startup") == 8,
              flags["limits.max_sessions"].get("startup"))
        check("initial value max_sessions=8", flags["limits.max_sessions"]["value"] == 8,
              flags["limits.max_sessions"]["value"])

        # 4. Immediate effect through the console API and the MCP resource.
        st, out = srv.req("PUT", "/api/flags", {"name": "limits.max_sessions", "value": 3}, cookie)
        check("PUT max_sessions=3 -> 200", st == 200 and out.get("ok"), (st, out))
        check("PUT returns updated flag value=3", out.get("flag", {}).get("value") == 3, out.get("flag"))
        _, stt = srv.req("GET", "/api/status", cookie=cookie)
        check("status reflects max_sessions=3 immediately",
              stt.get("limits", {}).get("max_sessions") == 3, stt.get("limits"))

        st, out = srv.req("PUT", "/api/flags", {"name": "limits.idle_timeout", "value": "45m"}, cookie)
        check("PUT idle_timeout=45m -> 200", st == 200, (st, out))
        _, stt = srv.req("GET", "/api/status", cookie=cookie)
        check("status reflects idle_timeout=45m0s immediately",
              stt.get("limits", {}).get("idle_timeout") == "45m0s", stt.get("limits"))

        sid, _ = srv.mcp({"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": {
            "protocolVersion": "2025-03-26", "capabilities": {},
            "clientInfo": {"name": "flags-qa", "version": "0"}}})
        _, res = srv.mcp({"jsonrpc": "2.0", "id": 1, "method": "resources/read",
                          "params": {"uri": "runvm://system/flags"}}, sid)
        fdoc = json.loads(res["result"]["contents"][0]["text"])
        ff = {f["name"]: f for f in fdoc["flags"]}
        check("MCP runvm://system/flags reflects max_sessions=3",
              ff["limits.max_sessions"]["value"] == 3, ff["limits.max_sessions"])
        check("MCP flags carry mutability/type/persistent annotations",
              all("mutability" in f and "type" in f and "persistent" in f for f in fdoc["flags"]))

        _, res = srv.mcp({"jsonrpc": "2.0", "id": 2, "method": "resources/list", "params": {}}, sid)
        uris = [r["uri"] for r in res["result"]["resources"]]
        check("resources/list contains runvm://system/flags", "runvm://system/flags" in uris, uris)

        # 7. Alias parity with pre-DO-719 main (documented alias table has no flags entry).
        _, res = srv.mcp({"jsonrpc": "2.0", "id": 3, "method": "resources/read",
                          "params": {"uri": "runvm://flags"}}, sid)
        check("runvm://flags alias parity with main (unknown uri)", "error" in res, res)

        # 5. Write boundary: nothing but runtime flags can be written.
        for name in ("resources.max_size", "resources.dir", "data.dir", "policy.env"):
            st, out = srv.req("PUT", "/api/flags", {"name": name, "value": "x"}, cookie)
            check(f"PUT restart flag {name} -> 400", st == 400, (st, out))
        for name in ("policy.default", "policy.allow_shell", "policy.allow_upload",
                     "policy.allow_credentials", "console.username", "console.password", "mcp.token"):
            st, out = srv.req("PUT", "/api/flags", {"name": name, "value": "x"}, cookie)
            check(f"PUT locked flag {name} -> 400", st == 400, (st, out))
        st, _ = srv.req("PUT", "/api/flags", {"name": "no.such.flag", "value": 1}, cookie)
        check("PUT unknown flag -> 400", st == 400, st)

        for val in (-1, "3", 1.5, True):
            st, _ = srv.req("PUT", "/api/flags", {"name": "limits.max_sessions", "value": val}, cookie)
            check(f"PUT max_sessions={val!r} -> 400", st == 400, st)
        for val in ("nonsense", "-5m", 10):
            st, _ = srv.req("PUT", "/api/flags", {"name": "limits.idle_timeout", "value": val}, cookie)
            check(f"PUT idle_timeout={val!r} -> 400", st == 400, st)
        _, stt = srv.req("GET", "/api/status", cookie=cookie)
        check("rejected writes leaked nothing (still 3 / 45m0s)",
              stt["limits"]["max_sessions"] == 3 and stt["limits"]["idle_timeout"] == "45m0s",
              stt["limits"])

        # 6. Reset to startup (the console's 复位 sends the startup value back).
        st, _ = srv.req("PUT", "/api/flags", {"name": "limits.max_sessions", "value": 8}, cookie)
        _, stt = srv.req("GET", "/api/status", cookie=cookie)
        check("reset max_sessions to startup 8 reflected",
              st == 200 and stt["limits"]["max_sessions"] == 8, (st, stt["limits"]))
        st, _ = srv.req("PUT", "/api/flags", {"name": "limits.idle_timeout", "value": "30m"}, cookie)
        _, stt = srv.req("GET", "/api/status", cookie=cookie)
        check("reset idle_timeout to startup 30m reflected",
              st == 200 and stt["limits"]["idle_timeout"] == "30m0s", (st, stt["limits"]))
    finally:
        srv.stop()

    print(f"\n== {len(FAILED) and 'FAILED' or 'all passed'} "
          f"({len(FAILED)} failures) ==")
    return 1 if FAILED else 0


if __name__ == "__main__":
    sys.exit(main())

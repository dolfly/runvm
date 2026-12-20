#!/usr/bin/env python3
"""TO (rd_test) independent black-box verification of the DO-495 approval and
capability gate, driving the real runvm binary over stdio and HTTP MCP.

Covered, end to end (no access to internals — protocol level only):

  A. stdio, env defaults only (no RUNVM_POLICY_FILE):
     1. runvm_status exposes the policy section with the conservative default
        (ask) and the axis switches (shell/upload on, credentials off).
     2. A dangerous-action call (runvm_write) returns approval_pending and the
        action does NOT happen (no file written).
     3. Re-sending the identical call with _policy.approval_id lets it run
        exactly once (file appears); a replay of the same id is denied.
     4. Re-sending with changed parameters is judged stale and the action does
        not happen.
     5. h5_close (the tool class that broke the repo e2e) is gated by default.
  B. HTTP transport with a bearer token and a policy file (grant path):
     6. The token-derived agent id gets a deterministic identity, so a grant
        scoped agent x env x site x action lets that one call run with no ask.
     7. The grant does not leak to another site, and a rule-level deny stands.
     8. The grant does not leak to another action category (change_setting
        still asks).

Usage: RUNVM_BIN=./bin/runvm python3 scripts/e2e_policy_qa.py
Exit code is non-zero if any check fails.
"""

import hashlib
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

BIN = os.environ.get("RUNVM_BIN", "./bin/runvm")
FAILED = []


def check(label, cond, detail=""):
    line = f"{'ok  ' if cond else 'FAIL'} {label}"
    if detail:
        line += f": {str(detail)[:160]}"
    print(line)
    if not cond:
        FAILED.append(label)


def base_env(tmp, extra=None):
    env = {k: v for k, v in os.environ.items() if not k.startswith("RUNVM_")}
    env["HOME"] = tmp
    env["RUNVM_RESOURCES_DIR"] = os.path.join(tmp, "resources")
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
            if reply.get("method") == "notifications/progress":
                continue
            if reply.get("id") == rid:
                return reply

    def call(self, name, approval_id=None, **args):
        params = {"name": name, "arguments": args}
        if approval_id:
            params["_policy"] = {"approval_id": approval_id}
        resp = self.request("tools/call", params)
        result = resp.get("result") or {}
        content = result.get("content") or []
        text = content[0].get("text", "") if content else ""
        try:
            body = json.loads(text)
        except Exception:
            body = {"_raw": text}
        body["_isError"] = bool(result.get("isError"))
        return body

    def close(self):
        self.p.kill()


def stored_file(tmp, name):
    # The resource store lays files at its root (runvm://files/<name> maps to
    # $RUNVM_RESOURCES_DIR/<name>).
    return os.path.join(tmp, "resources", name)


def part_a(tmp):
    print("== A: stdio, env defaults ==")
    c = Stdio(base_env(tmp))
    try:
        c.request("initialize", {"protocolVersion": "2025-06-18"})

        st = c.call("runvm_status")
        pol = st.get("policy") or {}
        check("A1 status policy section", pol.get("enabled") is True
              and pol.get("default") == "ask"
              and (pol.get("axes") or {}).get("shell") is True
              and (pol.get("axes") or {}).get("upload") is True
              and (pol.get("axes") or {}).get("credentials") is False,
              json.dumps(pol)[:160])

        ask1 = c.call("runvm_write", target="qa_a1.txt", content="hello")
        check("A2 dangerous call asks by default",
              ask1.get("approval_pending") is True and bool(ask1.get("approval_id")),
              json.dumps(ask1)[:160])
        time.sleep(0.2)
        check("A2 action did not happen before approval",
              not os.path.exists(stored_file(tmp, "qa_a1.txt")))

        ok = c.call("runvm_write", approval_id=ask1.get("approval_id"),
                    target="qa_a1.txt", content="hello")
        check("A3 approved re-send runs", not ok.get("_isError")
              and not ok.get("approval_pending"), json.dumps(ok)[:160])
        time.sleep(0.2)
        written = os.path.exists(stored_file(tmp, "qa_a1.txt"))
        check("A3 approved action happened", written)

        replay = c.call("runvm_write", approval_id=ask1.get("approval_id"),
                        target="qa_a1.txt", content="hello")
        check("A3 replay of consumed id denied",
              replay.get("denied") is True, json.dumps(replay)[:160])

        ask2 = c.call("runvm_write", target="qa_a2.txt", content="one")
        stale = c.call("runvm_write", approval_id=ask2.get("approval_id"),
                       target="qa_a2.txt", content="two")
        check("A4 changed params judged stale",
              stale.get("stale") is True and stale.get("_isError"),
              json.dumps(stale)[:160])
        time.sleep(0.2)
        check("A4 stale action did not happen",
              not os.path.exists(stored_file(tmp, "qa_a2.txt")))

        closed = c.call("h5_close", session="qa-nope")
        check("A5 h5_close gated by default ask",
              closed.get("approval_pending") is True, json.dumps(closed)[:160])

        hook = c.call("android_hook", session="qa-nope", symbol="fib", returns=1)
        check("A5 android_hook (change_setting) gated",
              hook.get("approval_pending") is True, json.dumps(hook)[:160])
    finally:
        c.close()


class Http:
    def __init__(self, addr, token):
        self.url = f"http://{addr}/mcp"
        self.token = token
        self.id = 0

    def request(self, method, params=None):
        self.id += 1
        msg = {"jsonrpc": "2.0", "id": self.id, "method": method}
        if params is not None:
            msg["params"] = params
        req = urllib.request.Request(
            self.url, data=json.dumps(msg).encode(),
            headers={"Content-Type": "application/json",
                     "Authorization": f"Bearer {self.token}"})
        with urllib.request.urlopen(req, timeout=10) as r:
            return json.loads(r.read())

    def call(self, name, approval_id=None, **args):
        params = {"name": name, "arguments": args}
        if approval_id:
            params["_policy"] = {"approval_id": approval_id}
        resp = self.request("tools/call", params)
        result = resp.get("result") or {}
        content = result.get("content") or []
        text = content[0].get("text", "") if content else ""
        try:
            body = json.loads(text)
        except Exception:
            body = {"_raw": text}
        body["_isError"] = bool(result.get("isError"))
        return body


def wait_port(addr, proc, timeout=15):
    host, port = addr.rsplit(":", 1)
    deadline = time.time() + timeout
    while time.time() < deadline:
        if proc.poll() is not None:
            raise SystemExit(f"http server exited early: {proc.returncode}")
        try:
            with socket.create_connection((host, int(port)), timeout=1):
                return
        except OSError:
            time.sleep(0.2)
    raise SystemExit("http server did not open its port in time")


def part_b(tmp):
    print("== B: http + token, policy file with grant ==")
    token = "qa-token-do495"
    agent = "http:" + hashlib.sha256(token.encode()).hexdigest()[:12]
    policy_path = os.path.join(tmp, "policy.yaml")
    with open(policy_path, "w") as f:
        f.write(
            "default: ask\n"
            "rules:\n"
            "  - action: commit\n"
            '    site: "qa_denied.txt"\n'
            "    decision: deny\n"
            "grants:\n"
            f'  - agent: "{agent}"\n'
            '    env: "default"\n'
            '    site: "qa_granted.txt"\n'
            "    action: commit\n"
        )
    addr = "127.0.0.1:18965"
    env = base_env(tmp, {"RUNVM_POLICY_FILE": policy_path,
                         "RUNVM_CONSOLE_PASSWORD": "qa"})
    proc = subprocess.Popen([BIN, "http", "--addr", addr, "--token", token],
                            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, env=env)
    try:
        wait_port(addr, proc)
        c = Http(addr, token)
        c.request("initialize", {"protocolVersion": "2025-06-18"})

        g = c.call("runvm_write", target="qa_granted.txt", content="g")
        check("B6 grant-scoped call runs without ask",
              not g.get("_isError") and not g.get("approval_pending"),
              json.dumps(g)[:160])
        time.sleep(0.2)
        check("B6 granted action happened",
              os.path.exists(stored_file(tmp, "qa_granted.txt")))

        d = c.call("runvm_write", target="qa_denied.txt", content="d")
        check("B7 rule-level deny stands next to grant",
              d.get("denied") is True, json.dumps(d)[:160])

        o = c.call("runvm_write", target="qa_other.txt", content="o")
        check("B7 grant does not leak to another site",
              o.get("approval_pending") is True, json.dumps(o)[:160])

        h = c.call("android_hook", session="qa-nope", symbol="fib", returns=1)
        check("B8 grant does not leak to another action category",
              h.get("approval_pending") is True, json.dumps(h)[:160])
    finally:
        proc.kill()


def main():
    tmp = tempfile.mkdtemp(prefix="runvm-policy-qa-")
    part_a(tmp)
    part_b(tmp)
    if FAILED:
        print(f"\nfailures ({len(FAILED)}):")
        for f in FAILED:
            print(" -", f)
        sys.exit(1)
    print("\nall policy gate black-box checks passed")


if __name__ == "__main__":
    main()

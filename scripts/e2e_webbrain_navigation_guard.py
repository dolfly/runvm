#!/usr/bin/env python3
"""End-to-end check for the DO-498 structural-guard navigation fix.

Drives a live runvm binary (real WebKitGTK under Xvfb) through the exact
regression scenario from DO-493's post-deploy review: a full-page navigation
wipes the injected page globals, and the FIRST control action after that
navigation must still be refused by the structural guard instead of slipping
through on a nil fingerprint sample.

Scenario (two structurally different local pages, written to a temp dir):
  1. h5_open page A (webbrain=True)
  2. webbrain action=tree              -> records the guard baseline (page A)
  3. h5_eval location.href = page B    -> full navigation wipes page globals
  4. assert typeof __webbrainFingerprint == "undefined"   (globals really gone)
  5. webbrain click by selector (no ref_id)               -> MUST be refused
  6. the same click again                                 -> still refused
  7. webbrain batch with a click step                     -> refused too
  8. re-read tree on page B, then the same click          -> MUST be allowed
     (positive control: the guard refuses stale baselines, not everything)

Usage:
    make build
    python3 scripts/e2e_webbrain_navigation_guard.py
"""

import json
import os
import select
import subprocess
import sys
import tempfile
import time

BIN = os.environ.get("RUNVM_BIN", "./bin/runvm")

# DO-495: these suites drive the core tool surface, not the approval gate, so
# they spawn runvm with a permissive policy. Production keeps the conservative
# default (ask); this only loosens the test harness's own subprocess, and an
# explicit value from the caller's environment still wins.
os.environ.setdefault("RUNVM_POLICY_DEFAULT", "allow")
os.environ.setdefault("RUNVM_POLICY_ALLOW_CREDENTIALS", "true")
FAILED = []

PAGE_A = """<!doctype html>
<html><head><meta charset="utf-8"><title>Page A</title></head>
<body>
  <h1>Page A</h1>
  <a id="signup" class="btn" href="#">Sign up link</a>
  <button class="btn" id="join">Join</button>
  <input id="user" type="text" placeholder="user">
</body></html>
"""

PAGE_B = """<!doctype html>
<html><head><meta charset="utf-8"><title>Page B</title></head>
<body>
  <div id="nav"><span id="x">x</span></div>
  <button id="go" onclick="document.body.dataset.clicked='yes'">Go B</button>
</body></html>
"""


def fail(msg):
    FAILED.append(msg)
    print("FAIL", msg)


def check(label, ok, extra=""):
    print(f"{'ok  ' if ok else 'FAIL'} {label}" + (f" {extra}" if extra else ""))
    if not ok:
        FAILED.append(label)


class Client:
    def __init__(self):
        self.p = subprocess.Popen(
            [BIN], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL, text=True, bufsize=1,
        )
        self.id = 0

    def send(self, method, params=None):
        self.id += 1
        msg = {"jsonrpc": "2.0", "id": self.id, "method": method}
        if params is not None:
            msg["params"] = params
        self.p.stdin.write(json.dumps(msg) + "\n")
        self.p.stdin.flush()
        return self.id

    def readline(self, timeout=120):
        r, _, _ = select.select([self.p.stdout], [], [], timeout)
        if not r:
            raise SystemExit("timeout waiting for server reply")
        line = self.p.stdout.readline()
        if not line:
            raise SystemExit("server closed stdout")
        return json.loads(line)

    def recv(self):
        return self.readline()

    def call(self, name, **args):
        """One tools/call; returns the reply (skipping progress notifications)."""
        self.id += 1
        rid = self.id
        msg = {"jsonrpc": "2.0", "id": rid, "method": "tools/call",
               "params": {"name": name, "arguments": args}}
        self.p.stdin.write(json.dumps(msg) + "\n")
        self.p.stdin.flush()
        while True:
            reply = self.readline()
            if reply.get("method") == "notifications/progress":
                continue
            if reply.get("id") == rid:
                return reply

    def close(self):
        try:
            self.p.stdin.close()
            self.p.wait(timeout=15)
        except Exception:
            self.p.kill()


def content_text(resp):
    r = resp.get("result") or {}
    content = r.get("content") or []
    if content:
        return content[0].get("text", "")
    return json.dumps(resp)


def is_error(resp):
    r = resp.get("result") or {}
    return bool(r.get("isError"))


def result_json(resp):
    return json.loads(content_text(resp))


def eval_json(c, session, js):
    resp = c.call("h5_eval", session=session, js=js)
    outer = result_json(resp)
    return json.loads(outer["result"])


def refused(resp):
    """A structural-guard refusal: tool error carrying the ref_stale family."""
    return is_error(resp) and "ref_stale" in content_text(resp)


def main():
    tmp = tempfile.mkdtemp(prefix="runvm-do498-")
    page_a_path = os.path.join(tmp, "pageA.html")
    with open(page_a_path, "w") as f:
        f.write(PAGE_A)
    with open(os.path.join(tmp, "pageB.html"), "w") as f:
        f.write(PAGE_B)
    page_b_url = "file://" + os.path.join(tmp, "pageB.html")

    c = Client()
    c.send("initialize", {"protocolVersion": "2025-06-18"})
    c.recv()
    try:
        opened = c.call("h5_open", target=page_a_path, webbrain=True)
        session = result_json(opened)["session"]
        print("session:", session)

        # 1. Perception read on page A records the guard baseline.
        tree = c.call("webbrain", session=session, action="tree")
        check("tree on page A succeeds", not is_error(tree))

        # 2. Full-page navigation to page B wipes the injected globals.
        c.call("h5_eval", session=session,
               js=f"location.href = {json.dumps(page_b_url)}")
        deadline = time.time() + 15
        landed = False
        while time.time() < deadline:
            try:
                if eval_json(c, session,
                             "location.pathname.endsWith('pageB.html')"
                             " && document.readyState === 'complete'"):
                    landed = True
                    break
            except Exception:
                pass
            time.sleep(0.3)
        check("navigated to page B", landed)

        fp_type = eval_json(c, session, "typeof window.__webbrainFingerprint")
        check("globals wiped after navigation (fingerprint undefined)",
              fp_type == "undefined", f"got {fp_type!r}")

        # 3. DO-498 core: the FIRST post-navigation control action, addressed
        #    by selector with no ref_id, must be refused with the ref_stale
        #    family error (pre-fix it was dispatched onto the wrong screen).
        first = c.call("webbrain", session=session, action="click",
                       selector="button#go")
        check("first post-navigation action refused (ref_stale)",
              refused(first), content_text(first)[:120])

        # 4. The second action is refused as well: a refusal must not refresh
        #    the stale baseline.
        second = c.call("webbrain", session=session, action="click",
                        selector="button#go")
        check("second post-navigation action still refused", refused(second),
              content_text(second)[:120])

        # 5. The batch path guards control steps the same way.
        batch = c.call("webbrain", session=session, action="batch",
                       steps=[{"action": "click", "selector": "button#go"}],
                       stop_on_error=True)
        check("batch with control step refused while baseline stale",
              refused(batch), content_text(batch)[:120])

        # 6. Positive control: re-reading the tree on page B records a fresh
        #    baseline, so the same click is allowed and actually lands.
        tree_b = c.call("webbrain", session=session, action="tree")
        check("tree on page B succeeds", not is_error(tree_b))
        click_b = c.call("webbrain", session=session, action="click",
                         selector="button#go")
        check("click after re-read allowed", not is_error(click_b),
              content_text(click_b)[:120])
        time.sleep(0.5)
        clicked = eval_json(c, session,
                            "document.body.dataset.clicked === 'yes'")
        check("click after re-read actually landed on page B", clicked)
    finally:
        c.close()

    if FAILED:
        print(f"\n{len(FAILED)} check(s) failed")
        sys.exit(1)
    print("\nall webbrain navigation-guard checks passed")


if __name__ == "__main__":
    main()

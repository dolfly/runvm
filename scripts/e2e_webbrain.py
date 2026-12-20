#!/usr/bin/env python3
"""End-to-end check for webbrain batch (DO-361) against a live runvm binary.

Usage:
    make build
    python3 scripts/e2e_webbrain.py

Unlike scripts/e2e.py this needs no golem fixture: the WebBrain content scripts
ship in this repo, so it runs with RUNVM_ASSETS pointed at the repository
assets (or unset, from the repo root). It boots real WebKitGTK under Xvfb.

The one-eval claim is pinned three ways, not by feel:
  * one tools/call returns every step's result (the client sees a single reply);
  * a page-side counter shows __webbrainRun was invoked exactly once per step
    (plus the snapshot reads), i.e. all steps were dispatched through the
    in-page driver during the single call;
  * the Go driver builds one async IIFE and issues one s.Eval — see
    internal/h5/webbrain.go (WebbrainBatch/webbrainBatchJS).
"""

import json
import os
import subprocess
import sys

BIN = os.environ.get("RUNVM_BIN", "./bin/runvm")

# DO-495: these suites drive the core tool surface, not the approval gate, so
# they spawn runvm with a permissive policy. Production keeps the conservative
# default (ask); this only loosens the test harness's own subprocess, and an
# explicit value from the caller's environment still wins.
os.environ.setdefault("RUNVM_POLICY_DEFAULT", "allow")
os.environ.setdefault("RUNVM_POLICY_ALLOW_CREDENTIALS", "true")
FAILED = []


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

    def recv(self):
        line = self.p.stdout.readline()
        if not line:
            raise SystemExit("server closed stdout")
        return json.loads(line)

    def call(self, name, **args):
        """One tools/call; returns the reply (skipping progress notifications)."""
        self.id += 1
        rid = self.id
        msg = {"jsonrpc": "2.0", "id": rid, "method": "tools/call",
               "params": {"name": name, "arguments": args}}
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

    def close(self):
        self.p.stdin.close()
        self.p.wait(timeout=15)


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
    """Parse the JSON-encoded tool result (the webbrain batch envelope)."""
    return json.loads(content_text(resp))


def eval_json(c, session, js):
    """Evaluate js and parse webframe's formatted result (strings quoted,
    objects/arrays as JSON) into a Python value."""
    resp = c.call("h5_eval", session=session, js=js)
    outer = result_json(resp)
    return json.loads(outer["result"])


def eval_reset(c, session):
    c.call("h5_eval", session=session, js="""
      (function () {
        var field = document.getElementById("field");
        var out = document.getElementById("out");
        field.value = "";
        out.textContent = "";
        delete out.dataset.focused;
        delete out.dataset.marked;
        delete out.dataset.entered;
        window.__wbMarks = [];
        return true;
      })()
    """)


def dom_state(c, session):
    return eval_json(c, session, """
      ({
        focused: document.getElementById("out").dataset.focused || "",
        marked: document.getElementById("out").dataset.marked || "",
        entered: document.getElementById("out").dataset.entered || "",
        value: document.getElementById("field").value
      })
    """)


FOUR_STEPS = [
    {"action": "click", "text": "focus"},
    {"action": "type", "text": "hello"},
    {"action": "click", "text": "mark"},
    {"action": "press", "key": "Enter"},
]


def main():
    c = Client()
    c.send("initialize", {"protocolVersion": "2025-06-18"})
    c.recv()
    try:
        opened = c.call("h5_open", target="examples/h5/webbrain-batch.html", webbrain=True)
        session = result_json(opened)["session"]
        print("session:", session)

        # Install a counting wrapper around the page-side driver so the batch's
        # handler-invocation count is observable.
        c.call("h5_eval", session=session, js="""
          (function () {
            window.__wbCallCount = 0;
            var orig = window.__webbrainRun;
            window.__webbrainRun = function (action, params, timeoutMs) {
              window.__wbCallCount++;
              return orig(action, params, timeoutMs);
            };
            return true;
          })()
        """)

        # --- batch: 4 steps in one call, snapshot at end ---
        c.call("h5_eval", session=session, js="window.__wbCallCount = 0")
        batch = c.call("webbrain", session=session, action="batch", steps=FOUR_STEPS,
                       stop_on_error=True, snapshot_at_end=True)
        if is_error(batch):
            fail(f"batch returned isError: {content_text(batch)}")
        else:
            b = result_json(batch)
            got_actions = [s.get("action") for s in b.get("steps", [])]
            got_ok = [s.get("ok") for s in b.get("steps", [])]
            check("batch: 4 steps returned in one reply", len(b.get("steps", [])) == 4,
                  f"steps={len(b.get('steps', []))}")
            check("batch: step actions in order",
                  got_actions == ["click", "type", "click", "press"], f"got {got_actions}")
            check("batch: all steps ok", all(got_ok), f"got {got_ok}")
            check("batch: stopped_at == 4", b.get("stopped_at") == 4, f"got {b.get('stopped_at')}")
            check("batch: snapshot_at_end present",
                  b.get("snapshot") is not None and "page" in (b.get("snapshot") or {}) and "tree" in (b.get("snapshot") or {}))
            calls = eval_json(c, session, "window.__wbCallCount")
            check("batch: handler invocations == steps + snapshot (6)", calls == 6, f"got {calls}")

            state = dom_state(c, session)
            check("batch: final DOM state (focus+type+click+Enter)",
                  state == {"focused": "1", "marked": "1", "entered": "hello", "value": "hello"},
                  f"got {state}")

        # --- single-step equivalence: same 4 actions, one call each ---
        eval_reset(c, session)
        for step in FOUR_STEPS:
            args = {"session": session, "action": step["action"]}
            for k, v in step.items():
                if k != "action":
                    args[k] = v
            r = c.call("webbrain", **args)
            if is_error(r):
                fail(f"single {step['action']} returned isError: {content_text(r)}")
        state = dom_state(c, session)
        check("single-step: final DOM matches batch", state == {"focused": "1", "marked": "1", "entered": "hello", "value": "hello"},
              f"got {state}")

        # --- stop_on_error default true halts at the failing step ---
        eval_reset(c, session)
        r = c.call("webbrain", session=session, action="batch", steps=[
            {"action": "click", "text": "mark"},
            {"action": "click", "text": "no-such-button-anywhere"},
            {"action": "click", "text": "focus"},
        ])
        b = result_json(r)
        check("stop_on_error=true: stops at step 2", b.get("stopped_at") == 2, f"got {b.get('stopped_at')}")
        check("stop_on_error=true: 2 steps, second failed",
              len(b.get("steps", [])) == 2 and b["steps"][1].get("ok") is False,
              f"got {b.get('steps')}")
        check("stop_on_error=true: failure carries a readable error",
              bool(b["steps"][1].get("error")), f"got {b['steps'][1]}")
        state = dom_state(c, session)
        check("stop_on_error=true: third step did not run", state["focused"] == "", f"got {state}")

        # --- stop_on_error false keeps going ---
        eval_reset(c, session)
        r = c.call("webbrain", session=session, action="batch", stop_on_error=False, steps=[
            {"action": "click", "text": "mark"},
            {"action": "click", "text": "no-such-button-anywhere"},
            {"action": "click", "text": "focus"},
        ])
        b = result_json(r)
        check("stop_on_error=false: all 3 steps run", len(b.get("steps", [])) == 3, f"got {len(b.get('steps', []))}")
        check("stop_on_error=false: middle failed, last ok",
              b["steps"][1].get("ok") is False and b["steps"][2].get("ok") is True,
              f"got {[s.get('ok') for s in b['steps']]}")
        check("stop_on_error=false: stopped_at == 3", b.get("stopped_at") == 3, f"got {b.get('stopped_at')}")
        state = dom_state(c, session)
        check("stop_on_error=false: third step ran", state["focused"] == "1", f"got {state}")

        # --- delay waits in-page between steps ---
        eval_reset(c, session)
        c.call("h5_eval", session=session, js="window.__wbMarks = []")
        r = c.call("webbrain", session=session, action="batch", steps=[
            {"action": "click", "text": "mark"},
            {"action": "delay", "milliseconds": 400},
            {"action": "click", "text": "mark"},
        ])
        if is_error(r):
            fail(f"delay batch returned isError: {content_text(r)}")
        else:
            b = result_json(r)
            check("delay: all steps ok", all(s.get("ok") for s in b.get("steps", [])), f"got {b.get('steps')}")
            marks = eval_json(c, session, "window.__wbMarks")
            check("delay: two page-side clicks recorded", len(marks) == 2, f"got {marks}")
            if len(marks) == 2:
                gap = marks[1] - marks[0]
                check("delay: >= 400ms between clicks", gap >= 350, f"gap={gap:.0f}ms")

        # --- whole-batch rejections (all before any page eval) ---
        rejections = [
            ("empty steps", {"action": "batch", "steps": []}, "at least one step"),
            ("nested batch", {"action": "batch", "steps": [{"action": "batch", "steps": []}]}, "cannot be nested"),
            ("too many steps", {"action": "batch", "steps": [{"action": "click", "text": "mark"}] * 21}, "at most 20"),
            ("unknown action", {"action": "batch", "steps": [{"action": "nope"}]}, "unknown action"),
            ("delay over cap", {"action": "batch", "steps": [{"action": "delay", "milliseconds": 10001}]}, "exceeds"),
            ("unknown session", {"session": "h5-404", "action": "batch", "steps": [{"action": "click", "text": "mark"}]}, "unknown h5 session"),
        ]
        for label, args, want in rejections:
            if "session" not in args:
                args = {"session": session, **args}
            r = c.call("webbrain", **args)
            check(f"reject: {label}", is_error(r) and want in content_text(r), content_text(r))

        # --- stale ref is a step-level failure, not a whole-batch error ---
        r = c.call("webbrain", session=session, action="batch", steps=[
            {"action": "click", "ref_id": "ref_999999"},
        ])
        check("stale ref: not a whole-batch error", not is_error(r), content_text(r))
        b = result_json(r)
        check("stale ref: step ok=false with readable error",
              len(b.get("steps", [])) == 1 and b["steps"][0].get("ok") is False and bool(b["steps"][0].get("error")),
              f"got {b.get('steps')}")
        check("stale ref: stopped_at == 1", b.get("stopped_at") == 1, f"got {b.get('stopped_at')}")

        c.call("h5_close", session=session)
    finally:
        c.close()

    if FAILED:
        print("\nfailures:")
        for f in FAILED:
            print("  -", f)
        raise SystemExit(1)
    print("\nall webbrain batch checks passed")


if __name__ == "__main__":
    main()

#!/usr/bin/env python3
"""Test-side cross-validation for webbrain batch (DO-361), complementary to
scripts/e2e_webbrain.py (the implementation-side e2e from PR #27).

These cases come from the independent rd_test review and cover what the
implementation e2e does not:

  A. read steps inside batch (page / interactive / tree) and field-by-field
     equivalence of a batch tree step vs a single tree call on the same page
  B. snapshot as a batch step (the two-op page+tree assembly)
  C. boundary: exactly 20 steps accepted (21 is rejected in the dev e2e)
  D. boundary: delay milliseconds=10000 accepted (cap is inclusive), and the
     wait is real (wall clock >= 9.5s)
  E. per-step timeout_ms accepted and the step runs
  F. delay-only batch (no webbrain action steps at all)
  G. snapshot_at_end still appended when stop_on_error halted the batch early
     (the model gets the page state at the failure point)
  H. informational timing: one 4-step batch vs the same 4 actions as
     sequential calls. On loopback the per-eval cost is small, so this prints
     the numbers and only fails on a pathological regression (batch much
     slower than sequential), not on parity.

Usage:
    make build
    python3 scripts/e2e_webbrain_batch_extra.py

Like scripts/e2e_webbrain.py this needs no golem fixture: run it from the
repo root so RUNVM_ASSETS defaults to the repository assets.
"""

import json
import os
import subprocess
import sys
import time

BIN = os.environ.get("RUNVM_BIN", "./bin/runvm")

# DO-495: these suites drive the core tool surface, not the approval gate, so
# they spawn runvm with a permissive policy. Production keeps the conservative
# default (ask); this only loosens the test harness's own subprocess, and an
# explicit value from the caller's environment still wins.
os.environ.setdefault("RUNVM_POLICY_DEFAULT", "allow")
os.environ.setdefault("RUNVM_POLICY_ALLOW_CREDENTIALS", "true")
FAILED = []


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
    return bool((resp.get("result") or {}).get("isError"))


def result_json(resp):
    return json.loads(content_text(resp))


def reset_page(c, session):
    c.call("h5_eval", session=session, js="""
      (function () {
        var field = document.getElementById("field");
        var out = document.getElementById("out");
        field.value = "";
        out.textContent = "";
        delete out.dataset.focused;
        delete out.dataset.marked;
        delete out.dataset.entered;
        return true;
      })()
    """)


def main():
    c = Client()
    c.send("initialize", {"protocolVersion": "2025-06-18"})
    c.recv()
    try:
        opened = c.call("h5_open", target="examples/h5/webbrain-batch.html", webbrain=True)
        session = result_json(opened)["session"]
        print("session:", session)

        # --- A. read steps inside batch + tree equivalence with single call ---
        r = c.call("webbrain", session=session, action="batch", steps=[
            {"action": "page"},
            {"action": "interactive"},
            {"action": "tree", "max_depth": 3},
        ])
        if is_error(r):
            check("A: read-steps batch not isError", False, content_text(r))
        else:
            steps = result_json(r).get("steps", [])
            check("A: page+interactive+tree steps all ok",
                  len(steps) == 3 and all(s.get("ok") for s in steps),
                  f"got {[s.get('ok') for s in steps]}")
            if len(steps) == 3:
                page = steps[0].get("result") or {}
                check("A: page step has url", bool(page.get("url")), f"keys={list(page)[:6]}")
                inter = steps[1].get("result")
                check("A: interactive step result is a list (bare-array success)",
                      isinstance(inter, list) and len(inter) >= 3,
                      f"type={type(inter).__name__}")
                single = result_json(c.call("webbrain", session=session, action="tree", max_depth=3))
                batch_tree = steps[2].get("result")
                same = isinstance(single, dict) and isinstance(batch_tree, dict) \
                    and list(single) == list(batch_tree) \
                    and all(single[k] == batch_tree[k] for k in single)
                check("A: batch tree step identical to single tree call", same,
                      f"single_keys={list(single) if isinstance(single, dict) else type(single).__name__}")

        # --- B. snapshot as a batch step ---
        r = c.call("webbrain", session=session, action="batch", steps=[{"action": "snapshot"}])
        snap = (result_json(r).get("steps") or [{}])[0].get("result") or {} if not is_error(r) else {}
        check("B: snapshot step returns {page,tree}", "page" in snap and "tree" in snap,
              f"got {list(snap)}")

        # --- C. exactly 20 steps accepted ---
        r = c.call("webbrain", session=session, action="batch",
                   steps=[{"action": "delay", "milliseconds": 1}] * 20)
        b = result_json(r) if not is_error(r) else {}
        check("C: 20 steps accepted, all ok, stopped_at == 20",
              len(b.get("steps", [])) == 20 and all(s.get("ok") for s in b["steps"])
              and b.get("stopped_at") == 20,
              f"steps={len(b.get('steps', []))} stopped_at={b.get('stopped_at')}")

        # --- D. delay boundary 10000 accepted and really waited ---
        t0 = time.monotonic()
        r = c.call("webbrain", session=session, action="batch", timeout_ms=30000,
                   steps=[{"action": "delay", "milliseconds": 10000}])
        dt = time.monotonic() - t0
        ok = not is_error(r) and result_json(r)["steps"][0].get("ok") is True
        check("D: delay 10000 accepted, wall clock >= 9.5s", ok and dt >= 9.5,
              f"elapsed={dt:.1f}s ok={ok}")

        # --- E. per-step timeout_ms accepted ---
        r = c.call("webbrain", session=session, action="batch", steps=[
            {"action": "click", "text": "focus", "timeout_ms": 5000},
        ])
        b = result_json(r) if not is_error(r) else {}
        check("E: step-level timeout_ms runs ok",
              bool(b.get("steps")) and b["steps"][0].get("ok") is True,
              f"got {b.get('steps')}")

        # --- F. delay-only batch ---
        r = c.call("webbrain", session=session, action="batch", steps=[
            {"action": "delay", "milliseconds": 150},
            {"action": "delay", "milliseconds": 150},
        ])
        b = result_json(r) if not is_error(r) else {}
        check("F: delay-only batch ok, stopped_at == 2",
              bool(b.get("steps")) and all(s.get("ok") for s in b["steps"])
              and b.get("stopped_at") == 2, f"got {b}")

        # --- G. snapshot_at_end appended even when the batch stopped early ---
        r = c.call("webbrain", session=session, action="batch", snapshot_at_end=True, steps=[
            {"action": "click", "text": "no-such-button-anywhere"},
            {"action": "click", "text": "focus"},
        ])
        b = result_json(r) if not is_error(r) else {}
        snap = b.get("snapshot") or {}
        check("G: early-stopped batch still returns snapshot_at_end",
              b.get("stopped_at") == 1 and "page" in snap and "tree" in snap,
              f"stopped_at={b.get('stopped_at')} snapshot_keys={list(snap)}")

        # --- H. informational timing: batch vs sequential ---
        actions = [
            {"action": "click", "text": "focus"},
            {"action": "type", "text": "hello"},
            {"action": "click", "text": "mark"},
            {"action": "press", "key": "Enter"},
        ]
        reset_page(c, session)
        t0 = time.monotonic()
        r = c.call("webbrain", session=session, action="batch", steps=actions)
        t_batch = time.monotonic() - t0
        seq_ok = True
        reset_page(c, session)
        t0 = time.monotonic()
        for st in actions:
            rr = c.call("webbrain", session=session, **st)
            seq_ok = seq_ok and not is_error(rr)
        t_seq = time.monotonic() - t0
        ratio = t_seq / t_batch if t_batch > 0 else 0
        print(f"     timing: batch={t_batch:.3f}s sequential={t_seq:.3f}s ratio={ratio:.2f}x "
              "(informational: on loopback the per-eval cost is small; the batch win is "
              "1 tools/call + 1 action eval vs 4 calls + 4 action evals + 3 extra probes)")
        check("H: batch not pathologically slower than sequential", t_batch < t_seq * 2 + 0.5,
              f"batch={t_batch:.3f}s seq={t_seq:.3f}s")
        check("H: both paths succeeded", not is_error(r) and seq_ok)

        c.call("h5_close", session=session)
    finally:
        c.close()

    if FAILED:
        print("\nfailures:")
        for f in FAILED:
            print("  -", f)
        raise SystemExit(1)
    print("\nall extra cross-validation checks passed")


if __name__ == "__main__":
    main()

#!/usr/bin/env python3
"""End-to-end regression for DO-711: runvm must reap reparented grandchildren.

Production shape (DO-695): runvm is PID 1 of its container. When a web-host
page process exits, its own children (Xvfb, WebKitNetworkProcess,
WebKitWebProcess) are reparented to runvm; if runvm never wait()s for them
they linger as zombies forever — 44 of them accumulated on CT131.

To reproduce that shape on any Linux box this script launches runvm as PID 1
of a private PID namespace:

    unshare --user --map-root-user --fork --pid --mount-proc <bin>

so orphaned grandchildren reparent to runvm exactly as they do in the
container, and a zombie shows up in the host /proc with PPID == runvm's real
pid. Against an unfixed binary the check below FAILS (zombies persist past the
grace deadline); against the fixed binary it passes.

What it pins, per cycle and at the end:
  * h5_open (visible=true, i.e. real Xvfb + WebKit) → eval smoke → screenshot
    (exercises the xwd reaping path) → h5_close;
  * after a grace window, zero zombie children under the runvm process;
  * the server stays responsive after all cycles (functional regression);
  * the server exits cleanly on stdin EOF.

Usage:
    make build
    python3 scripts/e2e_zombie_reap.py [--bin ./bin/runvm] [--cycles 10]

Exit codes: 0 pass, 1 fail, 2 this machine lacks a prerequisite
(unshare/userns, WebKitGTK, Xvfb).
"""

import argparse
import os
import shutil
import subprocess
import sys
import tempfile
import time

FAILED = []

# DO-495: this suite drives the core tool surface, not the approval gate, so
# it spawns runvm with a permissive policy. Production keeps the conservative
# default (ask); an explicit value from the caller's environment still wins.
os.environ.setdefault("RUNVM_POLICY_DEFAULT", "allow")
os.environ.setdefault("RUNVM_POLICY_ALLOW_CREDENTIALS", "true")

# Preferred wrapper: an unprivileged user namespace, so runvm is PID 1 of a
# private PID namespace. When userns is unavailable (some hardened kernels
# restrict it for unprivileged users) but we are root, a plain PID namespace
# works too. prereqs() probes and picks.
UNSHARE_USERNS = ["unshare", "--user", "--map-root-user", "--fork", "--pid", "--mount-proc"]
UNSHARE_ROOT = ["unshare", "--fork", "--pid", "--mount-proc"]
UNSHARE = UNSHARE_USERNS


def fail(msg):
    FAILED.append(msg)
    print("FAIL", msg)


def check(label, ok, extra=""):
    print(f"{'ok  ' if ok else 'FAIL'} {label}" + (f" {extra}" if extra else ""))
    if not ok:
        FAILED.append(label)


def prereqs():
    global UNSHARE
    if shutil.which("unshare") is None:
        sys.exit("unsupported: unshare not found")
    # Root first tries a plain PID namespace: as root the userns probe also
    # succeeds, but WebKit refuses to render inside that namespace, while a
    # plain namespace works. Non-root gets the unprivileged userns route.
    wrappers = (UNSHARE_ROOT, UNSHARE_USERNS) if os.geteuid() == 0 else (UNSHARE_USERNS, UNSHARE_ROOT)
    for wrapper in wrappers:
        probe = subprocess.run(
            wrapper + ["sh", "-c", "test $$ -eq 1"],
            capture_output=True,
        )
        if probe.returncode == 0:
            UNSHARE = wrapper
            break
        print("namespace probe failed:", wrapper[1:], probe.stderr.decode().strip(),
              file=sys.stderr)
    else:
        sys.exit("unsupported: cannot create a pid namespace on this machine")
    print("namespace wrapper:", " ".join(UNSHARE))
    for lib in ("libwebkit2gtk-4.1.so.0",):
        found = subprocess.run(["ldconfig", "-p"], capture_output=True, text=True)
        if lib not in found.stdout:
            sys.exit(f"unsupported: {lib} not installed (apt install libwebkit2gtk-4.1-0)")
    if shutil.which("Xvfb") is None or shutil.which("xwd") is None:
        sys.exit("unsupported: Xvfb/xwd not installed (apt install xvfb x11-apps)")


def proc_table():
    """Snapshot of /proc as {pid: (ppid, state)}; unparseable entries skipped."""
    table = {}
    for name in os.listdir("/proc"):
        if not name.isdigit():
            continue
        try:
            with open(f"/proc/{name}/stat", "rb") as fh:
                raw = fh.read().decode(errors="replace")
            rest = raw.rpartition(")")[2].split()
            table[int(name)] = (int(rest[1]), rest[0])  # (ppid, state)
        except (OSError, ValueError, IndexError):
            continue
    return table


def zombie_children(runvm_pid):
    return [pid for pid, (ppid, state) in proc_table().items()
            if ppid == runvm_pid and state == "Z"]


def child_count(runvm_pid):
    return sum(1 for ppid, _ in proc_table().values() if ppid == runvm_pid)


class Client:
    """MCP-over-stdio client against runvm running as PID 1 of a namespace."""

    def __init__(self, bin_path, stderr_log):
        self.p = subprocess.Popen(
            UNSHARE + [os.path.abspath(bin_path)],
            stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            stderr=stderr_log, text=True, bufsize=1,
        )
        self.id = 0
        self.runvm_pid = None

    def find_runvm_pid(self, timeout=10):
        """The unshare child IS runvm (PID 1 inside, a real pid outside)."""
        deadline = time.time() + timeout
        while time.time() < deadline:
            out = subprocess.run(
                ["pgrep", "-P", str(self.p.pid)], capture_output=True, text=True
            ).stdout.split()
            if out:
                self.runvm_pid = int(out[0])
                return self.runvm_pid
            if self.p.poll() is not None:
                raise SystemExit("runvm exited before the namespace was ready")
            time.sleep(0.1)
        raise SystemExit("could not find the runvm process under unshare")

    def send(self, method, params=None):
        self.id += 1
        import json
        msg = {"jsonrpc": "2.0", "id": self.id, "method": method}
        if params is not None:
            msg["params"] = params
        self.p.stdin.write(json.dumps(msg) + "\n")
        self.p.stdin.flush()
        return self.id

    def recv(self):
        import json
        line = self.p.stdout.readline()
        if not line:
            raise SystemExit("server closed stdout")
        return json.loads(line)

    def call(self, name, **args):
        import json
        rid = self.send("tools/call", {"name": name, "arguments": args})
        while True:
            reply = self.recv()
            if reply.get("method") == "notifications/progress":
                continue
            if reply.get("id") == rid:
                return reply

    def close(self):
        try:
            self.p.stdin.close()
        except BrokenPipeError:
            pass
        try:
            self.p.wait(timeout=15)
        except subprocess.TimeoutExpired:
            self.p.kill()
            fail("server did not exit within 15s of stdin EOF")


def content_text(resp):
    r = resp.get("result") or {}
    content = r.get("content") or []
    if content:
        return content[0].get("text", "")
    import json
    return json.dumps(resp)


def is_error(resp):
    return bool((resp.get("result") or {}).get("isError"))


def result_json(resp):
    import json
    return json.loads(content_text(resp))


def wait_no_zombies(runvm_pid, grace=10):
    """Zombies under an unfixed runvm never clear; under a fixed one they are
    reaped within milliseconds. Poll through a grace window and report the
    stragglers, if any, at the deadline."""
    deadline = time.time() + grace
    last = []
    while True:
        last = zombie_children(runvm_pid)
        if not last:
            return []
        if time.time() >= deadline:
            return last
        time.sleep(0.2)


def one_cycle(c, i, shot_dir):
    """open → eval → screenshot → close; returns a per-cycle report line."""
    opened = c.call("h5_open", target="examples/h5/page.html", visible=True)
    if is_error(opened):
        fail(f"cycle {i}: h5_open: {content_text(opened)}")
        return
    session = result_json(opened)["session"]

    ev = c.call("h5_eval", session=session, js="document.title")
    if is_error(ev):
        fail(f"cycle {i}: h5_eval: {content_text(ev)}")

    shot_path = os.path.join(shot_dir, f"cycle-{i}.png")
    shot = c.call("h5_screenshot", session=session, path=shot_path)
    content = (shot.get("result") or {}).get("content") or []
    has_image = any(x.get("type") == "image" for x in content)
    if is_error(shot) or not has_image:
        fail(f"cycle {i}: h5_screenshot: {content_text(shot)}")

    closed = c.call("h5_close", session=session)
    if is_error(closed):
        fail(f"cycle {i}: h5_close: {content_text(closed)}")

    strays = wait_no_zombies(c.runvm_pid)
    kids = child_count(c.runvm_pid)
    print(f"cycle {i}: session {session} closed; children under runvm: {kids}, "
          f"zombies after grace: {len(strays)} {strays or ''}")
    if strays:
        fail(f"cycle {i}: {len(strays)} zombie(s) under runvm after close: {strays}")


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--bin", default="./bin/runvm")
    ap.add_argument("--cycles", type=int, default=10)
    args = ap.parse_args()

    prereqs()
    if not os.path.exists(args.bin):
        sys.exit(f"binary not found: {args.bin} (run make build first)")

    stderr_log = tempfile.NamedTemporaryFile(
        mode="w", prefix="runvm-zombie-e2e-", suffix=".log", delete=False)
    print("runvm stderr log:", stderr_log.name)

    c = Client(args.bin, stderr_log)
    c.find_runvm_pid()
    print(f"runvm real pid: {c.runvm_pid} (PID 1 of its namespace)")

    c.send("initialize", {"protocolVersion": "2025-06-18"})
    c.recv()

    with tempfile.TemporaryDirectory(prefix="runvm-zombie-e2e-") as shot_dir:
        for i in range(1, args.cycles + 1):
            one_cycle(c, i, shot_dir)

        # Functional regression: after the churn the server must still open a
        # session, evaluate, and produce a real PNG.
        opened = c.call("h5_open", target="examples/h5/page.html", visible=True)
        if is_error(opened):
            fail(f"final: h5_open: {content_text(opened)}")
        else:
            session = result_json(opened)["session"]
            title = result_json(c.call("h5_eval", session=session, js="document.title"))
            check("final: eval after all cycles", isinstance(title.get("result"), str),
                  f"got {title}")
            shot_path = os.path.join(shot_dir, "final.png")
            c.call("h5_screenshot", session=session, path=shot_path)
            ok = os.path.exists(shot_path) and open(shot_path, "rb").read(8) == b"\x89PNG\r\n\x1a\n"
            check("final: screenshot is a PNG on disk", ok)
            c.call("h5_close", session=session)

        strays = wait_no_zombies(c.runvm_pid)
        check("final: zero zombies under runvm after all cycles", not strays,
              f"strays={strays}")

    c.close()
    check("server exited cleanly on stdin EOF", c.p.returncode == 0,
          f"rc={c.p.returncode}")

    if FAILED:
        print(f"\nFAILED ({len(FAILED)}):")
        for f_ in FAILED:
            print(" -", f_)
        print(f"runvm stderr log: {stderr_log.name}")
        sys.exit(1)
    print(f"\nPASS: {args.cycles} open/close cycles, zero zombie accumulation")


if __name__ == "__main__":
    main()

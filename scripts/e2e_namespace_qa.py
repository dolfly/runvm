#!/usr/bin/env python3
"""TO (rd_test) independent black-box verification of DO-716: the runvm://
resource namespace consolidation and the all-resource browser.

Drives the real runvm binary over stdio MCP and the HTTP console API —
protocol level only, no access to internals. Covered:

  A. stdio resources/list grouping:
     1. resources/list returns a `namespaces` overview (8 reserved system
        paths + files + screenshot + pdf) and every listed resource carries a
        `namespace` grouping key.
     2. Every reserved system path (status/resources/monitor/sessions/
        profiles/tools/flags/gpu) is readable and returns structured JSON.
  B. Legacy files contract (acceptance: old files/<path> keeps working):
     3. runvm_write returns the legacy runvm://files/<path> URI, and
        resources/read on that exact URI works.
     4. resources/read on runvm://files/user/<path> returns the SAME content
        (alias equivalence), and resources/list lists the file once, in
        canonical files/user form, grouped under "files:user".
     5. runvm_upload keeps the legacy contract too.
  C. Business-output landing (acceptance: screenshot/PDF land under
     files/artifact/<source>/<session>/, functional entries still read the
     latest):
     6. h5_screenshot lands a PNG under <data>/artifacts/screenshot/<session>/
        and the artifact is listed/readable as runvm://files/artifact/...;
        runvm://screenshot/<session> still returns the latest from memory.
     7. h5_pdf lands a PDF under <data>/artifacts/pdf/<session>/.
  D. profiles privacy boundary (acceptance: metadata only, no cookie leak):
     8. A seeded profile directory with a marker "cookie" file shows up as
        metadata (name/dir/size/mtime/active_sessions) and the marker bytes
        never appear in the resource payload.
  E. Console API (/api/resources):
     9. Returns `resources` + `namespaces` (8 read-only system nodes);
        files/user entries are writable with the relative path as `name`,
        system and artifact entries are not writable.

Usage: RUNVM_BIN=./bin/runvm python3 scripts/e2e_namespace_qa.py
Exit code is non-zero if any check fails.
"""

import base64
import glob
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

# The repo e2e pattern: relax the approval gate for the test child only, so
# runvm_write/runvm_upload (ActionCommit) run without an approval round-trip.
# Production default (ask) is untouched — this is a test-subprocess env.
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
            "clientInfo": {"name": "qa-namespace", "version": "0"},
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

    def list_resources(self):
        reply = self.request("resources/list")
        return reply.get("result", {})

    def close(self):
        try:
            self.p.stdin.close()
            self.p.wait(timeout=15)
        except Exception:
            self.p.kill()


RESERVED = ["status", "resources", "monitor", "sessions", "profiles", "tools", "flags", "gpu"]


def part_a_catalog(c):
    print("== A. resources/list namespace grouping ==")
    result = c.list_resources()
    resources = result.get("resources", [])
    namespaces = result.get("namespaces", [])
    check("A1 resources/list has namespaces overview", isinstance(namespaces, list) and len(namespaces) >= 8,
          f"{len(namespaces)} descriptors")
    names = [n.get("name") for n in namespaces]
    check("A1 all 8 reserved paths present in overview", all(r in names for r in RESERVED), names)
    kinds = {n.get("name"): n.get("kind") for n in namespaces}
    check("A1 reserved paths are kind=system", all(kinds.get(r) == "system" for r in RESERVED), kinds)
    check("A1 files descriptor is writable", any(
        n.get("name") == "files" and n.get("kind") == "files" and n.get("writable") for n in namespaces))
    check("A1 every resource entry carries a namespace key",
          all(e.get("namespace") for e in resources) and len(resources) > 0,
          f"{len(resources)} entries")
    uris = {e.get("uri") for e in resources}
    check("A1 catalog lists every reserved URI", all(f"runvm://{r}" in uris for r in RESERVED),
          sorted(u for u in uris if u and u.count("/") == 2))

    print("== A2. every reserved path reads structured JSON ==")
    for r in RESERVED:
        content, err = c.read_resource(f"runvm://{r}")
        if err:
            check(f"A2 runvm://{r} readable", False, err)
            continue
        text = content.get("text", "")
        try:
            data = json.loads(text)
            ok = isinstance(data, (dict, list))
        except Exception:
            ok, data = False, None
        check(f"A2 runvm://{r} returns structured JSON", ok, str(text)[:80])
    # spot-check structures
    _, data = None, {}
    content, _ = c.read_resource("runvm://monitor")
    mon = json.loads(content.get("text", "{}"))
    check("A2 monitor has live + reserved counters",
          isinstance(mon.get("active_sessions"), int)
          and "total_sessions" in mon and "total_calls" in mon and "reclaimed" in mon, mon)
    content, _ = c.read_resource("runvm://gpu")
    gpu = json.loads(content.get("text", "{}"))
    check("A2 gpu is the lightweight backend view",
          all(k in gpu for k in ("android", "ios", "h5"))
          and isinstance(gpu["android"].get("sessions"), int), gpu)
    content, _ = c.read_resource("runvm://flags")
    flags = json.loads(content.get("text", "{}"))
    fnames = [f.get("name") for f in flags.get("flags", [])]
    check("A2 flags lists runtime configuration",
          "max_sessions" in fnames and "idle_timeout" in fnames, fnames)
    content, _ = c.read_resource("runvm://sessions")
    sess = json.loads(content.get("text", "{}"))
    check("A2 sessions has live + reclaimed", "sessions" in sess and "reclaimed" in sess,
          list(sess.keys()))
    content, _ = c.read_resource("runvm://resources")
    over = json.loads(content.get("text", "{}"))
    check("A2 resources overview names the scheme + namespaces",
          over.get("scheme") == "runvm://" and isinstance(over.get("namespaces"), list),
          over.get("scheme"))


def part_b_legacy(c, tmp):
    print("== B. legacy files/<path> contract ==")
    out = c.call("runvm_write", target="qa-ns/hello.txt", content="hello-namespace")
    check("B1 runvm_write returns legacy runvm://files/<path> URI",
          "runvm://files/qa-ns/hello.txt" in out, out)
    content, err = c.read_resource("runvm://files/qa-ns/hello.txt")
    check("B2 legacy URI reads back", err is None and content.get("text") == "hello-namespace",
          err or content.get("mimeType"))
    content2, err2 = c.read_resource("runvm://files/user/qa-ns/hello.txt")
    check("B3 files/user alias reads the SAME content",
          err2 is None and content2.get("text") == "hello-namespace", err2 or "")
    listing = c.list_resources().get("resources", [])
    matches = [e for e in listing if "qa-ns/hello.txt" in (e.get("uri") or "")]
    check("B4 file listed once, canonical files/user form, grouped files:user",
          len(matches) == 1
          and matches[0]["uri"] == "runvm://files/user/qa-ns/hello.txt"
          and matches[0].get("namespace") == "files:user",
          [(m.get("uri"), m.get("namespace")) for m in matches])

    local = os.path.join(tmp, "upload-src.txt")
    with open(local, "w") as f:
        f.write("upload-contract")
    out = c.call("runvm_upload", path=local, target="qa-ns/uploaded.txt")
    check("B5 runvm_upload returns legacy URI", "runvm://files/qa-ns/uploaded.txt" in out, out)
    content, err = c.read_resource("runvm://files/qa-ns/uploaded.txt")
    check("B5 legacy upload URI reads back", err is None and content.get("text") == "upload-contract",
          err or "")


def part_c_artifacts(c, tmp):
    print("== C. screenshot/PDF land under files/artifact/ ==")
    opened = json.loads(c.call("h5_open", target=PAGE, visible=True))
    sid = opened["session"]
    shot = c.call("h5_screenshot", session=sid)
    check("C1 h5_screenshot ok", "PNG" in shot, shot[:80])
    shot_dir = os.path.join(tmp, "data", "artifacts", "screenshot", sid)
    landed = sorted(glob.glob(os.path.join(shot_dir, "*.png")))
    check("C1 screenshot landed under artifacts/screenshot/<session>/", len(landed) >= 1, landed)
    if landed:
        with open(landed[-1], "rb") as f:
            magic = f.read(8)
        check("C1 landed file is a real PNG", magic.startswith(b"\x89PNG"), magic[:4])
    content, err = c.read_resource(f"runvm://screenshot/{sid}")
    check("C2 functional entry runvm://screenshot/<session> still reads latest",
          err is None and bool(content.get("blob")), err or content.get("mimeType"))
    listing = c.list_resources().get("resources", [])
    art = [e for e in listing if e.get("namespace") == "files:artifact"
           and f"screenshot/{sid}/" in (e.get("uri") or "")]
    check("C3 artifact listed as runvm://files/artifact/screenshot/<session>/..., grouped",
          len(art) >= 1 and all(e["uri"].startswith("runvm://files/artifact/") for e in art),
          [(e.get("uri"), e.get("namespace")) for e in art])
    if art:
        content, err = c.read_resource(art[-1]["uri"])
        raw = b""
        if err is None and content.get("blob"):
            raw = base64.b64decode(content["blob"])
        check("C3 artifact URI readable, PNG bytes round-trip",
              err is None and raw.startswith(b"\x89PNG"), err or len(raw))
    pdf = c.call("h5_pdf", session=sid)
    check("C4 h5_pdf ok", "PDF" in pdf, pdf[:80])
    pdf_dir = os.path.join(tmp, "data", "artifacts", "pdf", sid)
    landed_pdf = sorted(glob.glob(os.path.join(pdf_dir, "*.pdf")))
    check("C4 pdf landed under artifacts/pdf/<session>/", len(landed_pdf) >= 1, landed_pdf)
    if landed_pdf:
        with open(landed_pdf[-1], "rb") as f:
            magic = f.read(5)
        check("C4 landed file is a real PDF", magic == b"%PDF-", magic)
    content, err = c.read_resource(f"runvm://pdf/{sid}")
    check("C4 functional entry runvm://pdf/<session> still reads latest",
          err is None and bool(content.get("blob")), err or content.get("mimeType"))
    c.call("h5_close", session=sid)


def part_d_profiles(tmp):
    print("== D. profiles metadata only, no cookie leak ==")
    marker = "SECRET_COOKIE_TOKEN_9f3c"
    prof = os.path.join(tmp, "data", "profiles", "qa-prof")
    os.makedirs(os.path.join(prof, "storage"), exist_ok=True)
    with open(os.path.join(prof, "Cookies"), "w") as f:
        f.write(marker)
    with open(os.path.join(prof, "storage", "localstorage-leveldb"), "w") as f:
        f.write(marker)
    c = Stdio(ENV)
    content, err = c.read_resource("runvm://profiles")
    check("D1 runvm://profiles readable", err is None, err or "")
    raw = content.get("text", "")
    data = json.loads(raw) if raw else []
    entry = next((p for p in data if p.get("name") == "qa-prof"), None)
    check("D1 seeded profile listed as metadata",
          entry is not None
          and entry.get("directory", "").endswith(os.path.join("profiles", "qa-prof"))
          and isinstance(entry.get("size_bytes"), int) and entry.get("size_bytes") > 0
          and "last_modified" in entry and "active_sessions" in entry
          and entry.get("persistent") is True,
          entry)
    check("D2 marker bytes never appear in profiles payload", marker not in raw,
          f"payload {len(raw)} bytes")
    c.close()


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


def http_json(port, path, method="GET", body=None, cookie=None, token="qa-token"):
    url = f"http://127.0.0.1:{port}{path}"
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Authorization", f"Bearer {token}")
    if body is not None:
        req.add_header("Content-Type", "application/json")
    if cookie:
        req.add_header("Cookie", cookie)
    with urllib.request.urlopen(req, timeout=15) as resp:
        set_cookie = resp.headers.get("Set-Cookie", "")
        return resp.status, json.loads(resp.read() or b"{}"), set_cookie


def part_e_console(tmp):
    print("== E. console /api/resources grouping + writable flags ==")
    env = base_env(tmp, {
        "RUNVM_CONSOLE_USER": "admin",
        "RUNVM_CONSOLE_PASSWORD": "qa-pass-123",
    })
    port = free_port()
    proc = subprocess.Popen(
        [BIN, "http", "-addr", f"127.0.0.1:{port}", "-token", "qa-token"],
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
            check("E0 console http up", False, "healthz never answered")
            return
        status, _, set_cookie = http_json(port, "/api/login", "POST",
                                          {"username": "admin", "password": "qa-pass-123"})
        cookie = set_cookie.split(";")[0]
        check("E0 console login", status == 200 and cookie, status)
        status, body, _ = http_json(port, "/api/resources", cookie=cookie)
        check("E1 /api/resources 200", status == 200, status)
        namespaces = body.get("namespaces", [])
        check("E1 namespaces lists 8 read-only system nodes",
              len(namespaces) == 8
              and all(n.get("uri") == f"runvm://{n.get('name')}" for n in namespaces)
              and all(n.get("writable") is False for n in namespaces),
              [(n.get("name"), n.get("writable")) for n in namespaces])
        resources = body.get("resources", [])
        user_file = next((e for e in resources if e.get("uri") == "runvm://files/user/qa-ns/hello.txt"), None)
        check("E2 files/user entry writable, name is the store-relative path, has sha256",
              user_file is not None
              and user_file.get("writable") is True
              and user_file.get("name") == "qa-ns/hello.txt"
              and user_file.get("namespace") == "files:user"
              and bool(user_file.get("sha256")),
              user_file)
        system_entries = [e for e in resources if (e.get("uri") or "") in {f"runvm://{r}" for r in RESERVED}]
        check("E3 system resources are read-only and carry their namespace key",
              len(system_entries) >= 8
              and all(e.get("writable") is False for e in system_entries)
              and all(e.get("namespace") for e in system_entries),
              [(e.get("uri"), e.get("writable"), e.get("namespace")) for e in system_entries][:3])
        artifact_entries = [e for e in resources if e.get("namespace") == "files:artifact"]
        check("E4 artifact entries read-only", all(e.get("writable") is False for e in artifact_entries),
              f"{len(artifact_entries)} artifact entries")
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
    tmp = tempfile.mkdtemp(prefix="runvm-ns-qa-")
    ENV = base_env(tmp)
    try:
        c = Stdio(ENV)
        part_a_catalog(c)
        part_b_legacy(c, tmp)
        part_c_artifacts(c, tmp)
        c.close()
        part_d_profiles(tmp)
        part_e_console(tmp)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    print()
    if FAILED:
        print(f"{len(FAILED)} check(s) FAILED:")
        for f in FAILED:
            print(" -", f)
        sys.exit(1)
    print("all checks passed")

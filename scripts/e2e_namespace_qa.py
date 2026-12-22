#!/usr/bin/env python3
"""TO (rd_test) independent black-box verification of DO-716 (four-category
rework): the runvm:// resource namespace consolidated as user/resources/
agent/system, with legacy URIs kept as aliases.

Drives the real runvm binary over stdio MCP and the HTTP console API —
protocol level only, no access to internals. Covered:

  A. resources/list four-category grouping:
     1. `namespaces` overview is exactly the four groups in presentation
        order: user (files, writable), resources (files, children
        screenshot/pdf), agent (readonly, children tools/prompts), system
        (readonly, children status/monitor/sessions/profiles/flags/gpu).
     2. Every listed resource carries a `namespace` key in
        {user, resources, agent, system}.
  B. Legacy alias matrix (acceptance: old URIs keep working, contract
     intact) — each legacy form reads byte-identical content to its
     canonical form:
       runvm://status              ≡ runvm://system/status
       runvm://tools               ≡ runvm://agent/tools
       runvm://files/<path>        ≡ runvm://user/<path>  (write/upload too)
       runvm://screenshot/<sess>   ≡ runvm://resources/screenshot/<sess>
       runvm://pdf/<sess>          ≡ runvm://resources/pdf/<sess>
     …and a never-sanctioned alias (runvm://profiles) stays unknown.
  C. Canonical read-only paths all return structured JSON:
     system/{status,monitor,sessions,profiles,flags,gpu}, agent/tools,
     agent/prompts.
  D. Business-output landing: h5_screenshot/h5_pdf land real PNG/PDF bytes
     under <data>/artifacts/<source>/<session>/, are listed/readable as
     runvm://resources/<source>/<session>/<file> (namespace=resources), and
     the functional entries still serve the latest from memory.
  E. profiles privacy boundary: a seeded profile with marker "cookie" files
     shows up as metadata only; the marker bytes never appear in the payload.
  F. Console API (/api/resources): the four namespace groups with the right
     kind/writable flags; user entries writable with store-relative name +
     sha256; resources//agent//system/ entries read-only.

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


SYSTEM = ["status", "monitor", "sessions", "profiles", "flags", "gpu"]
AGENT = ["tools", "prompts"]
SOURCES = ["screenshot", "pdf"]


def part_a_catalog(c):
    print("== A. resources/list four-category grouping ==")
    result = c.list_resources()
    resources = result.get("resources", [])
    groups = result.get("namespaces", [])
    names = [g.get("name") for g in groups]
    check("A1 namespaces overview is exactly the four groups, in order",
          names == ["user", "resources", "agent", "system"], names)
    by = {g["name"]: g for g in groups}
    check("A1 user group: files kind, writable",
          by.get("user", {}).get("kind") == "files" and by["user"].get("writable") is True, by.get("user"))
    check("A1 resources group: files kind, children screenshot/pdf",
          by.get("resources", {}).get("kind") == "files"
          and by["resources"].get("children") == SOURCES, by.get("resources"))
    check("A1 agent group: readonly, children tools/prompts",
          by.get("agent", {}).get("kind") == "readonly"
          and by["agent"].get("writable") is False
          and by["agent"].get("children") == AGENT, by.get("agent"))
    check("A1 system group: readonly, children status/monitor/sessions/profiles/flags/gpu",
          by.get("system", {}).get("kind") == "readonly"
          and by["system"].get("writable") is False
          and by["system"].get("children") == SYSTEM, by.get("system"))
    check("A2 every resource entry carries a four-category namespace key",
          len(resources) > 0 and all(e.get("namespace") in ("user", "resources", "agent", "system")
                                     for e in resources),
          sorted({e.get("namespace") for e in resources}))
    uris = {e.get("uri") for e in resources}
    check("A2 catalog lists every canonical system URI",
          all(f"runvm://system/{r}" in uris for r in SYSTEM),
          sorted(u for u in uris if u and u.startswith("runvm://system")))
    check("A2 catalog lists canonical agent URIs",
          all(f"runvm://agent/{r}" in uris for r in AGENT),
          sorted(u for u in uris if u and u.startswith("runvm://agent")))


def part_b_aliases(c, tmp):
    print("== B. legacy alias matrix (byte-identical) ==")

    def pair(alias, canonical, label):
        a, err_a = c.read_resource(alias)
        b, err_b = c.read_resource(canonical)
        ok_text = (err_a is None and err_b is None
                   and a.get("text") is not None and a.get("text") == b.get("text"))
        ok_blob = (err_a is None and err_b is None
                   and bool(a.get("blob")) and a.get("blob") == b.get("blob"))
        ok = bool(ok_text or ok_blob)
        check(f"{label} {alias} ≡ {canonical}", ok, "" if ok else (err_a or err_b or "content mismatch"))

    pair("runvm://status", "runvm://system/status", "B1")
    pair("runvm://tools", "runvm://agent/tools", "B2")

    out = c.call("runvm_write", target="qa-ns/hello.txt", content="hello-namespace")
    check("B3 runvm_write returns legacy runvm://files/<path> URI (contract intact)",
          "runvm://files/qa-ns/hello.txt" in out, out)
    legacy, err_l = c.read_resource("runvm://files/qa-ns/hello.txt")
    canon, err_c = c.read_resource("runvm://user/qa-ns/hello.txt")
    ok_b3 = (err_l is None and err_c is None
             and legacy.get("text") == canon.get("text") == "hello-namespace")
    check("B3 legacy files/<path> ≡ canonical user/<path>", ok_b3,
          "" if ok_b3 else (err_l or err_c or "content mismatch"))
    listing = c.list_resources().get("resources", [])
    matches = [e for e in listing if "qa-ns/hello.txt" in (e.get("uri") or "")]
    check("B4 file listed once, canonical runvm://user/ form, namespace=user",
          len(matches) == 1
          and matches[0]["uri"] == "runvm://user/qa-ns/hello.txt"
          and matches[0].get("namespace") == "user",
          [(m.get("uri"), m.get("namespace")) for m in matches])

    local = os.path.join(tmp, "upload-src.txt")
    with open(local, "w") as f:
        f.write("upload-contract")
    out = c.call("runvm_upload", path=local, target="qa-ns/uploaded.txt")
    check("B5 runvm_upload returns legacy URI", "runvm://files/qa-ns/uploaded.txt" in out, out)
    content, err = c.read_resource("runvm://files/qa-ns/uploaded.txt")
    check("B5 legacy upload URI reads back", err is None and content.get("text") == "upload-contract",
          err or "")

    _, err = c.read_resource("runvm://profiles")
    check("B6 never-sanctioned alias runvm://profiles stays unknown", err is not None,
          err and err.get("message", "")[:80] if isinstance(err, dict) else err)


def part_c_readonly(c):
    print("== C. canonical read-only paths return structured JSON ==")
    for uri in [f"runvm://system/{r}" for r in SYSTEM] + [f"runvm://agent/{r}" for r in AGENT]:
        content, err = c.read_resource(uri)
        if err:
            check(f"C1 {uri} readable", False, err)
            continue
        text = content.get("text", "")
        try:
            data = json.loads(text)
            ok = isinstance(data, (dict, list))
        except Exception:
            ok, data = False, None
        check(f"C1 {uri} returns structured JSON", ok, str(text)[:80])
    content, _ = c.read_resource("runvm://system/monitor")
    mon = json.loads(content.get("text", "{}"))
    check("C2 monitor has live + reserved counters",
          isinstance(mon.get("active_sessions"), int)
          and "total_sessions" in mon and "total_calls" in mon and "reclaimed" in mon, mon)
    content, _ = c.read_resource("runvm://system/gpu")
    gpu = json.loads(content.get("text", "{}"))
    check("C2 gpu is the lightweight backend view",
          all(k in gpu for k in ("android", "ios", "h5"))
          and isinstance(gpu["android"].get("sessions"), int), gpu)
    content, _ = c.read_resource("runvm://system/flags")
    fnames = [f.get("name") for f in json.loads(content.get("text", "{}")).get("flags", [])]
    check("C2 flags lists runtime configuration",
          "max_sessions" in fnames and "idle_timeout" in fnames, fnames)
    content, _ = c.read_resource("runvm://agent/prompts")
    prompts = json.loads(content.get("text", "{}")).get("prompts")
    check("C2 agent/prompts lists prompt templates",
          isinstance(prompts, list) and all("name" in p for p in prompts),
          f"{len(prompts) if isinstance(prompts, list) else '?'} prompts")


def part_d_artifacts(c, tmp):
    print("== D. screenshot/PDF land under resources/, functional entries serve latest ==")
    opened = json.loads(c.call("h5_open", target=PAGE, visible=True))
    sid = opened["session"]
    shot = c.call("h5_screenshot", session=sid)
    check("D1 h5_screenshot ok", "PNG" in shot, shot[:80])
    landed = sorted(glob.glob(os.path.join(tmp, "data", "artifacts", "screenshot", sid, "*.png")))
    check("D1 screenshot landed under artifacts/screenshot/<session>/", len(landed) >= 1, landed)
    if landed:
        with open(landed[-1], "rb") as f:
            check("D1 landed file is a real PNG", f.read(8).startswith(b"\x89PNG"))
    alias, err_a = c.read_resource(f"runvm://screenshot/{sid}")
    canon, err_c = c.read_resource(f"runvm://resources/screenshot/{sid}")
    ok_d2 = (err_a is None and err_c is None
             and bool(alias.get("blob")) and alias.get("blob") == canon.get("blob"))
    check("D2 functional entry alias ≡ canonical, latest from memory", ok_d2,
          "" if ok_d2 else (err_a or err_c or "blob mismatch"))
    listing = c.list_resources().get("resources", [])
    art = [e for e in listing if e.get("namespace") == "resources"
           and f"resources/screenshot/{sid}/" in (e.get("uri") or "")]
    check("D3 artifact listed as runvm://resources/screenshot/<session>/<file>",
          len(art) >= 1, [(e.get("uri"), e.get("namespace")) for e in art])
    if art:
        content, err = c.read_resource(art[-1]["uri"])
        raw = base64.b64decode(content.get("blob", "")) if err is None and content.get("blob") else b""
        check("D3 artifact URI readable, PNG bytes round-trip", raw.startswith(b"\x89PNG"), len(raw))
    pdf = c.call("h5_pdf", session=sid)
    check("D4 h5_pdf ok", "PDF" in pdf, pdf[:80])
    landed_pdf = sorted(glob.glob(os.path.join(tmp, "data", "artifacts", "pdf", sid, "*.pdf")))
    check("D4 pdf landed under artifacts/pdf/<session>/", len(landed_pdf) >= 1, landed_pdf)
    if landed_pdf:
        with open(landed_pdf[-1], "rb") as f:
            check("D4 landed file is a real PDF", f.read(5) == b"%PDF-")
    alias, err_a = c.read_resource(f"runvm://pdf/{sid}")
    canon, err_c = c.read_resource(f"runvm://resources/pdf/{sid}")
    ok_d4 = (err_a is None and err_c is None
             and bool(alias.get("blob")) and alias.get("blob") == canon.get("blob"))
    check("D4 pdf alias ≡ canonical functional entry", ok_d4,
          "" if ok_d4 else (err_a or err_c or "blob mismatch"))
    listing = c.list_resources().get("resources", [])
    art_pdf = [e for e in listing if e.get("namespace") == "resources"
               and f"resources/pdf/{sid}/" in (e.get("uri") or "")]
    check("D4 pdf artifact listed under resources/", len(art_pdf) >= 1,
          [e.get("uri") for e in art_pdf])
    c.call("h5_close", session=sid)


def part_e_profiles(tmp):
    print("== E. profiles metadata only, no cookie leak ==")
    marker = "SECRET_COOKIE_TOKEN_9f3c"
    prof = os.path.join(tmp, "data", "profiles", "qa-prof")
    os.makedirs(os.path.join(prof, "storage"), exist_ok=True)
    with open(os.path.join(prof, "Cookies"), "w") as f:
        f.write(marker)
    with open(os.path.join(prof, "storage", "localstorage-leveldb"), "w") as f:
        f.write(marker)
    c = Stdio(ENV)
    content, err = c.read_resource("runvm://system/profiles")
    check("E1 runvm://system/profiles readable", err is None, err or "")
    raw = content.get("text", "")
    data = json.loads(raw) if raw else []
    entry = next((p for p in data if p.get("name") == "qa-prof"), None)
    check("E1 seeded profile listed as metadata",
          entry is not None
          and entry.get("directory", "").endswith(os.path.join("profiles", "qa-prof"))
          and isinstance(entry.get("size_bytes"), int) and entry.get("size_bytes") > 0
          and "last_modified" in entry and "active_sessions" in entry
          and entry.get("persistent") is True,
          entry)
    check("E2 marker bytes never appear in profiles payload", marker not in raw,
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


def part_f_console(tmp):
    print("== F. console /api/resources four groups + writable flags ==")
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
            check("F0 console http up", False, "healthz never answered")
            return
        status, _, set_cookie = http_json(port, "/api/login", "POST",
                                          {"username": "admin", "password": "qa-pass-123"})
        cookie = set_cookie.split(";")[0]
        check("F0 console login", status == 200 and cookie, status)
        status, body, _ = http_json(port, "/api/resources", cookie=cookie)
        check("F1 /api/resources 200", status == 200, status)
        groups = body.get("namespaces", [])
        by = {g.get("name"): g for g in groups}
        check("F1 four groups: user writable files, resources files, agent/system readonly",
              [g.get("name") for g in groups] == ["user", "resources", "agent", "system"]
              and by["user"].get("kind") == "files" and by["user"].get("writable") is True
              and by["resources"].get("kind") == "files"
              and by["agent"].get("kind") == "readonly" and by["agent"].get("writable") is False
              and by["system"].get("kind") == "readonly" and by["system"].get("writable") is False,
              [(g.get("name"), g.get("kind"), g.get("writable")) for g in groups])
        sys_children = {ch.get("name"): ch.get("uri") for ch in by.get("system", {}).get("children", [])}
        agent_children = {ch.get("name"): ch.get("uri") for ch in by.get("agent", {}).get("children", [])}
        check("F1 system children are the canonical system/ URIs",
              set(sys_children) == set(SYSTEM)
              and all(u == f"runvm://system/{n}" for n, u in sys_children.items()), sys_children)
        check("F1 agent children are tools/prompts canonical URIs",
              set(agent_children) == set(AGENT)
              and all(u == f"runvm://agent/{n}" for n, u in agent_children.items()), agent_children)
        resources = body.get("resources", [])
        user_file = next((e for e in resources if e.get("uri") == "runvm://user/qa-ns/hello.txt"), None)
        check("F2 user entry writable, name is store-relative path, has sha256",
              user_file is not None
              and user_file.get("writable") is True
              and user_file.get("name") == "qa-ns/hello.txt"
              and user_file.get("namespace") == "user"
              and bool(user_file.get("sha256")), user_file)
        ro = [e for e in resources if e.get("namespace") in ("system", "agent", "resources")]
        check("F3 system/agent/resources entries all read-only",
              len(ro) > 0 and all(e.get("writable") is False for e in ro),
              f"{len(ro)} read-only entries")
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
        part_b_aliases(c, tmp)
        part_c_readonly(c)
        part_d_artifacts(c, tmp)
        c.close()
        part_e_profiles(tmp)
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

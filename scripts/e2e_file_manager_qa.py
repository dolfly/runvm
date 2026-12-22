#!/usr/bin/env python3
"""TO (rd_test) independent black-box verification of DO-718: file-manager
enhancements (multi-level mkdir, empty-dir visibility, archive list/read/
extract) with the emphasis the implementation side did NOT self-demonstrate:
hostile archives and path-traversal attempts against the real HTTP console.

Drives the real runvm binary's HTTP console API only — protocol level, no
access to internals. Covered:

  A. Mkdir API: multi-level a/b/c; idempotent on existing dir; rejects
     "..", absolute paths, and a path occupied by a file; empty dirs show
     up in /api/resources as browse-only dir entries.
  B. Zip-slip battery (acceptance: no path traversal): every hostile
     member name ("../x", "a/../../x", "..\\..\\x", "/abs", NUL byte) is
     refused at list AND extract time, and nothing lands outside the
     store root.
  C. Mixed good+hostile zip: extract aborts on the hostile member; files
     already extracted stay (documented partial-extraction semantics) and
     the hostile one never appears anywhere.
  D. tar.gz end to end: list dir+file entries, read one member, extract;
     symlink/hardlink members are skipped; a "write through a symlinked
     dir member" escape attempt stays inside the root.
  E. Bare gz round trip: list (single member, suffix stripped), read,
     extract to current dir.
  F. Decompression bomb: a >64MiB zeros gz is refused on read and on
     extract (ErrTooLarge) and leaves no partial output file behind.
  G. Format / case edges (hardened after TO review):
       - zip bytes named *.gz are detected as zip by magic.
       - gzip bytes named *.zip are treated as a bare gz; extraction into
         the same dir would overwrite the source and must be refused,
         while extracting elsewhere works.
       - an uppercase *.GZ member name strips the suffix case-
         insensitively; extraction writes the de-suffixed file and the
         source archive stays intact.
  H. Mkdir through a symlink planted out-of-band must be refused:
     Mkdir resolves the parent chain's real path (same discipline as
     Upload's prepareWrite), so Mkdir("link/x") with link -> outside
     fails and nothing is created outside. Planting the symlink needs
     out-of-band FS access, so no API-only exploit path exists either way.
  I. Extract dest validation: dest ".." and absolute dest are refused.
  J. Non-archive / missing archive errors are clean 400s, no 5xx.

Usage: RUNVM_BIN=./bin/runvm python3 scripts/e2e_file_manager_qa.py
Exit code is non-zero if any check fails.
"""

import gzip
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request
import urllib.error
import zipfile

BIN = os.environ.get("RUNVM_BIN", "./bin/runvm")
FAILED = []
NOTES = []


def check(name, cond, detail=""):
    tag = "PASS" if cond else "FAIL"
    print(f"[{tag}] {name}" + (f" — {detail}" if detail else ""))
    if not cond:
        FAILED.append(name)


def note(name, detail):
    print(f"[NOTE] {name} — {detail}")
    NOTES.append(f"{name}: {detail}")


def free_port():
    import socket
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    p = s.getsockname()[1]
    s.close()
    return p


class Server:
    def __init__(self):
        self.resdir = tempfile.mkdtemp(prefix="runvm-qa-res-")
        self.outside = tempfile.mkdtemp(prefix="runvm-qa-outside-")
        self.port = free_port()
        self.base = f"http://127.0.0.1:{self.port}"
        env = dict(os.environ)
        env.update({
            "RUNVM_RESOURCES_DIR": self.resdir,
            "RUNVM_CONSOLE_USER": "admin",
            "RUNVM_CONSOLE_PASSWORD": "secret123",
            "RUNVM_HTTP_ADDR": f"127.0.0.1:{self.port}",
            # relax the approval gate for the test child only (repo e2e
            # pattern); production default untouched.
            "RUNVM_POLICY_DEFAULT": "allow",
        })
        self.proc = subprocess.Popen(
            [BIN, "http"], env=env,
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.cookie = None
        for _ in range(120):
            try:
                urllib.request.urlopen(self.base + "/healthz", timeout=1)
                break
            except Exception:
                time.sleep(0.25)
        else:
            raise RuntimeError("server did not come up")

    def stop(self):
        self.proc.terminate()
        try:
            self.proc.wait(timeout=5)
        except subprocess.TimeoutExpired:
            self.proc.kill()
        shutil.rmtree(self.resdir, ignore_errors=True)
        shutil.rmtree(self.outside, ignore_errors=True)

    def api(self, method, path, body=None, raw=False):
        data = None
        headers = {}
        if body is not None:
            data = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        req = urllib.request.Request(self.base + path, data=data,
                                     method=method, headers=headers)
        if self.cookie:
            req.add_header("Cookie", self.cookie)
        try:
            with urllib.request.urlopen(req, timeout=30) as r:
                payload = r.read()
                return r.status, (payload if raw else json.loads(payload or b"{}"))
        except urllib.error.HTTPError as e:
            payload = e.read()
            if raw:
                return e.code, payload
            try:
                return e.code, json.loads(payload or b"{}")
            except json.JSONDecodeError:
                return e.code, {"_text": payload.decode(errors="replace").strip()}

    def login(self):
        req = urllib.request.Request(
            self.base + "/api/login",
            data=json.dumps({"username": "admin", "password": "secret123"}).encode(),
            headers={"Content-Type": "application/json"}, method="POST")
        with urllib.request.urlopen(req, timeout=10) as r:
            self.cookie = r.headers.get("Set-Cookie").split(";")[0]

    # --- helpers acting on the store through the API ---
    def write_file(self, name, data: bytes):
        return self.api("PUT", "/api/resources/file",
                        {"name": name, "content": data.decode("latin1")})

    def upload(self, name, data: bytes, filename="blob"):
        boundary = "----qaboundary"
        body = (
            f"--{boundary}\r\n"
            f'Content-Disposition: form-data; name="target"\r\n\r\n{name}\r\n'
            f"--{boundary}\r\n"
            f'Content-Disposition: form-data; name="file"; filename="{filename}"\r\n'
            f"Content-Type: application/octet-stream\r\n\r\n"
        ).encode() + data + f"\r\n--{boundary}--\r\n".encode()
        req = urllib.request.Request(
            self.base + "/api/upload", data=body, method="POST",
            headers={"Content-Type": f"multipart/form-data; boundary={boundary}",
                     "Cookie": self.cookie or ""})
        try:
            with urllib.request.urlopen(req, timeout=60) as r:
                return r.status, json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            return e.code, {"_text": e.read().decode(errors="replace").strip()}

    def disk_paths(self):
        out = []
        for base, dirs, files in os.walk(self.resdir):
            for d in dirs:
                out.append(os.path.relpath(os.path.join(base, d), self.resdir) + "/")
            for f in files:
                out.append(os.path.relpath(os.path.join(base, f), self.resdir))
        return sorted(out)


def make_zip_raw_name(name_bytes, data=b"pwned"):
    """Hand-crafted stored zip whose member name is written verbatim —
    python's zipfile silently truncates names at NUL, so a real NUL-bearing
    member has to be built byte by byte."""
    import struct
    import zlib
    crc = zlib.crc32(data)
    local = struct.pack("<IHHHHHIIIHH", 0x04034B50, 20, 0, 0, 0, 0,
                        crc, len(data), len(data), len(name_bytes), 0)
    central = struct.pack("<IHHHHHHIIIHHHHHII", 0x02014B50, 20, 20, 0, 0, 0, 0,
                          crc, len(data), len(data), len(name_bytes), 0, 0, 0, 0,
                          0, 0)
    end = struct.pack("<IHHHHIIH", 0x06054B50, 0, 0, 1, 1,
                      len(central) + len(name_bytes), len(local) + len(name_bytes) + len(data), 0)
    return local + name_bytes + data + central + name_bytes + end


def make_zip(members):
    """members: list of (name, bytes|None-for-dir)"""
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w") as z:
        for name, data in members:
            if data is None:
                z.writestr(zipfile.ZipInfo(name.rstrip("/") + "/"), "")
            else:
                z.writestr(name, data)
    return buf.getvalue()


def make_targz(members):
    """members: list of (name, bytes|None-for-dir|("symlink",target)|("hardlink",target))"""
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode="w:gz") as t:
        for name, data in members:
            if data is None:
                ti = tarfile.TarInfo(name)
                ti.type = tarfile.DIRTYPE
                t.addfile(ti)
            elif isinstance(data, tuple) and data[0] == "symlink":
                ti = tarfile.TarInfo(name)
                ti.type = tarfile.SYMTYPE
                ti.linkname = data[1]
                t.addfile(ti)
            elif isinstance(data, tuple) and data[0] == "hardlink":
                ti = tarfile.TarInfo(name)
                ti.type = tarfile.LNKTYPE
                ti.linkname = data[1]
                t.addfile(ti)
            else:
                ti = tarfile.TarInfo(name)
                ti.size = len(data)
                t.addfile(ti, io.BytesIO(data))
    return buf.getvalue()


def main():
    srv = Server()
    try:
        srv.login()
        run(srv)
    finally:
        srv.stop()
    print()
    if FAILED:
        print(f"FAILED: {len(FAILED)} check(s): {FAILED}")
        return 1
    print(f"ALL CHECKS PASSED ({len(NOTES)} documented edge notes)")
    return 0


def run(srv):
    # ---------------- A. Mkdir ----------------
    st, body = srv.api("POST", "/api/resources/mkdir", {"name": "a/b/c"})
    check("A1 mkdir a/b/c multi-level", st == 200 and body.get("ok"), f"st={st} {body}")

    st, _ = srv.api("POST", "/api/resources/mkdir", {"name": "a/b/c"})
    check("A2 mkdir existing dir is idempotent", st == 200, f"st={st}")

    st, _ = srv.api("POST", "/api/resources/mkdir", {"name": "../escape"})
    check("A3 mkdir .. rejected", st == 400, f"st={st}")

    st, _ = srv.api("POST", "/api/resources/mkdir", {"name": "/abs/path"})
    check("A4 mkdir absolute rejected", st == 400, f"st={st}")

    srv.upload("occupied.txt", b"i am a file", "occupied.txt")
    st, _ = srv.api("POST", "/api/resources/mkdir", {"name": "occupied.txt"})
    check("A5 mkdir over existing file rejected", st == 400, f"st={st}")

    st, body = srv.api("GET", "/api/resources")
    names = {r.get("name"): r for r in body.get("resources", [])}
    check("A6 empty dirs visible as browse-only entries",
          all(names.get(n, {}).get("dir") is True for n in ("a", "a/b", "a/b/c")),
          f"dirs={[n for n, r in names.items() if r.get('dir')]}")

    check("A7 nothing escaped onto disk", srv.disk_paths() ==
          ["a/", "a/b/", "a/b/c/", "occupied.txt"], f"{srv.disk_paths()}")

    # ---------------- B. zip-slip battery ----------------
    hostile = [
        ("B1 dotdot", make_zip([("../evil-b1.txt", b"pwned")])),
        ("B2 nested dotdot", make_zip([("ok/../../evil-b2.txt", b"pwned")])),
        ("B3 backslash dotdot", make_zip([("..\\..\\evil-b3.txt", b"pwned")])),
        ("B4 absolute", make_zip([("/evil-b4.txt", b"pwned")])),
        ("B5 nul byte", make_zip_raw_name(b"evil-b5\x00.txt")),
    ]
    for tag, data in hostile:
        srv.upload(f"atk/{tag.split()[0]}.zip", data, "atk.zip")
        st, _ = srv.api("GET", f"/api/archive/list?name=atk/{tag.split()[0]}.zip")
        check(f"{tag} list refused", st == 400, f"st={st}")
        st, _ = srv.api("POST", "/api/archive/extract",
                        {"name": f"atk/{tag.split()[0]}.zip", "dest": "x"})
        check(f"{tag} extract refused", st == 400, f"st={st}")
    inside_hits = [p for p in srv.disk_paths() if "evil-b" in p]
    check("B6 no hostile member escaped the root",
          not os.listdir(srv.outside) and not any(".." in p for p in inside_hits),
          f"disk={inside_hits} outside={os.listdir(srv.outside)}")

    # ---------------- C. mixed zip: partial extraction semantics ----------------
    mixed = make_zip([("good1.txt", b"one"), ("../evil-c.txt", b"x"), ("good2.txt", b"two")])
    srv.upload("mixed.zip", mixed, "mixed.zip")
    st, body = srv.api("POST", "/api/archive/extract", {"name": "mixed.zip", "dest": "m"})
    check("C1 mixed zip extract aborts on hostile member", st == 400, f"st={st} {body}")
    disk = srv.disk_paths()
    check("C2 hostile member absent; earlier members extracted (documented partial)",
          "m/good1.txt" in disk and "m/good2.txt" not in disk
          and not any("evil-c" in p for p in disk),
          f"{[p for p in disk if p.startswith('m/')]}")
    if "m/good1.txt" in disk:
        note("C-partial", "extract is not atomic across members: files before the "
                          "hostile one remain extracted (fail stops mid-archive)")

    # valid zip happy path (list/read/extract)
    good = make_zip([("dir/", None), ("dir/hello.txt", b"hello zip"),
                     ("top.json", b'{"k":1}')])
    srv.upload("pack/good.zip", good, "good.zip")
    st, body = srv.api("GET", "/api/archive/list?name=pack/good.zip")
    entries = {e["name"]: e for e in body.get("entries", [])}
    check("C3 zip list entries", st == 200 and set(entries) == {"dir", "dir/hello.txt", "top.json"}
          and entries["dir"].get("dir") is True, f"st={st} {entries}")
    st, body = srv.api("GET", "/api/archive/read?name=pack/good.zip&entry=dir/hello.txt")
    check("C4 zip read member", st == 200 and body.get("text") == "hello zip",
          f"st={st} {list(body)}")
    st, body = srv.api("GET", "/api/archive/read?name=pack/good.zip&entry=dir")
    check("C5 zip read dir member rejected", st == 400, f"st={st}")
    st, body = srv.api("POST", "/api/archive/extract", {"name": "pack/good.zip", "dest": "pack"})
    check("C6 zip extract to current dir", st == 200 and body.get("extracted") == 2,
          f"st={st} {body}")
    with open(os.path.join(srv.resdir, "pack/dir/hello.txt"), "rb") as f:
        check("C7 extracted bytes match", f.read() == b"hello zip")

    # ---------------- D. tar.gz ----------------
    tg = make_targz([
        ("t/dir/", None),
        ("t/dir/data.txt", b"tar content"),
        ("t/link", ("symlink", "/etc/passwd")),
        ("t/hard", ("hardlink", "/etc/passwd")),
    ])
    srv.upload("arc/sample.tar.gz", tg, "sample.tar.gz")
    st, body = srv.api("GET", "/api/archive/list?name=arc/sample.tar.gz")
    entries = {e["name"]: e for e in body.get("entries", [])}
    check("D1 tar.gz list", st == 200 and "t/dir/data.txt" in entries
          and entries.get("t/dir", {}).get("dir") is True, f"st={st} {list(entries)}")
    st, body = srv.api("GET", "/api/archive/read?name=arc/sample.tar.gz&entry=t/dir/data.txt")
    check("D2 tar.gz read member", st == 200 and body.get("text") == "tar content", f"st={st}")
    st, body = srv.api("POST", "/api/archive/extract", {"name": "arc/sample.tar.gz", "dest": "arc/out"})
    check("D3 tar.gz extract count excludes link members",
          st == 200 and body.get("extracted") == 1, f"st={st} {body}")
    disk = srv.disk_paths()
    check("D4 symlink/hardlink members skipped on disk",
          "arc/out/t/dir/data.txt" in disk
          and not any(p.rstrip("/").endswith(("t/link", "t/hard")) for p in disk),
          f"{[p for p in disk if 'out' in p]}")
    check("D5 no symlink planted on disk",
          not os.path.islink(os.path.join(srv.resdir, "arc/out/t/link")))

    # write-through-symlink-dir escape attempt
    evil_tg = make_targz([
        ("e/link", ("symlink", srv.outside)),
        ("e/link/pwn.txt", b"pwned"),
    ])
    srv.upload("arc/evil.tar.gz", evil_tg, "evil.tar.gz")
    st, body = srv.api("POST", "/api/archive/extract", {"name": "arc/evil.tar.gz", "dest": "arc/eout"})
    escaped = os.path.exists(os.path.join(srv.outside, "pwn.txt"))
    inside = os.path.exists(os.path.join(srv.resdir, "arc/eout/e/link/pwn.txt"))
    check("D6 write-through-symlink-dir contained", st == 200 and inside and not escaped,
          f"st={st} inside={inside} escaped={escaped}")

    # ---------------- E. bare gz ----------------
    gz = gzip.compress(b"bare gz payload")
    srv.upload("solo.txt.gz", gz, "solo.txt.gz")
    st, body = srv.api("GET", "/api/archive/list?name=solo.txt.gz")
    entries = body.get("entries", [])
    check("E1 gz list single member, suffix stripped",
          st == 200 and len(entries) == 1 and entries[0]["name"] == "solo.txt",
          f"st={st} {entries}")
    st, body = srv.api("GET", "/api/archive/read?name=solo.txt.gz&entry=solo.txt")
    check("E2 gz read", st == 200 and body.get("text") == "bare gz payload", f"st={st}")
    st, body = srv.api("POST", "/api/archive/extract", {"name": "solo.txt.gz", "dest": ""})
    check("E3 gz extract to root", st == 200 and body.get("extracted") == 1, f"st={st} {body}")
    with open(os.path.join(srv.resdir, "solo.txt"), "rb") as f:
        check("E4 gz extracted bytes", f.read() == b"bare gz payload")

    # ---------------- F. decompression bomb ----------------
    bomb_raw = b"\0" * (66 << 20)  # 66 MiB > 64 MiB cap
    bomb = gzip.compress(bomb_raw, compresslevel=9)
    note("F-bomb-size", f"bomb wire size {len(bomb)} bytes, raw {len(bomb_raw)} bytes")
    srv.upload("bomb.gz", bomb, "bomb.gz")
    st, body = srv.api("GET", "/api/archive/read?name=bomb.gz&entry=bomb")
    check("F1 bomb read refused (too large)", st == 400, f"st={st} {body}")
    st, body = srv.api("POST", "/api/archive/extract", {"name": "bomb.gz", "dest": "bombout"})
    check("F2 bomb extract refused", st == 400, f"st={st} {body}")
    check("F3 no partial bomb output left behind",
          not os.path.exists(os.path.join(srv.resdir, "bombout/bomb"))
          and not os.path.exists(os.path.join(srv.resdir, "bombout")) or
          os.listdir(os.path.join(srv.resdir, "bombout")) == [],
          f"disk={[p for p in srv.disk_paths() if 'bombout' in p]}")

    # ---------------- G. format / case edges ----------------
    spoof = make_zip([("inner.txt", b"i am zip")])
    srv.upload("spoof.gz", spoof, "spoof.gz")  # zip bytes, .gz name
    st, body = srv.api("GET", "/api/archive/list?name=spoof.gz")
    check("G1 zip magic wins over .gz extension",
          st == 200 and any(e["name"] == "inner.txt" for e in body.get("entries", [])),
          f"st={st} {body}")

    gzbytes = gzip.compress(b"i am gzip")
    srv.upload("weird.zip", gzbytes, "weird.zip")  # gzip bytes, .zip name
    st, body = srv.api("GET", "/api/archive/list?name=weird.zip")
    entries = body.get("entries", [])
    ok_list = st == 200 and len(entries) == 1 and entries[0]["name"] == "weird.zip"
    check("G2 gzip-in-.zip listed as bare gz", ok_list, f"st={st} {body}")
    # member name keeps .zip, so extraction into the same dir would overwrite
    # the source archive — the fix refuses it.
    st, _ = srv.api("POST", "/api/archive/extract", {"name": "weird.zip", "dest": ""})
    check("G2b self-overwriting gz extract refused", st == 400, f"st={st}")
    with open(os.path.join(srv.resdir, "weird.zip"), "rb") as f:
        check("G2c source archive intact after refused extract", f.read() == gzbytes)
    # extracting to a different dir is fine
    st, body = srv.api("POST", "/api/archive/extract", {"name": "weird.zip", "dest": "w"})
    check("G2d gzip-in-.zip extracts to another dir",
          st == 200 and body.get("extracted") == 1
          and open(os.path.join(srv.resdir, "w/weird.zip"), "rb").read() == b"i am gzip",
          f"st={st} {body}")

    up_gz = gzip.compress(b"upper case ext")
    srv.upload("UPPER.GZ", up_gz, "UPPER.GZ")
    st, body = srv.api("GET", "/api/archive/list?name=UPPER.GZ")
    entries = body.get("entries", [])
    check("G3 uppercase .GZ member strips suffix case-insensitively",
          st == 200 and len(entries) == 1 and entries[0]["name"] == "UPPER",
          f"st={st} {entries}")
    st, body = srv.api("POST", "/api/archive/extract", {"name": "UPPER.GZ", "dest": ""})
    check("G3b uppercase .GZ extract writes de-suffixed name",
          st == 200 and open(os.path.join(srv.resdir, "UPPER"), "rb").read() == b"upper case ext",
          f"st={st} {body}")
    with open(os.path.join(srv.resdir, "UPPER.GZ"), "rb") as f:
        check("G3c source archive intact", f.read() == up_gz)

    # ---------------- H. planted-symlink mkdir ----------------
    link = os.path.join(srv.resdir, "link")
    os.symlink(srv.outside, link)
    st, body = srv.api("POST", "/api/resources/mkdir", {"name": "link/esc"})
    escaped = os.path.isdir(os.path.join(srv.outside, "esc"))
    check("H mkdir through planted symlink refused (prepareWrite discipline)",
          st == 400 and not escaped, f"st={st} escaped={escaped} {body}")
    # contrast: Upload through the same symlink must be refused
    st, body = srv.upload("link/via-upload.txt", b"x", "via-upload.txt")
    check("H2 upload through same symlink refused (prepareWrite resolves)",
          st == 400 and not os.path.exists(os.path.join(srv.outside, "via-upload.txt")),
          f"st={st} {body}")
    os.unlink(link)

    # ---------------- I. dest validation ----------------
    srv.upload("ok.zip", make_zip([("f.txt", b"f")]), "ok.zip")
    st, _ = srv.api("POST", "/api/archive/extract", {"name": "ok.zip", "dest": ".."})
    check("I1 extract dest .. refused", st == 400, f"st={st}")
    st, _ = srv.api("POST", "/api/archive/extract", {"name": "ok.zip", "dest": "/tmp"})
    check("I2 extract dest absolute refused", st == 400, f"st={st}")

    # ---------------- J. error hygiene ----------------
    st, _ = srv.api("GET", "/api/archive/list?name=occupied.txt")
    check("J1 non-archive list -> 400 not 5xx", st == 400, f"st={st}")
    st, _ = srv.api("GET", "/api/archive/list?name=missing.zip")
    check("J2 missing archive -> error not 5xx", st in (400, 404), f"st={st}")
    st, _ = srv.api("GET", "/api/archive/list?name=../occupied.txt")
    check("J3 archive name traversal refused", st == 400, f"st={st}")

    # ---------------- K. contract: dir entries never leak into MCP reads ----
    st, body = srv.api("GET", "/api/resources/file?name=a")
    check("K1 reading a dir entry is not a file read", st in (400, 404), f"st={st}")


if __name__ == "__main__":
    sys.exit(main())

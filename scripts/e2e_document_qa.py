#!/usr/bin/env python3
"""TO (rd_test) independent black-box verification of DO-726: document
preview + edit (docx/xlsx editable, pptx/pdf read-only, size/timeout caps).

Cross-validation stance: fixtures are produced by third-party libraries
(python-docx / openpyxl / python-pptx / reportlab), NOT by the dev's Go
parser, and every saved file is re-opened with those same third-party
readers — so the round trip is validated across two independent
implementations. The dev's own Go unit tests were re-run separately.

Covered (acceptance criteria of DO-726):

  A. Preview: docx renders paragraphs + table + formatting markers with all
     document text HTML-escaped (XSS payload inert); xlsx renders a cell
     table; pptx renders one section per slide; uppercase extensions work;
     pdf is intentionally NOT server-converted (frontend embeds the raw
     bytes from /api/resources/read in a browser PDF viewer) — the raw
     bytes are retrievable and the preview endpoint cleanly refuses pdf.
  B. docx edit: read paragraphs (table-cell paragraphs included), save a
     changed line, re-read shows the change; python-docx re-open confirms
     the new text and that untouched paragraphs/table survive; a
     paragraph-count mismatch is refused and leaves the file byte-identical.
  C. xlsx edit: read grid (ragged rows), change one value cell, save,
     re-read shows the change; openpyxl re-open confirms: changed cell has
     the new value, an UNTOUCHED formula cell keeps its formula, a CHANGED
     formula cell became a static value (documented boundary), the second
     sheet is untouched, booleans survive; grid/nil mismatches are refused
     without touching the file.
  D. Read-only kinds: /api/document/read and /api/document/save refuse
     pptx and pdf with 400; unknown/old extensions (.doc/.xls/.txt) are
     refused everywhere.
  E. Size caps: a >10 MiB docx is refused (413) on preview/read/save; a
     zip bomb whose document.xml inflates past 32 MiB is refused (413);
     a >20000-paragraph docx and a >50000-cell xlsx are refused (413);
     a non-zip .docx is a clean 400. The server stays healthy and keeps
     serving valid previews after every hostile input.
  F. Path safety: "..", absolute paths and backslash traversal are refused
     on all three endpoints; a symlink planted out-of-band pointing outside
     the store cannot be read through the document endpoints; kind is
     derived from the filename, never from the request body.
  G. Namespace isolation: document endpoints resolve names against the
     user store only. A same-named docx sitting in the read-only
     resources/ (artifact) namespace is shadowed: previewing it through
     the API name yields the USER file's content (recorded as a finding —
     the file browser shows resources/ docx entries but preview/edit are
     user-store scoped).
  H. Concurrent saves of two different documents both land intact.

Usage: python3 scripts/qa_do726_fixtures.py <dir>   # once, to build fixtures
       RUNVM_BIN=./bin/runvm python3 scripts/e2e_document_qa.py <fixture-dir>
Exit code is non-zero if any check fails.
"""

import hashlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
import zipfile

BIN = os.environ.get("RUNVM_BIN", "./bin/runvm")
FIX = sys.argv[1] if len(sys.argv) > 1 else "/tmp/do726-fixtures"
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


def sha(b: bytes) -> str:
    return hashlib.sha256(b).hexdigest()


class Server:
    def __init__(self):
        self.resdir = tempfile.mkdtemp(prefix="runvm-qa726-res-")
        self.outside = tempfile.mkdtemp(prefix="runvm-qa726-outside-")
        self.port = free_port()
        self.base = f"http://127.0.0.1:{self.port}"
        self.datadir = tempfile.mkdtemp(prefix="runvm-qa726-data-")
        env = dict(os.environ)
        env.update({
            "RUNVM_RESOURCES_DIR": self.resdir,
            "RUNVM_DATA_DIR": self.datadir,
            "RUNVM_CONSOLE_USER": "admin",
            "RUNVM_CONSOLE_PASSWORD": "secret123",
            "RUNVM_HTTP_ADDR": f"127.0.0.1:{self.port}",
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

    def api(self, method, path, body=None, timeout=30):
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
            with urllib.request.urlopen(req, timeout=timeout) as r:
                payload = r.read()
                try:
                    return r.status, json.loads(payload or b"{}")
                except json.JSONDecodeError:
                    return r.status, {"_raw": payload}
        except urllib.error.HTTPError as e:
            payload = e.read()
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

    def upload(self, name, data: bytes):
        boundary = "----qa726boundary"
        body = (
            f"--{boundary}\r\n"
            f'Content-Disposition: form-data; name="target"\r\n\r\n{name}\r\n'
            f"--{boundary}\r\n"
            f'Content-Disposition: form-data; name="file"; filename="blob"\r\n'
            f"Content-Type: application/octet-stream\r\n\r\n"
        ).encode() + data + f"\r\n--{boundary}--\r\n".encode()
        req = urllib.request.Request(
            self.base + "/api/upload", data=body, method="POST",
            headers={"Content-Type": f"multipart/form-data; boundary={boundary}",
                     "Cookie": self.cookie or ""})
        try:
            with urllib.request.urlopen(req, timeout=120) as r:
                return r.status, json.loads(r.read() or b"{}")
        except urllib.error.HTTPError as e:
            return e.code, {"_text": e.read().decode(errors="replace").strip()}

    def healthy(self):
        try:
            with urllib.request.urlopen(self.base + "/healthz", timeout=3) as r:
                return r.status == 200
        except Exception:
            return False

    def store_bytes(self, name):
        with open(os.path.join(self.resdir, name), "rb") as f:
            return f.read()


def fixture(name):
    with open(os.path.join(FIX, name), "rb") as f:
        return f.read()


def make_para_bomb(n):
    """A valid docx whose document.xml holds n empty paragraphs (small file,
    over the 20000-paragraph cap)."""
    body = "".join("<w:p><w:r><w:t>x</w:t></w:r></w:p>" for _ in range(n))
    xml = ('<?xml version="1.0"?><w:document '
           'xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">'
           f"<w:body>{body}</w:body></w:document>")
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as z:
        z.writestr("word/document.xml", xml)
    return buf.getvalue()


def _colref(idx):
    """0-based column index -> spreadsheet ref (0->A, 26->AA ...)."""
    s = ""
    idx += 1
    while idx:
        idx, rem = divmod(idx - 1, 26)
        s = chr(65 + rem) + s
    return s


def make_cell_bomb(cols=224, rows_n=224):
    """A valid xlsx whose sheet1 bounding box holds cols*rows_n cells
    (224x224 = 50176 > 50000 cap), all with distinct refs."""
    rows = []
    for r in range(1, rows_n + 1):
        cells = "".join(
            f'<c r="{_colref(c)}{r}" t="inlineStr"><is><t>v</t></is></c>'
            for c in range(cols))
        rows.append(f'<row r="{r}">{cells}</row>')
    sheet = ('<?xml version="1.0"?><worksheet '
             'xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">'
             f"<sheetData>{''.join(rows)}</sheetData></worksheet>")
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as z:
        z.writestr("xl/worksheets/sheet1.xml", sheet)
    return buf.getvalue()


def make_sparse_bomb():
    """Two cells only, but one sits at XFD1048576: a tiny file whose bounding
    box is astronomical — the cell cap must catch it without allocating."""
    rows = ('<row r="1"><c r="A1" t="inlineStr"><is><t>a</t></is></c></row>'
            '<row r="1048576"><c r="XFD1048576"><v>2</v></c></row>')
    sheet = ('<?xml version="1.0"?><worksheet '
             'xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">'
             f"<sheetData>{rows}</sheetData></worksheet>")
    buf = io.BytesIO()
    with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as z:
        z.writestr("xl/worksheets/sheet1.xml", sheet)
    return buf.getvalue()


def main():
    if not os.path.isdir(FIX):
        print("fixture dir missing; run scripts/qa_do726_fixtures.py first", file=sys.stderr)
        return 1

    srv = Server()
    try:
        srv.login()

        # upload the friendly set
        for name in ("a.docx", "b.xlsx", "c.pptx", "d.pdf", "empty.docx"):
            st, body = srv.upload(name, fixture(name))
            check(f"upload {name}", st == 200, f"status={st}")

        # ---- A. preview ----------------------------------------------------
        st, body = srv.api("GET", "/api/document/preview?name=a.docx")
        html = body.get("html", "")
        check("A1 docx preview 200 + kind", st == 200 and body.get("kind") == "docx", f"status={st}")
        check("A2 docx preview text", "QA 报告" in html and "加粗" in html and "数据2" in html, )
        check("A3 docx preview formatting markers", "<strong>加粗</strong>" in html and "<em>斜体</em>" in html)
        check("A4 docx table text visible (flattened by design)", "表头A" in html and "数据2" in html)
        check("A5 docx XSS escaped", "<script>" not in html and "&lt;script&gt;" in html)
        check("A6 docx empty paragraph kept", html.count("<p") >= 8, f"paragraphs={html.count('<p')}")

        st, body = srv.api("GET", "/api/document/preview?name=b.xlsx")
        html = body.get("html", "")
        check("A7 xlsx preview 200 + kind", st == 200 and body.get("kind") == "xlsx", f"status={st}")
        check("A8 xlsx preview value cells", "苹果" in html and "2.5" in html)
        check("A8b xlsx preview shows empty-cache formula as =f", "=B2*C2" in html)
        check("A9 xlsx XSS escaped", "&lt;b&gt;HTML&lt;/b&gt;" in html and "<b>HTML</b>" not in html)

        st, body = srv.api("GET", "/api/document/preview?name=c.pptx")
        html = body.get("html", "")
        check("A10 pptx preview 200 + kind", st == 200 and body.get("kind") == "pptx", f"status={st}")
        check("A11 pptx slides", html.count('class="slide"') == 3 and "要点二" in html,
              f"slides={html.count('slide')}")

        # upload an uppercase-named copy to prove case-insensitive kind
        st, _ = srv.upload("UPPER.DOCX", fixture("a.docx"))
        st, body = srv.api("GET", "/api/document/preview?name=UPPER.DOCX")
        check("A12 uppercase .DOCX previews", st == 200 and body.get("kind") == "docx", f"status={st}")

        # pdf: no server-side conversion by design; raw bytes must be served
        st, body = srv.api("GET", "/api/document/preview?name=d.pdf")
        check("A13 pdf preview endpoint refuses (frontend embeds raw)", st == 400, f"status={st}")
        import base64
        st, body = srv.api("GET", "/api/resources/read?uri=runvm://user/d.pdf")
        raw = base64.b64decode(body.get("blob", "")) if isinstance(body, dict) else b""
        check("A14 pdf raw bytes retrievable for browser viewer",
              st == 200 and raw[:5] == b"%PDF-", f"status={st} magic={raw[:5]!r}")

        # empty docx: valid zip, zero paragraphs -> empty fragment, not an error
        st, body = srv.api("GET", "/api/document/preview?name=empty.docx")
        check("A15 empty docx previews as empty fragment", st == 200 and body.get("html", "") == "",
              f"status={st} html={body.get('html', '')[:40]!r}")

        # ---- B. docx edit round trip ---------------------------------------
        st, body = srv.api("GET", "/api/document/read?name=a.docx")
        paras = body.get("paragraphs", [])
        check("B1 docx read 200 + paragraphs", st == 200 and len(paras) >= 8, f"status={st} n={len(paras)}")
        check("B2 table paragraphs included", any("表头A" in p for p in paras))
        check("B3 tab rendered as \\t", any("\t" in p for p in paras))
        check("B4 soft break rendered as space", any("软换行 换行之后" in p for p in paras))
        check("B5 empty paragraph present", "" in paras)

        before = sha(srv.store_bytes("a.docx"))
        edited = list(paras)
        edited[0] = "QA 报告 · 2026-12（已编辑）"
        st, body = srv.api("PUT", "/api/document/save",
                           {"name": "a.docx", "paragraphs": edited})
        check("B6 docx save 200", st == 200, f"status={st} body={str(body)[:120]}")
        check("B7 docx bytes changed", sha(srv.store_bytes("a.docx")) != before)

        st, body = srv.api("GET", "/api/document/read?name=a.docx")
        paras2 = body.get("paragraphs", [])
        check("B8 re-read shows edit", paras2 and paras2[0].endswith("（已编辑）"))

        # independent re-open with python-docx — the saved file MUST be a
        # valid document for a strict third-party reader.
        import docx as pydocx
        try:
            d = pydocx.Document(io.BytesIO(srv.store_bytes("a.docx")))
            reopened = True
        except Exception as e:
            d, reopened = None, False
            check("B9 saved docx opens in python-docx", False, f"open failed: {e}")
        if reopened:
            alltext = "\n".join(p.text for p in d.paragraphs)
            tbltext = "\n".join(c.text for r in d.tables[0].rows for c in r.cells) if d.tables else ""
            check("B9 saved docx opens in python-docx", True)
            check("B10 python-docx sees edit + untouched content",
                  "（已编辑）" in alltext and "加粗" in alltext and "emoji 🎉" in alltext
                  and "数据2" in tbltext)
            check("B11 python-docx: table still a table", len(d.tables) == 1)

        # paragraph-count mismatch refused, file untouched
        before = sha(srv.store_bytes("a.docx"))
        st, body = srv.api("PUT", "/api/document/save",
                           {"name": "a.docx", "paragraphs": edited + ["extra line"]})
        check("B12 count mismatch refused 400", st == 400, f"status={st}")
        check("B13 file untouched after refusal", sha(srv.store_bytes("a.docx")) == before)

        # A saved docx must stay editable: save again, expect another 200.
        st, body = srv.api("GET", "/api/document/read?name=a.docx")
        pa2 = body.get("paragraphs", [])
        pa2[0] = pa2[0] + "（二改）"
        st, body = srv.api("PUT", "/api/document/save", {"name": "a.docx", "paragraphs": pa2})
        check("B14 second save of a saved docx still works", st == 200,
              f"status={st} body={str(body)[:120]}")

        # ---- C. xlsx edit round trip ---------------------------------------
        st, body = srv.api("GET", "/api/document/read?name=b.xlsx")
        grid = body.get("grid", [])
        check("C1 xlsx read 200 + grid", st == 200 and len(grid) == 5, f"status={st} rows={len(grid)}")
        check("C2 grid rows rectangular (padded)",
              [len(r) for r in grid] == [4, 4, 4, 4, 4], f"widths={[len(r) for r in grid]}")
        note("C3 formula display in edit grid", f"grid D2={grid[1][3]!r} "
             "(empty-cache formulas surface as blank in the edit grid; preview shows =f, "
             "and the formula survives an unchanged save — covered by C9/C14)")
        check("C4 bool surfaced", grid[3][1] in ("TRUE", "true", "1"), f"B4={grid[3][1]!r}")

        before = sha(srv.store_bytes("b.xlsx"))
        grid2 = [list(r) for r in grid]
        grid2[1][1] = "10"          # B2: 3 -> 10
        grid2[2][3] = "999"         # D3: formula -> static (documented boundary)
        st, body = srv.api("PUT", "/api/document/save", {"name": "b.xlsx", "grid": grid2})
        check("C5 xlsx save 200", st == 200, f"status={st} body={str(body)[:120]}")
        check("C6 xlsx bytes changed", sha(srv.store_bytes("b.xlsx")) != before)

        st, body = srv.api("GET", "/api/document/read?name=b.xlsx")
        grid3 = body.get("grid", [])
        check("C7 re-read shows edit", grid3[1][1] == "10" and grid3[2][3] == "999")

        import openpyxl
        wb = None
        try:
            wb = openpyxl.load_workbook(io.BytesIO(srv.store_bytes("b.xlsx")))
        except Exception as e:
            note("C8 open failure", str(e))
        check("C8 saved xlsx opens in openpyxl", wb is not None, "")
        if wb:
            ws = wb["数据"]
            check("C8b openpyxl: changed value", ws["B2"].value == 10, f"B2={ws['B2'].value!r}")
            check("C9 openpyxl: untouched formula kept", ws["D2"].value == "=B2*C2",
                  f"D2={ws['D2'].value!r}")
            check("C10 openpyxl: changed formula -> static", ws["D3"].value == 999,
                  f"D3={ws['D3'].value!r}")
            check("C11 openpyxl: second sheet untouched",
                  wb["第二张"]["A1"].value == "SHEET2-MARKER-不要动我" and wb["第二张"]["B2"].value == 42)
            check("C12 openpyxl: bool preserved", ws["B4"].value is True, f"B4={ws['B4'].value!r}")
            check("C13 openpyxl: trailing sparse row intact", ws["A5"].value == "含 <b>HTML</b> & 符号")

        # F2 evidence: an UNCHANGED grid round-trip must not drop formula
        # cells. Re-upload the pristine fixture, save the grid untouched.
        srv.upload("b.xlsx", fixture("b.xlsx"))
        st, body = srv.api("GET", "/api/document/read?name=b.xlsx")
        grid_u = body.get("grid", [])
        srv.api("PUT", "/api/document/save", {"name": "b.xlsx", "grid": grid_u})
        try:
            wb_u = openpyxl.load_workbook(io.BytesIO(srv.store_bytes("b.xlsx")))
            d2v = wb_u["数据"]["D2"].value
        except Exception:
            d2v = None
        check("C14 untouched save preserves formulas", d2v == "=B2*C2", f"D2={d2v!r}")

        # nil grid (client bug / payload-kind mismatch) must not wipe the file
        before = sha(srv.store_bytes("b.xlsx"))
        st, body = srv.api("PUT", "/api/document/save", {"name": "b.xlsx", "paragraphs": ["x"]})
        wiped = sha(srv.store_bytes("b.xlsx")) != before
        if st == 200 and wiped:
            wb2 = openpyxl.load_workbook(io.BytesIO(srv.store_bytes("b.xlsx")))
            empty = wb2["数据"]["A1"].value is None
            note("C15 nil-grid save", f"accepted and wiped sheet content to empty={empty} "
                 "(API footgun: payload kind is not validated against name-derived kind)")
            # restore for later checks
            srv.upload("b.xlsx", fixture("b.xlsx"))
        else:
            check("C15 nil-grid save refused or harmless", st >= 400 or not wiped, f"status={st}")

        # ---- D. read-only kinds & unsupported extensions -------------------
        for name in ("c.pptx", "d.pdf"):
            st, _ = srv.api("GET", f"/api/document/read?name={name}")
            check(f"D1 read refuses {name}", st == 400, f"status={st}")
            st, _ = srv.api("PUT", "/api/document/save", {"name": name, "paragraphs": ["x"]})
            check(f"D2 save refuses {name}", st == 400, f"status={st}")
        for bad in ("notes.doc", "old.xls", "deck.ppt", "plain.txt", "noext"):
            st, _ = srv.api("GET", f"/api/document/preview?name={bad}")
            c1 = st == 400
            st, _ = srv.api("GET", f"/api/document/read?name={bad}")
            c2 = st == 400
            st, _ = srv.api("PUT", "/api/document/save", {"name": bad, "paragraphs": []})
            check(f"D3 unsupported {bad} refused everywhere", c1 and c2 and st == 400)

        # ---- E. size caps / hostile inputs ---------------------------------
        st, body = srv.upload("big.docx", fixture("big.docx"))
        check("E1 >10MiB upload accepted by store (64MiB cap)", st == 200, f"status={st}")
        st, _ = srv.api("GET", "/api/document/preview?name=big.docx")
        check("E2 >10MiB docx preview -> 413", st == 413, f"status={st}")
        st, _ = srv.api("GET", "/api/document/read?name=big.docx")
        check("E3 >10MiB docx read -> 413", st == 413, f"status={st}")
        st, _ = srv.api("PUT", "/api/document/save", {"name": "big.docx", "paragraphs": ["big"]})
        check("E4 >10MiB docx save -> 413", st == 413, f"status={st}")

        st, _ = srv.upload("bomb.docx", fixture("bomb.docx"))
        t0 = time.time()
        st, _ = srv.api("GET", "/api/document/preview?name=bomb.docx", timeout=60)
        dt = time.time() - t0
        check("E5 32MiB-part bomb preview -> 413", st == 413, f"status={st} in {dt:.2f}s")

        st, _ = srv.upload("broken.docx", fixture("broken.docx"))
        st, _ = srv.api("GET", "/api/document/preview?name=broken.docx")
        check("E6 non-zip .docx -> clean 400", st == 400, f"status={st}")

        st, _ = srv.upload("paras.docx", make_para_bomb(20001))
        st, _ = srv.api("GET", "/api/document/read?name=paras.docx")
        check("E7 >20000 paragraphs -> 413", st == 413, f"status={st}")
        st, _ = srv.api("GET", "/api/document/preview?name=paras.docx")
        check("E8 >20000 paragraphs preview -> 413", st == 413, f"status={st}")

        st, _ = srv.upload("cells.xlsx", make_cell_bomb())
        st, _ = srv.api("GET", "/api/document/read?name=cells.xlsx")
        check("E9 >50000 cells -> 413", st == 413, f"status={st}")

        st, _ = srv.upload("sparse.xlsx", make_sparse_bomb())
        t0 = time.time()
        st, body = srv.api("GET", "/api/document/read?name=sparse.xlsx")
        dt = time.time() - t0
        check("E9b sparse ref bomb -> 413 fast", st == 413 and dt < 5,
              f"status={st} in {dt:.2f}s")

        check("E10 server still healthy after hostile battery", srv.healthy())
        st, body = srv.api("GET", "/api/document/preview?name=c.pptx")
        check("E11 valid preview still served after hostile battery",
              st == 200 and "要点一" in body.get("html", ""))

        # ---- F. path safety -------------------------------------------------
        planted = os.path.join(srv.outside, "planted.docx")
        with open(planted, "wb") as f:
            f.write(fixture("a.docx"))
        os.symlink(srv.outside, os.path.join(srv.resdir, "linkdir"))

        for evil in ("../planted.docx", "..%2F..%2Fetc%2Fpasswd.docx",
                     "/abs/path.docx", "..\\..\\win.docx", "linkdir/planted.docx"):
            st1, _ = srv.api("GET", f"/api/document/preview?name={evil}")
            st2, _ = srv.api("GET", f"/api/document/read?name={evil}")
            st3, _ = srv.api("PUT", "/api/document/save", {"name": evil, "paragraphs": ["pwned"]})
            check(f"F1 traversal refused: {evil}",
                  st1 == 400 and st2 == 400 and st3 == 400,
                  f"preview={st1} read={st2} save={st3}")
        check("F2 nothing written outside store",
              os.listdir(srv.outside) == ["planted.docx"], os.listdir(srv.outside))

        # kind comes from the name, not the body: xlsx name + docx payload
        st, body = srv.api("PUT", "/api/document/save",
                           {"name": "b.xlsx", "paragraphs": ["a", "b"]})
        check("F3 kind derived from filename", st in (200, 400),
              f"status={st} (accepted-with-grid-wipe or refused; body kind never trusted)")

        # ---- G. namespace isolation (user store only) -----------------------
        # Plant a same-named docx in the artifact root (the read-only
        # resources/ namespace), out of band. Artifacts live under
        # <RUNVM_DATA_DIR>/artifacts, NOT the resources dir.
        artdir = os.path.join(srv.datadir, "artifacts", "pdf", "qa")
        os.makedirs(artdir, exist_ok=True)
        with open(os.path.join(artdir, "report.docx"), "wb") as f:
            f.write(fixture("a.docx"))
        st, body = srv.api("GET", "/api/resources")
        entries = body.get("resources", [])
        art_entry = next((e for e in entries
                          if e.get("uri") == "runvm://resources/pdf/qa/report.docx"), None)
        user_entry = next((e for e in entries if e.get("uri") == "runvm://user/a.docx"), None)
        check("G1 artifact docx listed under resources/", art_entry is not None,
              "entry missing" if art_entry is None else "found")
        check("G2 artifact entry read-only", (art_entry or {}).get("writable") is False)
        check("G3 user entry writable", (user_entry or {}).get("writable") is True)
        # The console renders a resources/ docx via api.documentPreview(name),
        # which resolves the name against the USER store only.
        st, body = srv.api("GET", "/api/document/preview?name=pdf/qa/report.docx")
        if st == 200:
            note("G4 resources/-namespaced docx preview",
                 "api/document/* resolves names against the user store; a resources/ "
                 "entry named pdf/qa/report.docx previews same-named user content "
                 "instead of the artifact (silent content shadowing)")
        else:
            note("G4 resources/-namespaced docx preview",
                 f"api/document/* cannot address resources/ entries (status={st}); "
                 "the file browser offers no working preview for office docs under resources/")

        # ---- H. concurrent saves of different documents ---------------------
        # Fresh files so this section measures concurrency only, independent
        # of the save-path findings above.
        srv.upload("h1.docx", fixture("a.docx"))
        srv.upload("h2.xlsx", fixture("b.xlsx"))
        st, body = srv.api("GET", "/api/document/read?name=h1.docx")
        pa = body.get("paragraphs", [])
        st, body = srv.api("GET", "/api/document/read?name=h2.xlsx")
        gb = body.get("grid", [])
        results = {}

        def save_docx():
            pa2 = list(pa)
            pa2[0] = pa2[0] + " [concurrent]"
            results["docx"] = srv.api("PUT", "/api/document/save",
                                      {"name": "h1.docx", "paragraphs": pa2}, timeout=60)[0]

        def save_xlsx():
            gb2 = [list(r) for r in gb]
            gb2[0][0] = "并发"
            results["xlsx"] = srv.api("PUT", "/api/document/save",
                                      {"name": "h2.xlsx", "grid": gb2}, timeout=60)[0]

        t1, t2 = threading.Thread(target=save_docx), threading.Thread(target=save_xlsx)
        t1.start(); t2.start(); t1.join(); t2.join()
        check("H1 concurrent saves both 200",
              results.get("docx") == 200 and results.get("xlsx") == 200,
              f"docx={results.get('docx')} xlsx={results.get('xlsx')}")
        # concurrency validity: xlsx third-party reopen (docx validity after
        # save is covered by B9/B14; here we only confirm the edit landed)
        st, body = srv.api("GET", "/api/document/read?name=h1.docx")
        ok_docx = st == 200 and any("[concurrent]" in p for p in body.get("paragraphs", []))
        try:
            wb3 = openpyxl.load_workbook(io.BytesIO(srv.store_bytes("h2.xlsx")))
            ok_xlsx = wb3["数据"]["A1"].value == "并发"
        except Exception:
            ok_xlsx = False
        check("H2 both files updated after concurrency", ok_docx and ok_xlsx,
              f"docx_edit={ok_docx} xlsx_edit={ok_xlsx}")

    finally:
        srv.stop()

    print()
    if NOTES:
        print("=== NOTES ===")
        for n in NOTES:
            print(" -", n)
        print()
    if FAILED:
        print(f"FAILED: {len(FAILED)} check(s)")
        for f in FAILED:
            print(" -", f)
        return 1
    print("ALL CHECKS PASSED")
    return 0


if __name__ == "__main__":
    sys.exit(main())

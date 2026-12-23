#!/usr/bin/env python3
"""TO independent fixture generator for DO-726 (document preview + edit).

Generates the office documents used by e2e_document_qa.py with third-party
producers (python-docx / openpyxl / python-pptx / reportlab) — deliberately
NOT the dev's own Go writer, so the round-trip is validated across two
independent implementations.

Usage: python3 scripts/qa_do726_fixtures.py <outdir>
"""
import io
import os
import sys
import zipfile

import docx
import docx.shared
import openpyxl
import pptx
import pptx.util
from reportlab.pdfgen import canvas
from reportlab.lib.pagesizes import A4

out = sys.argv[1]
os.makedirs(out, exist_ok=True)

# --- a.docx: paragraphs with formatting, a table, tab, line break, XSS text --
d = docx.Document()
d.add_heading("QA 报告 · 2026-12", level=1)
p = d.add_paragraph()
p.add_run("第一段：普通文本，含 ")
b = p.add_run("加粗")
b.bold = True
p.add_run(" 与 ")
i = p.add_run("斜体")
i.italic = True
p.add_run("。")
d.add_paragraph("第二段：包含 <script>alert('xss')</script> 与 & < > 特殊字符")
p3 = d.add_paragraph()
p3.add_run("第三段：制表符")
p3.add_run().add_tab()
p3.add_run("之后")
p4 = d.add_paragraph()
p4.add_run("第四段：软换行")
p4.add_run().add_break()
p4.add_run("换行之后")
tbl = d.add_table(rows=2, cols=2)
tbl.cell(0, 0).text = "表头A"
tbl.cell(0, 1).text = "表头B"
tbl.cell(1, 0).text = "数据1"
tbl.cell(1, 1).text = "数据2"
d.add_paragraph("")  # empty paragraph
d.add_paragraph("表格之后的段落 emoji 🎉")
d.save(os.path.join(out, "a.docx"))

# --- b.xlsx: two sheets; sheet1 mixed types + formula; sheet2 marker --------
wb = openpyxl.Workbook()
ws = wb.active
ws.title = "数据"
ws["A1"] = "名称"
ws["B1"] = "数量"
ws["C1"] = "单价"
ws["D1"] = "合计"
ws["A2"] = "苹果"
ws["B2"] = 3
ws["C2"] = 2.5
ws["D2"] = "=B2*C2"
ws["A3"] = "香蕉"
ws["B3"] = 5
ws["C3"] = 1.2
ws["D3"] = "=B3*C3"
ws["A4"] = "备注"
ws["B4"] = True
ws["A5"] = "含 <b>HTML</b> & 符号"
ws2 = wb.create_sheet("第二张")
ws2["A1"] = "SHEET2-MARKER-不要动我"
ws2["B2"] = 42
wb.save(os.path.join(out, "b.xlsx"))

# --- c.pptx: three slides ----------------------------------------------------
prs = pptx.Presentation()
for idx, (title, body) in enumerate([
    ("封面：runvm 季度汇报", "2026 Q4"),
    ("要点一", "控制台调整全部上线"),
    ("要点二", "文档预览支持 word/excel/ppt/pdf"),
]):
    slide = prs.slides.add_slide(prs.slide_layouts[1])
    slide.shapes.title.text = title
    slide.placeholders[1].text = body
prs.save(os.path.join(out, "c.pptx"))

# --- d.pdf: simple real pdf --------------------------------------------------
buf = io.BytesIO()
cv = canvas.Canvas(buf, pagesize=A4)
cv.drawString(72, 800, "runvm QA pdf fixture - page one")
cv.drawString(72, 780, "DO-726 preview acceptance")
cv.showPage()
cv.drawString(72, 800, "page two")
cv.save()
with open(os.path.join(out, "d.pdf"), "wb") as f:
    f.write(buf.getvalue())

# --- big.docx: >10 MiB compressed (random bytes embedded) --------------------
with zipfile.ZipFile(os.path.join(out, "big.docx"), "w", zipfile.ZIP_DEFLATED) as z:
    z.writestr("word/document.xml", '<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>big</w:t></w:r></w:p></w:body></w:document>')
    z.writestr("word/media/random.bin", os.urandom(11 * 1024 * 1024))

# --- bomb.docx: tiny zip, document.xml decompresses > 32 MiB ------------------
with zipfile.ZipFile(os.path.join(out, "bomb.docx"), "w", zipfile.ZIP_DEFLATED) as z:
    payload = ('<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:r><w:t>'
               + "A" * (33 * 1024 * 1024)
               + "</w:t></w:r></w:p></w:body></w:document>")
    z.writestr("word/document.xml", payload)

# --- broken.docx: not a zip at all -------------------------------------------
with open(os.path.join(out, "broken.docx"), "wb") as f:
    f.write(b"this is not a zip container at all" * 8)

# --- empty.docx: real producer, zero paragraphs ------------------------------
d2 = docx.Document()
d2.save(os.path.join(out, "empty.docx"))

# --- evilname.docx via traversal attempt is handled in the QA script ---------

print("fixtures written to", out)
for n in sorted(os.listdir(out)):
    print(f"  {n:14s} {os.path.getsize(os.path.join(out, n)):>10d} bytes")

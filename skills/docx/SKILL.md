---
name: docx
description: Use this skill whenever creating, editing, or extracting content from Microsoft Word (.docx) files in the workspace — such as SRE incident reports, handover docs, architecture specs, or reading user-uploaded .docx documents. Uses python-docx with CJK-safe font bindings and table column guards.
---

# Word Document (.docx) Creation & Extraction

## Reading Uploaded or Existing `.docx`

Use `python-docx` to extract paragraphs and tables in reading order:

```python
from docx import Document

doc = Document("./input.docx")
for i, p in enumerate(doc.paragraphs):
    if p.text.strip():
        print(f"[{p.style.name}] {p.text}")
for ti, tbl in enumerate(doc.tables):
    print(f"--- Table {ti} ---")
    for row in tbl.rows:
        print(" | ".join(c.text.replace("\n", " ").strip() for c in row.cells))
```

## Creating Professional `.docx` Reports (`python-docx`)

### Key Rules

1. Write outputs strictly inside the workspace cwd (e.g. `./incident_report.docx`).
2. **Restricted scope fallback**: When `Bash` is unavailable in a restricted user scope, explain the boundary and deliver a structured `./incident_report.md` instead of attempting shell Python generation.
3. Explicitly bind both ASCII and East Asian (`w:eastAsia`) fonts so Word / WPS renders mixed Chinese + monospace code/IPs cleanly without falling back to mismatched serif fonts.
4. Configure A4 margins, explicit column widths (`autofit = False`), `cantSplit` on table rows, and `tblHeader` on header rows so multi-page tables repeat headers cleanly.
5. For KubeZhiwei incident/inspection Word deliverables, organize with an executive KPI summary table (cluster, severity, SLO impact, root cause, owner) followed by timeline, evidence table, and prioritized P0/P1/P2 action items.

### Reusable CJK + Table Starter Pattern

```python
from docx import Document
from docx.shared import Cm, Pt, RGBColor
from docx.oxml import OxmlElement
from docx.oxml.ns import qn

def create_kubea_doc() -> Document:
    doc = Document()
    sec = doc.sections[0]
    sec.page_width, sec.page_height = Cm(21.0), Cm(29.7)  # A4
    sec.top_margin = sec.bottom_margin = Cm(2.0)
    sec.left_margin = sec.right_margin = Cm(2.2)

    normal = doc.styles["Normal"]
    normal.font.name = "DejaVu Sans"
    normal.font.size = Pt(10.5)
    normal.font.color.rgb = RGBColor(0x1E, 0x29, 0x3B)
    rpr = normal.element.get_or_add_rPr()
    rfonts = rpr.get_or_add_rFonts()
    rfonts.set(qn("w:eastAsia"), "微软雅黑")
    return doc

def style_table_header(row, hex_bg="EFF6FF"):
    tr_pr = row._tr.get_or_add_trPr()
    tr_pr.append(OxmlElement("w:tblHeader"))
    tr_pr.append(OxmlElement("w:cantSplit"))
    for cell in row.cells:
        tc_pr = cell._tc.get_or_add_tcPr()
        shd = OxmlElement("w:shd")
        shd.set(qn("w:val"), "clear")
        shd.set(qn("w:color"), "auto")
        shd.set(qn("w:fill"), hex_bg)
        tc_pr.append(shd)
```

## Verification

After saving `.docx`, re-open it with `Document("./out.docx")` in Python to verify paragraph count, table row/cell counts, and non-empty rendered text.

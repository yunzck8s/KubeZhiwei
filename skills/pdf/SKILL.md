---
name: pdf
description: Use this skill whenever generating, reading, merging, or analyzing PDF files in the workspace — especially Chinese/bilingual SRE inspection reports, incident postmortems, SLA summaries, or extracting text/tables from uploaded PDFs. Enforces UTF-8 CJK fonts (WeasyPrint + WenQuanYi) and bans STSong-Light CIDFont so Chinese/ASCII text never overlaps or clips.
---

# PDF Creation, Inspection & Verification

## Hard Rules (Container Environment)

1. **Workspace relative output only**: Write output files strictly inside current working directory using relative paths (e.g. `./report.pdf`), never `/tmp` or `/app/data/...`.
2. **Restricted scope fallback**: If the current user/session lacks `Bash` permission (non-superadmin restricted scope), do NOT attempt shell Python execution; explain the permission boundary clearly and fall back to structured Markdown (`./report.md`).
3. **BANNED — `STSong-Light` CIDFont**: In ReportLab, registering `UnicodeCIDFont('STSong-Light')` treats ASCII digits/letters (`CPU 95%`, `2026-11-27`) as full-width CID glyphs or breaks `Paragraph` wrapping, causing severe character overlap and right-margin clipping. **NEVER use `STSong-Light`**.
4. **Always embed real TTF/TTC system fonts** (pre-installed in sidecar):
   - `"WenQuanYi Micro Hei"` (`/usr/share/fonts/truetype/wqy/wqy-microhei.ttc`)
   - `"WenQuanYi Zen Hei"` (`/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc`)
   - `"DejaVu Sans"`, `"DejaVu Sans Mono"` (`/usr/share/fonts/truetype/dejavu/`)

## Workflow 1: Generate Report PDF (Preferred — HTML/CSS + WeasyPrint)

For multi-section KubeZhiwei reports (diagnosis summaries, SLA/audit exports, architecture proposals), write clean semantic HTML with `@page` print CSS and render with **WeasyPrint**:

```python
from weasyprint import HTML

html_content = """<!DOCTYPE html>
<html lang="zh-CN">
<head>
<meta charset="utf-8" />
<style>
  @page {
    size: A4;
    margin: 18mm 16mm 18mm 16mm;
    @top-right { content: "KubeZhiwei 运维诊断报告"; font-size: 9pt; color: #64748b; }
    @bottom-center { content: "第 " counter(page) " 页 / 共 " counter(pages) " 页"; font-size: 9pt; color: #64748b; }
  }
  body {
    font-family: "WenQuanYi Micro Hei", "WenQuanYi Zen Hei", "DejaVu Sans", sans-serif;
    font-size: 10pt;
    line-height: 1.6;
    color: #1e293b;
  }
  code, pre {
    font-family: "DejaVu Sans Mono", "WenQuanYi Micro Hei", monospace;
    font-size: 8.5pt;
    white-space: pre-wrap;
    word-break: break-all;
  }
  table { width: 100%; border-collapse: collapse; table-layout: fixed; margin: 10px 0; }
  th, td {
    border: 1px solid #cbd5e1;
    padding: 6px 8px;
    text-align: left;
    vertical-align: top;
    overflow-wrap: anywhere;
    word-break: break-word;
  }
  th { background: #f1f5f9; font-weight: 600; }
  h1, h2, h3 { break-after: avoid; color: #0f172a; }
  tr, .card { break-inside: avoid; }
</style>
</head>
<body>
  <!-- report content -->
</body>
</html>
"""

HTML(string=html_content, base_url=".").write_pdf("./report.pdf")
```

### Layout Safety Checklist for HTML -> WeasyPrint

- Never use external CDN links (`fonts.googleapis.com`, Tailwind CDN, ECharts CDN); containers run air-gapped.
- Always set `table-layout: fixed; width: 100%;` and `overflow-wrap: anywhere;` on table cells so long pod names, URLs, or IPs never overflow the page edge.
- Never place fixed-width large SVG/canvas without `max-width: 100%; height: auto;`.

## Workflow 2: Programmatic PDF via ReportLab (When Needed)

If using `reportlab`, register a `.ttc`/`.ttf` font explicitly (`subfontIndex=0` for `.ttc`):

```python
from reportlab.pdfbase import pdfmetrics
from reportlab.pdfbase.ttfonts import TTFont
from reportlab.lib.styles import ParagraphStyle
from reportlab.platypus import Paragraph

pdfmetrics.registerFont(TTFont("WQY", "/usr/share/fonts/truetype/wqy/wqy-microhei.ttc", subfontIndex=0))
body_style = ParagraphStyle("BodyCJK", fontName="WQY", fontSize=10, leading=15, wordWrap="CJK")
```

Remember: `Paragraph(..., body_style)` wraps long strings; raw `canvas.drawString()` does **not** wrap and clips off the right edge!

## Workflow 3: Read, Merge & Split PDFs

- **Extract text & layout**: `pdfplumber` (best for tables: `page.extract_tables()`) or `pdftotext -layout input.pdf -`.
- **Page count / merge / split**: `pypdf` (`PdfReader`, `PdfWriter`).

## Mandatory Post-Generation Verification

After creating any PDF, ALWAYS verify before returning it to the user:

```bash
pdfinfo ./report.pdf
pdftotext ./report.pdf - | head -n 40
# Optional visual page check when layout density is high:
pdftoppm -png -r 150 ./report.pdf ./_preview_page
```

Remove temporary `./_preview_page*.png` files if you only rendered them for self-checking.

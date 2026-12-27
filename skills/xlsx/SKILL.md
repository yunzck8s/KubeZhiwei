---
name: xlsx
description: Use this skill whenever creating, modifying, or analyzing Excel (.xlsx) spreadsheets — such as pod resource inventories, node capacity audits, SLA metrics exports, cost/utilization sheets, or multi-sheet reconciliation workbooks. Enforces live Excel formulas rather than hardcoded totals, explicit column widths, and formatted tables.
---

# Excel (.xlsx) Engineering & Data Analysis

## Reading & Analyzing Spreadsheets

- Use `openpyxl.load_workbook("./file.xlsx", data_only=True)` when reading cached calculated values, and `data_only=False` when inspecting formulas.

## Creating Polished Workbooks (`openpyxl`)

### Key Rules

1. **Formulas over hardcoded aggregates**: Always use Excel formulas (`=SUM(C2:C50)`, `=AVERAGE(...)`, `=IFERROR(...)`) for totals, averages, percentages, and cross-sheet summaries instead of pre-computing numbers in Python.
2. **Never leave default narrow columns**: Auto-calculate column widths from header + cell display length (counting CJK characters as width `2`, capped reasonably e.g. max `48`) + padding, and enable `wrap_text=True` for multi-line descriptions.
3. **Structured readability**:
   - Freeze header row (`ws.freeze_panes = "A2"`).
   - Add explicit thin borders, header fill (`#F1F5F9`), bold header font, and zebra row shading or status fills.
   - Apply explicit `number_format` (`#,##0`, `0.00%`, `yyyy-mm-dd hh:mm:ss`) so numbers never display as `###` or unformatted floats.
   - Store output strictly inside workspace cwd (`./export.xlsx`).
   - **Restricted scope fallback**: If `Bash` is unavailable in a restricted user scope, state the permission boundary and output a clean Markdown / CSV table (`./export.csv`) via `Write` instead.
   - For KubeZhiwei SRE inventories (Pod resources, SLA metrics, node capacity), split summary KPIs onto the first sheet referencing raw detail sheets via formulas (`=SUM(...)`, `=COUNTIF(...)`) and highlight status cells (`OK`/`WARN`/`ERROR`) consistently.

### Starter Helper

```python
from openpyxl import Workbook
from openpyxl.styles import Font, PatternFill, Alignment, Border, Side

def calc_width(val: object) -> int:
    s = str(val or "")
    return sum(2 if ord(ch) > 127 else 1 for ch in s)

wb = Workbook()
ws = wb.active
ws.title = "资源清单"
ws.freeze_panes = "A2"

thin = Side(border_style="thin", color="CBD5E1")
border = Border(left=thin, right=thin, top=thin, bottom=thin)
header_fill = PatternFill("solid", fgColor="F1F5F9")
header_font = Font(name="DejaVu Sans", size=10, bold=True, color="0F172A")
body_font = Font(name="DejaVu Sans", size=10, color="1E293B")
```

## Verification

Reload the saved `.xlsx` via `openpyxl.load_workbook("./export.xlsx")` to confirm sheet names, formula strings start with `=`, and zero `#REF!` / malformed coordinates.

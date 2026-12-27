---
name: pptx
description: Use this skill whenever creating or reading PowerPoint (.pptx) decks — such as weekly SRE operations reviews, postmortem executive readouts, cluster capacity briefings, or architecture presentations. Uses python-pptx with 16:9 widescreen layouts, high-contrast visual hierarchy, and anti-overlap geometry rules.
---

# Presentation (.pptx) Authoring & Reading

## Reading Existing Decks

```python
from pptx import Presentation

prs = Presentation("./deck.pptx")
for idx, slide in enumerate(prs.slides, 1):
    print(f"=== Slide {idx} ===")
    for shape in slide.shapes:
        if shape.has_text_frame:
            print(shape.text_frame.text)
```

## Building Widescreen 16:9 Presentations (`python-pptx`)

### Layout & Visual Discipline

1. **16:9 Canvas**: `prs.slide_width = Inches(13.333)`, `prs.slide_height = Inches(7.5)`.
2. **Clear visual hierarchy**: Limit each slide to 1 primary message, at most 3–4 short bullets (<= 20 chars/words per bullet) or 1 structured table/KPI card row. Never dump raw multi-page logs onto slides.
3. **Prevent text clipping & overlap**:
   - Explicitly set `word_wrap = True` on every `text_frame`.
   - Maintain `0.6"` horizontal outer margins (`left = Inches(0.6)`, usable width `Inches(12.1)`), header height `0.9"`, footer bar `0.4"`.
   - Use CJK-safe font settings (`"微软雅黑"` / `"WenQuanYi Micro Hei"` for body, `"DejaVu Sans Mono"` for metrics/IPs) and explicit paragraph `space_after`.
   - Never rely on default blank placeholder styles without explicit font sizes (Title `26–30pt`, Section `16–18pt`, Body `13–14pt`, Caption `10–11pt`).
4. Write output strictly inside workspace cwd (`./ops_briefing.pptx`).
5. **Restricted scope fallback**: If `Bash` is unavailable in a restricted user scope, inform the user of the boundary and provide a slide-by-slide Markdown outline (`./ops_briefing.md`).
6. For KubeZhiwei weekly ops or postmortem briefings, follow a 5-slide arc: Executive Health/Impact -> Key Metrics (3–4 KPI cards) -> Root Cause Chain -> Service/Pod Evidence Table -> P0/P1/P2 Action Plan.

## Verification

Re-open `./ops_briefing.pptx` with `Presentation(...)`, assert expected slide count, verify no empty/broken shapes, and check text length per frame isn't bloated.

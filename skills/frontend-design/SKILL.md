---
name: frontend-design
description: Use this skill when generating standalone HTML pages, interactive inspection dashboards, topology previews, or visual reports inside the KubeZhiwei AI workspace. Enforces crisp editorial/technical UI design, 100% air-gapped self-contained HTML (zero external CDNs), and compatibility with KubeZhiwei's EpitaxyIframeBridge preview runtime.
---

# Self-Contained Frontend & Visual Report Design

When asked to build an HTML dashboard, visual report, architecture diagram page, or interactive inspection artifact in the workspace (e.g. `./dashboard.html`):

## Non-Negotiable Constraints in KubeZhiwei

1. **Zero external dependencies**: No `cdn.jsdelivr.net`, `unpkg.com`, `cdnjs`, `fonts.googleapis.com`, or Tailwind/ECharts/Vue CDNs. All CSS, SVG charts, and interactive JS MUST be inline inside the single `.html` file so previews render reliably in offline/intranet environments.
2. **Workspace-relative output**: Save to `./<name>.html` inside cwd.
3. **EpitaxyIframeBridge safe**: Do not embed `localStorage`/`sessionStorage` hard assumptions or external `window.open` popups that break inside sandboxed preview iframes; handle responsive widths cleanly (`max-width: 1200px; margin: 0 auto`).

## Design Craft

- **Intentional Aesthetic**: Choose a restrained, high-signal palette suited to KubeZhiwei CDS 2.0 observability — clean light paper (`#f8fafc` / `#ffffff`, hairline border `#e2e8f0`, cobalt accent `#1d4ed8` / terracotta clay `#c2410c`) or precision dark telemetry (`#0b1120` / `#111827`, border `#1e293b`), paired with semantic status tones (`#059669` healthy, `#d97706` warn, `#dc2626` critical) and zero generic purple AI gradients.
- **Typography & Numbers**: Use `"WenQuanYi Micro Hei", "PingFang SC", system-ui, sans-serif` and monospace tabular figures (`font-variant-numeric: tabular-nums`) for latencies, percentages, and timestamps.
- **Data Visualization**: Prefer crisp inline `<svg>` sparklines, horizontal Top-N bars, and clean CSS-grid KPI cards (`1px` single closed borders, generous spacing) over bloated dependencies; ensure `viewBox` + `max-width: 100%` prevents horizontal overflow.
- **Interactive Polish**: Add lightweight vanilla JS tab/filter toggles, sortable table columns, or expandable evidence drawers when exploring multi-pod or multi-host datasets.

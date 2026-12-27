// ECharts Precision Atelier (CDS 4.0) 深色与浅色双模主题定义与注册。
// canvas 渲染不支持 CSS var()，主题色值与 styles/tokens.css 同源直写 hex，
// 并显式注入 FONT_FAMILY 以防 Canvas 回退浏览器默认 sans-serif 造成文字模糊。
import * as echarts from 'echarts'
import { FONT_FAMILY } from '../theme'

/** 8 色色盲安全分类序列色板（严格隔离 --cds-error / --cds-warning / --cds-success 语义色） */
export const CDS_DARK_SERIES_PALETTE: readonly string[] = [
  '#60a5fa',
  '#2dd4bf',
  '#a78bfa',
  '#38bdf8',
  '#f472b6',
  '#818cf8',
  '#c084fc',
  '#94a3b8',
]

export const CDS_LIGHT_SERIES_PALETTE: readonly string[] = [
  '#2563eb',
  '#0d9488',
  '#7c3aed',
  '#0284c7',
  '#db2777',
  '#4f46e5',
  '#9333ea',
  '#64748b',
]

/** Grafana 大盘高对比度色盲安全 12 色色板（严格隔离红/绿/琥珀/橙/黄告警语义色，避免与阈值及告警线冲突） */
export const GRAFANA_DARK_SERIES_PALETTE: readonly string[] = [
  '#60a5fa',
  '#2dd4bf',
  '#a78bfa',
  '#38bdf8',
  '#f472b6',
  '#818cf8',
  '#c084fc',
  '#22d3ee',
  '#e879f9',
  '#93c5fd',
  '#5eead4',
  '#94a3b8',
]

export const GRAFANA_LIGHT_SERIES_PALETTE: readonly string[] = [
  '#2563eb',
  '#0d9488',
  '#7c3aed',
  '#0284c7',
  '#db2777',
  '#4f46e5',
  '#9333ea',
  '#0891b2',
  '#c026d3',
  '#1d4ed8',
  '#0f766e',
  '#64748b',
]

export function getGrafanaSeriesPalette(theme?: string): readonly string[] {
  return theme === 'light' ? GRAFANA_LIGHT_SERIES_PALETTE : GRAFANA_DARK_SERIES_PALETTE
}

export function getChartSurfaceColor(theme?: string): string {
  if (typeof window !== 'undefined' && typeof document !== 'undefined') {
    const domMode = document.documentElement.dataset.mode
    if (!theme || domMode === theme) {
      const cssVal = getComputedStyle(document.documentElement)
        .getPropertyValue('--cds-surface-2')
        .trim()
      if (cssVal) return cssVal
    }
  }
  return theme === 'light' ? '#FFFFFF' : '#151922'
}

/** Precision Atelier 深黑石板暗色图表主题 */
export const CDS_DARK_CHART_THEME = {
  color: [...CDS_DARK_SERIES_PALETTE],
  textStyle: {
    fontFamily: FONT_FAMILY,
    color: '#8B96AA', // --cds-text-tertiary
    fontWeight: 400,
  },
  title: {
    textStyle: {
      fontFamily: FONT_FAMILY,
      color: '#E8EDF5', // --cds-text-primary
      fontWeight: 600,
    },
    subtextStyle: {
      fontFamily: FONT_FAMILY,
      color: '#8B96AA',
    },
  },
  legend: {
    textStyle: {
      fontFamily: FONT_FAMILY,
      color: '#B2BCCB', // --cds-text-secondary
      fontWeight: 500,
    },
  },
  tooltip: {
    confine: true,
    order: 'valueDesc',
    backgroundColor: '#1E2432', // --cds-surface-popover
    borderColor: 'rgba(255, 255, 255, 0.12)',
    borderWidth: 1,
    textStyle: {
      fontFamily: FONT_FAMILY,
      color: '#E8EDF5',
      fontSize: 12,
      fontWeight: 400,
    },
    extraCssText: 'font-variant-numeric: tabular-nums; font-feature-settings: "tnum" 1;',
  },
}

const DARK_AXIS_STYLE = {
  axisLine: { lineStyle: { color: '#262E3D' } },
  axisTick: { lineStyle: { color: '#262E3D' } },
  axisLabel: {
    fontFamily: FONT_FAMILY,
    color: '#8B96AA',
    fontSize: 11,
    fontWeight: 400,
  },
  splitLine: { lineStyle: { color: 'rgba(255, 255, 255, 0.07)' } },
}

/** Precision Atelier 宣纸灰白浅色图表主题 */
export const CDS_LIGHT_CHART_THEME = {
  color: [...CDS_LIGHT_SERIES_PALETTE],
  textStyle: {
    fontFamily: FONT_FAMILY,
    color: '#526074', // --cds-text-tertiary
    fontWeight: 400,
  },
  title: {
    textStyle: {
      fontFamily: FONT_FAMILY,
      color: '#0F172A', // --cds-text-primary
      fontWeight: 600,
    },
    subtextStyle: {
      fontFamily: FONT_FAMILY,
      color: '#526074',
    },
  },
  legend: {
    textStyle: {
      fontFamily: FONT_FAMILY,
      color: '#334155', // --cds-text-secondary
      fontWeight: 500,
    },
  },
  tooltip: {
    confine: true,
    order: 'valueDesc',
    backgroundColor: '#FFFFFF', // --cds-surface-popover
    borderColor: 'rgba(15, 23, 42, 0.10)',
    borderWidth: 1,
    textStyle: {
      fontFamily: FONT_FAMILY,
      color: '#0F172A',
      fontSize: 12,
      fontWeight: 400,
    },
    extraCssText: 'font-variant-numeric: tabular-nums; font-feature-settings: "tnum" 1;',
  },
}

const LIGHT_AXIS_STYLE = {
  axisLine: { lineStyle: { color: '#DCE1E9' } },
  axisTick: { lineStyle: { color: '#DCE1E9' } },
  axisLabel: {
    fontFamily: FONT_FAMILY,
    color: '#526074',
    fontSize: 11,
    fontWeight: 400,
  },
  splitLine: { lineStyle: { color: 'rgba(15, 23, 42, 0.07)' } },
}

echarts.registerTheme('cds-dark', {
  ...CDS_DARK_CHART_THEME,
  categoryAxis: DARK_AXIS_STYLE,
  valueAxis: DARK_AXIS_STYLE,
  timeAxis: DARK_AXIS_STYLE,
  logAxis: DARK_AXIS_STYLE,
})

echarts.registerTheme('cds-light', {
  ...CDS_LIGHT_CHART_THEME,
  categoryAxis: LIGHT_AXIS_STYLE,
  valueAxis: LIGHT_AXIS_STYLE,
  timeAxis: LIGHT_AXIS_STYLE,
  logAxis: LIGHT_AXIS_STYLE,
})

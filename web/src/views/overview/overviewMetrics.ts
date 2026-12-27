// 总览页纯数值计算、阈值常量与 ECharts 仪表配置辅助
import type { GaugeSeriesOption } from 'echarts'
import type { HealthLevel } from '../../lib/health'
import type { NodeStatus } from '../../lib/node'

export type QosClass = 'Guaranteed' | 'Burstable' | 'BestEffort'
export const QOS_ORDER: QosClass[] = ['Guaranteed', 'Burstable', 'BestEffort']

export type TrendWindow = '1h' | '6h' | '12h'
export const TREND_WINDOWS: Record<TrendWindow, { label: string; minutes: number; step: number; desc: string }> = {
  '1h': { label: '1h', minutes: 60, step: 60, desc: '最近 1 小时 / 60s 步长' },
  '6h': { label: '6h', minutes: 360, step: 180, desc: '最近 6 小时 / 3m 步长' },
  '12h': { label: '12h', minutes: 720, step: 300, desc: '最近 12 小时 / 5m 步长' },
}

export type NsSortKey = 'pods' | 'cpu' | 'memory'

const CPU_MULT: Record<string, number> = {
  n: 1e-6,
  u: 1e-3,
  m: 1,
  k: 1e6,
  K: 1e6,
  M: 1e9,
  G: 1e12,
  Ki: 1024 * 1000,
  Mi: 1024 ** 2 * 1000,
  Gi: 1024 ** 3 * 1000,
}

/** K8s CPU 数量解析：统一转为毫核（milliCores），无法解析时返回 0 */
export function parseCpuMilli(raw?: string): number {
  if (!raw) return 0
  const m = /^([+-]?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)\s*(Ki|Mi|Gi|n|u|m|k|K|M|G)?$/.exec(raw.trim())
  if (!m) return 0
  const v = parseFloat(m[1])
  if (!Number.isFinite(v) || v <= 0) return 0
  const unit = m[2] ?? ''
  return v * (CPU_MULT[unit] ?? 1000)
}

const MEM_MULT: Record<string, number> = {
  m: 1e-3,
  Ki: 1024,
  Mi: 1024 ** 2,
  Gi: 1024 ** 3,
  Ti: 1024 ** 4,
  Pi: 1024 ** 5,
  Ei: 1024 ** 6,
  k: 1e3,
  K: 1e3,
  M: 1e6,
  G: 1e9,
  T: 1e12,
  P: 1e15,
  E: 1e18,
}

/** K8s 内存数量解析：统一转为字节（Bytes），支持二进制/十进制后缀与科学计数法，无法解析时返回 0 */
export function parseMemBytes(raw?: string): number {
  if (!raw) return 0
  const m = /^([+-]?\d+(?:\.\d+)?(?:[eE][+-]?\d+)?)\s*(Ki|Mi|Gi|Ti|Pi|Ei|m|k|K|M|G|T|P|E)?$/.exec(raw.trim())
  if (!m) return 0
  const n = parseFloat(m[1])
  if (!Number.isFinite(n) || n <= 0) return 0
  const unit = m[2] ?? ''
  return n * (MEM_MULT[unit] ?? 1)
}

/** 命名空间紧凑 CPU 配额格式化（如 2.4C / 50m / 0C） */
export function fmtNsCpu(milli: number): string {
  if (milli <= 0) return '0C'
  if (milli < 100) return `${Math.round(milli)}m`
  return `${(milli / 1000).toFixed(1)}C`
}

/** 命名空间紧凑内存配额格式化（如 4.2Gi / 512Mi / 0Gi） */
export function fmtNsMem(bytes: number): string {
  if (bytes <= 0) return '0Gi'
  const gib = bytes / 1024 ** 3
  if (gib >= 0.1) return `${gib.toFixed(1)}Gi`
  return `${Math.max(1, Math.round(bytes / 1024 ** 2))}Mi`
}

/** 分项尚未返回时的占位信封：让下游组件统一走「data 为 null → 渲染 —」这一条路径 */
export const EMPTY_SECTION = { data: null, at: '' } as const

/** 状态条健康状态点色（语义色） */
export const HEALTH_DOT: Record<HealthLevel, string> = {
  good: '#3fb950',
  warn: '#e39e36',
  bad: '#f87171',
}

export const SEV_DOT: Record<string, string> = {
  critical: '#f87171',
  warning: '#e39e36',
  info: '#60a5fa',
}

/** 节点状态点色 */
export const NODE_TONE_DOT: Record<NodeStatus['tone'], string> = {
  ready: '#3fb950',
  isolated: '#7d7b75',
  notready: '#f87171',
}

/** 环形仪表色：≥85 危险、≥70 警告，否则采用传入的语义主色 */
export const ringColor = (p: number, baseColor = '#2dd4bf', light = false) =>
  p >= 85 ? (light ? '#dc2626' : '#f87171') : p >= 70 ? (light ? '#b45309' : '#e39e36') : baseColor

/** 单个环形仪表 series：整圆进度环 + 中心数值/标题 */
export function gaugeSeries(
  center: string[],
  radius: string,
  value: number,
  name: string,
  isLight: boolean,
  color?: string,
): GaugeSeriesOption {
  return {
    type: 'gauge',
    center,
    radius,
    startAngle: 90,
    endAngle: -270,
    min: 0,
    max: 100,
    progress: { show: true, width: 9, roundCap: true, itemStyle: { color: color ?? ringColor(value) } },
    axisLine: {
      roundCap: true,
      lineStyle: { width: 9, color: [[1, isLight ? 'rgba(20,20,19,0.07)' : 'rgba(255,255,255,0.07)']] },
    },
    pointer: { show: false },
    axisTick: { show: false },
    splitLine: { show: false },
    axisLabel: { show: false },
    title: { offsetCenter: [0, 18], fontSize: 12, fontWeight: 400, color: isLight ? '#6d6b67' : '#9c9a92' },
    detail: { offsetCenter: [0, -6], fontSize: 19, fontWeight: 600, formatter: '{value}%', color: isLight ? '#151515' : '#f5f5f3' },
    data: [{ value, name }],
  }
}

/** unix 秒 → "HH:mm"（趋势图时间轴用） */
export const hm = (t: number) => {
  const d = new Date(t * 1000)
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}`
}

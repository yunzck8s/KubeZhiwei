// 不 import ui/badge.tsx：tests 的 tsconfig 没开 jsx，.ts 里引 .tsx 会 TS6142；这里的取值是 Badge tone 的子集
type Tone = 'success' | 'info' | 'error' | 'warning' | 'interact' | 'neutral'

// antd Tag color 预设 → Badge tone（手册 §3.3）：blue / geekblue / processing → info，cyan → interact，orange → warning，purple / default / 未知 → neutral
// shortcut: 先只放在市场目录内，等 Helm / Settings / Sla 等其它消费者迁完后由集成分支收进 lib/
const TAG_TONE: Record<string, Tone> = {
  success: 'success',
  processing: 'info',
  error: 'error',
  warning: 'warning',
  blue: 'info',
  geekblue: 'info',
  cyan: 'interact',
  orange: 'warning',
  purple: 'neutral',
  default: 'neutral',
}

export function tagColorToTone(color: string | undefined | null): Tone {
  return (color && TAG_TONE[color]) || 'neutral'
}

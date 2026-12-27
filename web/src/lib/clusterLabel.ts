// 列表副标题：有集群名时前置「集群 ${label}」，再与其余片段用 · 连接。label 为空则跳过集群段。

export function clusterSubtitle(label: string, ...parts: string[]): string {
  const segs: string[] = []
  if (label) segs.push(`集群 ${label}`)
  for (const part of parts) {
    if (part) segs.push(part)
  }
  return segs.join(' · ')
}

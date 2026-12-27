// 知微治理 · 全局经验审核与平台运维规范（全局静态层）。
import { MemoryAndExperiencePanel } from '../../features/zhiwei/settings/MemoryAndExperiencePanel'
import type { MemoryLayerTab } from '../../features/zhiwei/settings/MemoryAndExperiencePanel'

export function MemoryTab({ initialTab = 'experiences' }: { initialTab?: Exclude<MemoryLayerTab, 'personal'> }) {
  return <MemoryAndExperiencePanel initialTab={initialTab} hidePersonalTab />
}

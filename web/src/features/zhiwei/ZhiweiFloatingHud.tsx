// 右侧检视台委托层：仅在 floating-card（停靠或小屏抽屉）模式下渲染统一哑光 ZhiweiInspectorPanel。
import type { TodoItem } from '../../api/ai'
import type { PanelData } from '../../components/ai/PanelSections'
import { useZhiweiClock } from '../../lib/zhiweiClock'
import type { LiveWriteBuffer, SubagentLiveItem } from '../../stores/useZhiweiStore'
import type { TodoSource } from '../../stores/zhiweiLifecycleModel'
import { ZhiweiInspectorPanel } from './ZhiweiInspectorPanel'
import type { InspectorTab } from './ZhiweiInspectorPanel'
import type { ClassifiedOutputFile, HudDisplayMode } from './zhiweiHudModel'

export interface ZhiweiFloatingHudProps {
  mode: HudDisplayMode
  streaming: boolean
  todos: TodoItem[]
  todoSource?: TodoSource | null
  subagents: Record<string, SubagentLiveItem>
  focusedSubagentId?: string | null
  outputs: ClassifiedOutputFile[]
  panelData: PanelData
  liveWrite: LiveWriteBuffer | null
  activeTab?: InspectorTab
  onTabChange?: (tab: InspectorTab) => void
  onClose: () => void
  onSelectArtifact: (path: string) => void
  onDownloadArtifact: (path: string) => void
}

export function ZhiweiFloatingHud({
  mode,
  streaming,
  todos,
  todoSource,
  subagents,
  focusedSubagentId,
  outputs,
  panelData,
  liveWrite,
  activeTab,
  onTabChange,
  onClose,
  onSelectArtifact,
  onDownloadArtifact,
}: ZhiweiFloatingHudProps) {
  const runningSubagentCount = Object.values(subagents).filter((s) => s.status === 'running').length
  const nowMs = useZhiweiClock(runningSubagentCount > 0 && mode === 'floating-card', 500)

  if (mode !== 'floating-card') return null

  return (
    <ZhiweiInspectorPanel
      streaming={streaming}
      todos={todos}
      todoSource={todoSource}
      subagents={subagents}
      focusedSubagentId={focusedSubagentId}
      outputs={outputs}
      panelData={panelData}
      liveWrite={liveWrite}
      activeTab={activeTab}
      onTabChange={onTabChange}
      nowMs={nowMs}
      onClose={onClose}
      onSelectArtifact={onSelectArtifact}
      onDownloadArtifact={onDownloadArtifact}
    />
  )
}

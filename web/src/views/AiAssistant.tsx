// 知微工作台（Zhiwei Workbench）路由入口薄壳：
// 挂载基于 F1 底座重构的三栏工作台 <ZhiweiWorkspace />，并透传 ?session / ?session_id / ?new / ?prompt / ?view 等深链参数。
import { ZhiweiWorkspace } from '../features/zhiwei/ZhiweiWorkspace'
import { useOptionalAuth } from '../context/AuthContext'

export function AiAssistant() {
  const user = useOptionalAuth()?.me?.user
  return (
    <div
      data-cds="AiAssistantPage"
      className="cds-page-enter flex-1 w-full h-full min-h-0 flex overflow-hidden"
    >
      <ZhiweiWorkspace key={user?.id || user?.username} />
    </div>
  )
}

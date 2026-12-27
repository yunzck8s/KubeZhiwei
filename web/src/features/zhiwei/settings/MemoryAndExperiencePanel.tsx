import { useState } from 'react'
import { isReadonly } from '../../../api/auth'
import { SegmentedControl } from '../../../components/ui'
import { useOptionalAuth } from '../../../context/AuthContext'
import { TroubleshootingExperienceSection } from './TroubleshootingExperienceSection'
import { PersonalMemoryLayer } from './PersonalMemoryLayer'
import { PlatformPolicyLayer } from './PlatformPolicyLayer'
import { isExperienceAdmin, isPlatformPolicyAdmin } from './quotaUtils'

export type MemoryLayerTab = 'personal' | 'experiences' | 'policy'

export interface MemoryAndExperiencePanelProps {
  initialTab?: MemoryLayerTab
  hidePersonalTab?: boolean
}

export function MemoryAndExperiencePanel({
  initialTab = 'personal',
  hidePersonalTab = false,
}: MemoryAndExperiencePanelProps) {
  const [tab, setTab] = useState<MemoryLayerTab>(hidePersonalTab && initialTab === 'personal' ? 'experiences' : initialTab)
  const auth = useOptionalAuth()
  const currentUserId = auth?.me?.user?.id || auth?.me?.user?.username || ''
  const canManageAdmin = auth?.me
    ? isPlatformPolicyAdmin(auth.me.platform_permissions, auth.isSuperAdmin)
    : !isReadonly()
  const canManageExperiences = auth?.me
    ? isExperienceAdmin(auth.me.platform_permissions, auth.isSuperAdmin)
    : !isReadonly()

  const tabs: { value: MemoryLayerTab; label: string }[] = [
    { value: 'experiences', label: '团队经验' },
    { value: 'policy', label: '平台规范' },
  ]
  if (!hidePersonalTab) tabs.unshift({ value: 'personal', label: '个人记忆' })
  return (
    <div key={currentUserId} className="flex flex-col gap-4 min-w-0">
      <div className="flex items-center justify-between gap-3 flex-wrap">
        <SegmentedControl<MemoryLayerTab> size="sm" value={tab} onChange={setTab} options={tabs} />
        <span className="text-caption text-ink-tertiary">
          {tab === 'personal' ? '仅自己可见' : tab === 'experiences' ? '人工复核后发布' : '适用于所有会话'}
        </span>
      </div>
      {tab === 'personal' && !hidePersonalTab && <PersonalMemoryLayer />}
      {tab === 'experiences' && (
        <TroubleshootingExperienceSection canManageAdmin={canManageExperiences} currentUserId={currentUserId} />
      )}
      {tab === 'policy' && <PlatformPolicyLayer canManageAdmin={canManageAdmin} />}
    </div>
  )
}

import { useEffect } from 'react'
import { createRoot } from 'react-dom/client'
import { AuthProvider, useOptionalAuth } from '../../src/context/AuthContext'
import { MemoryAndExperiencePanel } from '../../src/features/zhiwei/settings/MemoryAndExperiencePanel'
import { MessageMemorySignals } from '../../src/features/zhiwei/MessageMemorySignals'
import { useZhiweiMemorySync, receiveMemorySaved } from '../../src/features/zhiwei/useZhiweiMemorySync'
import { useZhiweiMemoryEvents } from '../../src/stores/useZhiweiMemoryEvents'
import { ImperativeConfirmHost } from '../../src/components/cds/ConfirmationDialog'
import { TooltipProvider } from '../../src/components/ui/tooltip'
import '../../src/styles/fonts.css'
import '../../src/styles/tokens.css'
import '../../src/styles/global.css'
import '../../src/styles/links.css'
import '../../src/styles/ai.css'
import '../../src/styles/ai-motion.css'
import '../../src/styles/zhiwei-chat.css'
import '../../src/styles/cds-craft.css'
import '../../src/styles/shadcn-alias.css'
import '../../src/styles/zhiwei-tw.css'

// 用 Playwright 的隔离上下文与路由模拟响应。仅直接访问测试页时不发起任何请求。
declare global {
  interface Window {
    memoryTest?: boolean
    refreshMemoryUser?: () => Promise<unknown>
    testMemorySignal?: () => void
  }
}


function simulateSignal() {
  useZhiweiMemoryEvents.getState().setTurnRecalls('s', 't', [
    { id: 'e', title: '测试召回', revision: 2, layer: 'experience' },
  ])
  receiveMemorySaved({
    session_id: 's', turn_id: 't',
    items: [{ id: 'm', revision: 3, operation: 'correct', destination: 'memory' }],
  })
}

export function MemoryView() {
  const auth = useOptionalAuth()
  useZhiweiMemorySync(auth?.me?.user?.id ?? '')
  useEffect(() => {
    window.refreshMemoryUser = auth?.refreshMe
    window.testMemorySignal = simulateSignal
    return () => {
      delete window.refreshMemoryUser
      delete window.testMemorySignal
    }
  }, [auth])
  return (
    <main style={{ padding: 14, maxWidth: 1140, margin: '0 auto' }}>
      {auth?.me && <>
        <MemoryAndExperiencePanel />
        <MessageMemorySignals sessionId="s" turnId="t" onOpenMemoryPanel={() => {}} />
      </>}
    </main>
  )
}

if (window.memoryTest) {
  createRoot(document.getElementById('memory')!).render(
    <AuthProvider>
      <TooltipProvider>
        <MemoryView />
        <ImperativeConfirmHost />
      </TooltipProvider>
    </AuthProvider>,
  )
}

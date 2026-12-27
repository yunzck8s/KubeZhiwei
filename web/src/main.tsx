/* eslint-disable react-refresh/only-export-components */
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { BrowserRouter } from 'react-router-dom'
import { LucideProvider } from 'lucide-react'
import { MotionConfig } from 'motion/react'
import { SPRING_CRITICAL } from './lib/motion'
import './styles/fonts.css'
/* 字体策略（KubeZhiwei CDS 4.0 方案 A）：
   西文/数字显式自托管 latin-only Geist Variable + JetBrains Mono Variable + Instrument Serif；
   中文采用系统原生高清晰度字体栈（PingFang SC / Microsoft YaHei UI），
   避免无 ClearType Hinting 的移动端分片字体在桌面屏上产生笔画粘连与模糊。 */
import './styles/tokens.css'
import './styles/global.css'
import './styles/links.css'
import './styles/chrome-glass.css'
import './styles/ai.css'
import './styles/ai-motion.css'
import './styles/zhiwei-chat.css'
import './styles/ai-composer.css'
import './styles/logs.css'
import './styles/login.css'
import './styles/cds-craft.css'
import './styles/shadcn-alias.css'
import './styles/zhiwei-tw.css'
import App from './App.tsx'
import { AppProvider } from './context/AppContext.tsx'
import { AuthProvider } from './context/AuthContext.tsx'
import { ErrorBoundary } from './components/ErrorBoundary.tsx'
import { ImperativeConfirmHost } from './components/cds/ConfirmationDialog.tsx'
import { Toaster } from './components/ui/sonner.tsx'
import { TooltipProvider } from './components/ui/tooltip.tsx'

function ThemedRoot() {
  return (
    <LucideProvider strokeWidth={1.75}>
      <TooltipProvider>
        <BrowserRouter>
          <App />
        </BrowserRouter>
        <ImperativeConfirmHost />
      </TooltipProvider>
      <Toaster />
    </LucideProvider>
  )
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <ErrorBoundary>
      <MotionConfig reducedMotion="user" transition={SPRING_CRITICAL}>
        <AuthProvider>
          <AppProvider>
            <ThemedRoot />
          </AppProvider>
        </AuthProvider>
      </MotionConfig>
    </ErrorBoundary>
  </StrictMode>,
)

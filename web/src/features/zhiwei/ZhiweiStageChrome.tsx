// Stage chrome extracted from ZhiweiWorkspace.tsx to keep it well below the 1,000L ratchet.
// Contains SessionStageSkeleton, EmbeddedSectionShell, top status banners and the pending-approval anchor.
import type { ReactNode, RefObject } from 'react'
import { ArrowLeft, BookOpen, Cpu, PanelLeftOpen, ShieldAlert } from 'lucide-react'
import { SkeletonSweep } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { ZwButton } from './ui/primitives'

export function SessionStageSkeleton() {
  return (
    <div className="flex-1 min-h-0 overflow-y-auto px-6 py-6">
      <div className="max-w-[min(100%,880px)] mx-auto flex flex-col gap-5">
        <div className="max-w-[min(100%,720px)] mx-auto w-full flex flex-col gap-4">
          <div className="self-end w-[56%] max-w-[380px]">
            <SkeletonSweep height={42} radius={16} />
          </div>
          <div className="flex flex-col gap-2.5">
            <SkeletonSweep width="36%" height={18} radius={6} index={1} />
            <SkeletonSweep width="92%" height={16} radius={6} index={2} />
            <SkeletonSweep width="84%" height={16} radius={6} index={3} />
            <SkeletonSweep width="64%" height={16} radius={6} index={4} />
          </div>
        </div>
      </div>
    </div>
  )
}

export function EmbeddedSectionShell({
  section,
  showSidebarOpenBtn,
  onOpenSidebar,
  onBackToChat,
  onOpenGovernance,
  canManageGovernance,
  children,
}: {
  section: 'models' | 'memory'
  showSidebarOpenBtn: boolean
  onOpenSidebar: () => void
  onBackToChat: () => void
  onOpenGovernance: () => void
  canManageGovernance: boolean
  children: ReactNode
}) {
  const isModels = section === 'models'
  return (
    <div className="flex-1 min-w-0 min-h-0 flex flex-col bg-[var(--cds-surface-1)]">
      <div className="h-11 px-4 border-b border-[var(--cds-border-subtle)] flex items-center justify-between gap-3 shrink-0">
        <div className="flex items-center gap-2 min-w-0">
          {showSidebarOpenBtn && (
            <ZwButton
              variant="ghost"
              size="icon"
              aria-label="展开导航栏"
              onClick={onOpenSidebar}
            >
              <PanelLeftOpen size={15} aria-hidden="true" />
            </ZwButton>
          )}
          {isModels ? (
            <Cpu size={16} className="text-[var(--cds-interact-text)] shrink-0" aria-hidden="true" />
          ) : (
            <BookOpen size={16} className="text-[var(--cds-clay)] shrink-0" aria-hidden="true" />
          )}
          <span className="text-body font-semibold text-[var(--cds-text-primary)] truncate">
            {isModels ? '模型与额度' : '记忆与经验'}
          </span>
        </div>
        <div className="flex items-center gap-2 shrink-0">
          {isModels && canManageGovernance && (
            <ZwButton variant="secondary" size="sm" onClick={onOpenGovernance}>
              前往知微治理
            </ZwButton>
          )}
          <ZwButton variant="secondary" size="sm" onClick={onBackToChat}>
            <ArrowLeft size={13} aria-hidden="true" />
            <span>返回诊断画布</span>
          </ZwButton>
        </div>
      </div>
      <div className="flex-1 min-h-0 overflow-y-auto px-5 py-5">
        <div className="max-w-[1040px] mx-auto">{children}</div>
      </div>
    </div>
  )
}

export interface ZhiweiStageBannersProps {
  isReadonlyLegacy: boolean
  isSystemSession: boolean
  canFork: boolean
  forking?: boolean
  historyLoading: boolean
  needsTakeover: boolean
  historyTruncated: boolean
  historyError: string | null
  onForkToPersonal: () => void
  onNewSession: () => void
  onTakeover: () => void
  onRetryHistory: () => void
}

export function ZhiweiStageBanners({
  isReadonlyLegacy,
  isSystemSession,
  canFork,
  forking,
  historyLoading,
  needsTakeover,
  historyTruncated,
  historyError,
  onForkToPersonal,
  onNewSession,
  onTakeover,
  onRetryHistory,
}: ZhiweiStageBannersProps) {
  return (
    <>
      {isReadonlyLegacy && !historyLoading && (
        <div className="px-4 pt-2.5 shrink-0" data-cds="LegacyReadonlyBanner">
          <div className="max-w-[780px] mx-auto">
            <Alert
              tone="info"
              showIcon
              title={
                isSystemSession
                  ? '该系统会话为旧版引擎历史记录，仅支持只读浏览'
                  : '该会话为旧版引擎历史记录，仅支持只读浏览（已保留输入草稿与待上传附件）'
              }
              action={
                isSystemSession ? (
                  canFork ? (
                    <ZwButton
                      variant="tinted"
                      size="xs"
                      loading={forking}
                      onClick={onForkToPersonal}
                    >
                      转存为我的个人会话追问
                    </ZwButton>
                  ) : undefined
                ) : (
                  <ZwButton variant="tinted" size="xs" onClick={onNewSession}>
                    新建对话
                  </ZwButton>
                )
              }
            />
          </div>
        </div>
      )}

      {needsTakeover && (
        <div className="px-4 pt-2 shrink-0">
          <div className="max-w-[780px] mx-auto">
            <Alert
              tone="warning"
              showIcon
              title="其他窗口正在执行此会话，草稿和附件已保留"
              action={
                <ZwButton variant="secondary" size="xs" onClick={onTakeover}>
                  连接运行中的回合
                </ZwButton>
              }
            />
          </div>
        </div>
      )}

      {historyTruncated && !historyError && !historyLoading && (
        <div className="px-4 pt-2 shrink-0" data-cds="HistoryTruncatedBanner">
          <div className="max-w-[780px] mx-auto">
            <Alert tone="warning" showIcon title="该会话历史记录较长，当前仅展示部分有效内容" />
          </div>
        </div>
      )}

      {historyError && !historyLoading && (
        <div className="px-4 pt-2 shrink-0" data-cds="HistoryErrorBanner">
          <div className="max-w-[780px] mx-auto">
            <Alert
              tone="error"
              showIcon
              title={`会话历史读取失败：${historyError}`}
              action={
                <ZwButton variant="secondary" size="xs" onClick={onRetryHistory}>
                  重试加载
                </ZwButton>
              }
            />
          </div>
        </div>
      )}
    </>
  )
}

/** 输入框上方的待审批提示：点击滚动到首张审批卡。 */
export function PendingApprovalAnchor({ count, scopeRef }: { count: number; scopeRef: RefObject<HTMLElement | null> }) {
  return (
    <button
      type="button"
      data-cds="PendingApprovalAnchor"
      onClick={() => {
        const card = scopeRef.current?.querySelector<HTMLElement>('[data-cds="McpToolDecisionCard"]')
        const reduceMotion =
          typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
        card?.scrollIntoView({ behavior: reduceMotion ? 'auto' : 'smooth', block: 'center' })
      }}
      className="mb-1.5 w-full flex items-center justify-between gap-2 rounded-[10px] border-0 bg-[var(--cds-tint-warning)] px-3 py-1.5 text-footnote font-medium text-[var(--cds-warning)] cursor-pointer hover:opacity-90 transition-opacity"
    >
      <span className="inline-flex items-center gap-1.5 truncate">
        <ShieldAlert size={13} className="shrink-0" aria-hidden="true" />
        <span className="tabular-nums">有 {count} 项写操作等待审批</span>
      </span>
      <span className="shrink-0">定位审批卡片 ↓</span>
    </button>
  )
}

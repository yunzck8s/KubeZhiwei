import { useState } from 'react'
import type { ReactNode } from 'react'
import type { LucideIcon } from 'lucide-react'
import {
  Activity,
  ArrowRight,
  Bell,
  Box,
  ClipboardCheck,
  Cpu,
  Gauge,
  History,
  KeyRound,
  ScrollText,
  Server,
} from 'lucide-react'
import { motion, useReducedMotion } from 'motion/react'
import { ZhiweiPresenceOrb } from '../../components/ai/ZhiweiPresenceOrb'
import { BlurText } from '../../components/motion/BlurText'
import { Tooltip, TooltipContent, TooltipTrigger } from '../../components/ui/tooltip'
import { cn } from '../../lib/cn'
import { EASE_ENTER, rise, scaleIn, staggerParent } from '../../lib/motion'
import { ZwBadge, ZwButton, ZwCard } from './ui/primitives'

interface BriefingTemplateItem {
  key: string
  title: string
  prompt: string
  icon: LucideIcon
}

const BRIEFING_TEMPLATE_SETS: readonly (readonly BriefingTemplateItem[])[] = [
  [
    {
      key: 'alerts',
      title: '活跃告警根因定位',
      prompt: '请查看当前活跃告警，结合关联事件、指标与近期变更定位根因，并给出处置建议。',
      icon: Bell,
    },
    {
      key: 'workloads',
      title: '异常工作负载巡检',
      prompt: '请巡检集群内异常重启、CrashLoopBackOff 或未就绪的工作负载，并汇总异常原因。',
      icon: Box,
    },
    {
      key: 'latency',
      title: '接口延迟与 5xx 排查',
      prompt: '帮我排查近期服务接口延迟升高或 5xx 错误激增的原因，定位瓶颈链路与异常实例。',
      icon: Activity,
    },
    {
      key: 'oom',
      title: '节点容量与 OOM 风险',
      prompt: '请检查各主机节点资源水位及是否存在 OOMKilled 容器，评估容量风险与优化建议。',
      icon: Cpu,
    },
  ],
  [
    {
      key: 'health-report',
      title: '生成集群健康巡检报告',
      prompt: '请全面巡检当前集群节点状态、核心工作负载、关键告警与资源水位，生成结构化健康巡检报告。',
      icon: ClipboardCheck,
    },
    {
      key: 'recent-changes',
      title: '排查近期变更引发异常',
      prompt: '请梳理近期发布、配置变更与重启记录，排查是否存在变更引发的异常事件或指标波动。',
      icon: History,
    },
    {
      key: 'error-logs',
      title: '聚合服务报错日志',
      prompt: '请聚合排查近期核心服务的高频 ERROR/Exception 日志，归纳主要报错模式与受影响实例。',
      icon: ScrollText,
    },
    {
      key: 'nginx-slow',
      title: '检查 Nginx 网关慢请求',
      prompt: '请分析 Nginx 网关近期的慢请求分布、上游响应耗时与异常状态码，定位性能瓶颈接口。',
      icon: Gauge,
    },
  ],
]

function buildTemplatePrompt(basePrompt: string, cluster?: string): string {
  const trimmed = cluster?.trim()
  if (!trimmed) return basePrompt
  return `针对集群 ${trimmed}：${basePrompt}`
}

function greeting(): string {
  const h = new Date().getHours()
  if (h >= 5 && h < 11) return '早上好'
  if (h >= 11 && h < 13) return '中午好'
  if (h >= 13 && h < 18) return '下午好'
  return '晚上好'
}

export interface OpsBriefingHeroProps {
  cluster?: string
  hasAvailableModels: boolean
  modelsLoading?: boolean
  onOpenModels: () => void
}

export function OpsBriefingHero({
  cluster,
  hasAvailableModels,
  modelsLoading,
  onOpenModels,
}: OpsBriefingHeroProps) {
  const reduced = useReducedMotion()

  return (
    <motion.div
      data-cds="OpsBriefingHero"
      variants={reduced ? undefined : staggerParent(0.05)}
      initial={reduced ? false : 'hidden'}
      animate="show"
      className="w-full max-w-[720px] mx-auto flex flex-col items-center text-center"
    >
      <motion.div
        variants={reduced ? undefined : scaleIn}
        className="relative inline-flex items-center justify-center"
      >
        <span
          aria-hidden="true"
          data-cds="OpsBriefingHeroHalo"
          className="pointer-events-none absolute -inset-4 rounded-full bg-[radial-gradient(circle,color-mix(in_srgb,var(--cds-clay)_9%,transparent)_0%,transparent_72%)]"
        />
        <ZhiweiPresenceOrb
          phase="breathing"
          size={64}
          displaySize={88}
          avatar="mech"
          ariaLabel="知微智能诊断引擎"
          className="relative"
        />
      </motion.div>

      <motion.div variants={reduced ? undefined : rise} className="mt-5 flex items-center gap-2.5 flex-wrap justify-center">
        <h2 className="m-0 text-[clamp(24px,2.4vw,30px)] leading-tight font-semibold tracking-[-0.025em] text-[var(--cds-text-primary)]">
          <BlurText
            segments={[
              { text: `${greeting()}，开始一次` },
              {
                text: '精密',
                className: 'font-serif italic font-normal text-[1.12em] text-[var(--cds-clay)] px-0.5',
              },
              { text: '运维诊断' },
            ]}
          />
        </h2>
        {cluster && (
          <ZwBadge tone="interact">
            <Server size={11} aria-hidden="true" />
            <span>{cluster}</span>
          </ZwBadge>
        )}
      </motion.div>

      <motion.p variants={reduced ? undefined : rise} className="m-0 mt-1.5 text-body text-[var(--cds-text-tertiary)] max-w-[60ch]">
        支持多集群 K8s、日志 / 指标 / SLA 联合排查与只读并行子代理协同
      </motion.p>

      {!modelsLoading && !hasAvailableModels && (
        <motion.div variants={reduced ? undefined : rise} className="w-full mt-5 text-left">
          <ZwCard className="px-4 py-3 border-l-[3px] border-l-[var(--cds-warning)] flex flex-col sm:flex-row sm:items-center sm:justify-between gap-3">
            <div className="flex items-start gap-2.5 min-w-0">
              <KeyRound size={16} className="text-[var(--cds-warning)] shrink-0 mt-0.5" aria-hidden="true" />
              <div className="min-w-0">
                <div className="text-body font-semibold text-[var(--cds-text-primary)]">
                  尚未绑定可用模型供应商
                </div>
                <div className="text-footnote text-[var(--cds-text-secondary)] mt-0.5">
                  添加个人 API Key 或查看共享给您的模型即可开始 AI 诊断（仍可使用 `!` 前缀直连终端）。
                </div>
              </div>
            </div>
            <ZwButton variant="primary" size="sm" onClick={onOpenModels} className="shrink-0">
              前往「模型与额度」配置
            </ZwButton>
          </ZwCard>
        </motion.div>
      )}
    </motion.div>
  )
}

export interface OpsBriefingTemplatesProps {
  cluster?: string
  onPickTemplate: (prompt: string) => void
}

export function OpsBriefingTemplates({
  cluster,
  onPickTemplate,
}: OpsBriefingTemplatesProps) {
  const reduced = useReducedMotion()
  const [setIndex, setSetIndex] = useState(0)
  const trimmedCluster = cluster?.trim() || ''
  const activeTemplates = BRIEFING_TEMPLATE_SETS[setIndex % BRIEFING_TEMPLATE_SETS.length]

  return (
    <div
      data-cds="OpsBriefingTemplates"
      data-template-set={setIndex}
      className="w-full max-w-[720px] mx-auto text-left"
    >
      <div className="mb-1.5 flex items-center justify-between px-2.5">
        <span className="text-footnote font-medium text-[var(--cds-text-tertiary)]">
          {trimmedCluster ? `基于 ${trimmedCluster} 推荐` : '为你推荐'}
        </span>
        <button
          type="button"
          data-cds="OpsBriefingShuffle"
          onClick={() => setSetIndex((idx) => (idx + 1) % BRIEFING_TEMPLATE_SETS.length)}
          className={cn(
            'cursor-pointer rounded-[6px] border-0 bg-transparent px-2 py-0.5 font-sans text-footnote font-medium',
            'text-[var(--cds-text-tertiary)] transition-[background-color,color] duration-150',
            'hover:bg-[var(--cds-surface-2)] hover:text-[var(--cds-text-primary)]',
            'focus-visible:bg-[var(--cds-surface-2)] focus-visible:text-[var(--cds-text-primary)] focus-visible:shadow-[var(--cds-focus-shadow)] focus-visible:outline-none',
            'motion-reduce:transition-none',
          )}
        >
          换一组
        </button>
      </div>

      <ul
        key={setIndex}
        className="m-0 grid list-none grid-cols-1 gap-x-3 gap-y-1 p-0 sm:grid-cols-2"
      >
        {activeTemplates.map((item, idx) => {
          const Icon = item.icon
          const fullPrompt = buildTemplatePrompt(item.prompt, trimmedCluster)
          return (
            <motion.li
              key={item.key}
              className="min-w-0"
              initial={reduced ? false : { opacity: 0, y: 6 }}
              animate={{ opacity: 1, y: 0 }}
              transition={
                reduced
                  ? { duration: 0 }
                  : { duration: 0.2, ease: EASE_ENTER, delay: idx * 0.045 }
              }
            >
              <Tooltip>
                <TooltipTrigger
                  delay={250}
                  render={
                    <button
                      type="button"
                      data-template-key={item.key}
                      onClick={() => onPickTemplate(fullPrompt)}
                      className={cn(
                        'group flex w-full cursor-pointer items-center justify-between gap-3 rounded-[10px] border-0 bg-transparent px-2.5 py-2.5 text-left font-sans',
                        'transition-[background-color,box-shadow,scale] duration-150',
                        'hover:bg-[var(--cds-surface-2)] hover:shadow-[var(--cds-panel-shadow)]',
                        'focus-visible:bg-[var(--cds-surface-2)] focus-visible:shadow-[var(--cds-focus-shadow)] focus-visible:outline-none',
                        'active:scale-[0.99] motion-reduce:transition-none motion-reduce:active:scale-100',
                      )}
                    >
                      <span className="flex min-w-0 items-center gap-2.5">
                        <span
                          className={cn(
                            'flex size-7 shrink-0 items-center justify-center rounded-[8px] bg-[var(--cds-surface-3)] text-[var(--cds-text-secondary)]',
                            'transition-[color,translate] duration-150',
                            'group-hover:-translate-y-0.5 group-hover:text-[var(--cds-text-primary)] group-focus-visible:text-[var(--cds-text-primary)]',
                            'motion-reduce:transition-none motion-reduce:group-hover:translate-y-0',
                          )}
                        >
                          <Icon size={14} aria-hidden="true" />
                        </span>
                        <span className="truncate text-body text-[var(--cds-text-primary)]">
                          {item.title}
                        </span>
                      </span>
                      <ArrowRight
                        size={14}
                        aria-hidden="true"
                        className={cn(
                          'shrink-0 text-[var(--cds-text-tertiary)] opacity-0 -translate-x-1',
                          'transition-[opacity,translate] duration-150',
                          'group-hover:translate-x-0 group-hover:opacity-100 group-focus-visible:translate-x-0 group-focus-visible:opacity-100',
                          'motion-reduce:translate-x-0 motion-reduce:transition-none',
                        )}
                      />
                    </button>
                  }
                />
                <TooltipContent side="top" align="start" className="text-left leading-relaxed">
                  {fullPrompt}
                </TooltipContent>
              </Tooltip>
            </motion.li>
          )
        })}
      </ul>
    </div>
  )
}

interface OpsBriefingEmptyStateProps {
  cluster?: string
  hasAvailableModels: boolean
  modelsLoading?: boolean
  onPickTemplate: (prompt: string) => void
  onOpenModels: () => void
  composer?: ReactNode
}

export function OpsBriefingEmptyState({
  cluster,
  hasAvailableModels,
  modelsLoading,
  onPickTemplate,
  onOpenModels,
  composer,
}: OpsBriefingEmptyStateProps) {
  return (
    <div
      data-cds="OpsBriefingEmptyState"
      className="flex-1 min-h-0 overflow-y-auto flex flex-col items-center justify-center px-6 py-8"
    >
      <div className="w-full max-w-[720px] flex flex-col items-center text-center">
        <OpsBriefingHero
          cluster={cluster}
          hasAvailableModels={hasAvailableModels}
          modelsLoading={modelsLoading}
          onOpenModels={onOpenModels}
        />
        {composer && <div className="relative z-20 w-full mt-6 text-left">{composer}</div>}
        <div className="w-full mt-4">
          <OpsBriefingTemplates cluster={cluster} onPickTemplate={onPickTemplate} />
        </div>
      </div>
    </div>
  )
}

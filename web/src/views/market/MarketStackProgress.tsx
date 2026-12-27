import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ChevronDown, ChevronRight, RotateCw } from 'lucide-react'
import { getMarketStack, retryMarketStack } from '../../api/marketStack'
import type { MarketStackInstanceView, MarketStackStepRunView } from '../../api/marketStack'
import { useVisibilityPoll } from '../../hooks/useVisibilityPoll'
import {
  CdsButton,
  CdsMetaGrid,
  Mono,
  StatusDot,
  WriteOnly,
} from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Progress } from '../../components/ui/progress'
import { Text } from '../../components/ui/typography'
import { useMessage } from '../../components/ui/use-message'
import { formatDateTime } from '../../lib/format'
import {
  STACK_INSTANCE_STATUS_META,
  STACK_STEP_STATUS_META,
  isTerminalStackStatus,
} from '../../lib/marketModel'
import { summarizeStackStepProgress } from '../../lib/marketStackModel'
import { tagColorToTone } from './marketTagTone'

export interface MarketStackProgressProps {
  instanceId: string
  initialInstance?: MarketStackInstanceView | null
  cluster?: string
  namespace?: string
  onFinished?: () => void
  onRetried?: (updated: MarketStackInstanceView) => void
}

export function MarketStackProgress({
  instanceId,
  initialInstance = null,
  cluster,
  namespace,
  onFinished,
  onRetried,
}: MarketStackProgressProps) {
  const message = useMessage()
  const [instance, setInstance] = useState<MarketStackInstanceView | null>(initialInstance)
  const [expandedSteps, setExpandedSteps] = useState<Record<string, boolean>>({})
  const [retrying, setRetrying] = useState(false)

  const onFinishedRef = useRef(onFinished)
  useEffect(() => {
    onFinishedRef.current = onFinished
  }, [onFinished])

  const completedKeyRef = useRef('')
  const pollInFlightRef = useRef(false)
  const activeIdRef = useRef(instanceId)

  const [prevId, setPrevId] = useState(instanceId)
  if (prevId !== instanceId) {
    setPrevId(instanceId)
    setInstance(initialInstance)
    setExpandedSteps({})
  }

  const syncInstanceState = useCallback((next: MarketStackInstanceView, targetId: string) => {
    setInstance(next)
    const doneKey = `${targetId}:${next.last_task_id ?? next.updated_at}`
    if (next.status === 'deployed' && completedKeyRef.current !== doneKey) {
      completedKeyRef.current = doneKey
      onFinishedRef.current?.()
    }
    if (next.status === 'failed') {
      const failedStep = next.steps.find((s) => s.status === 'failed')
      if (failedStep) {
        setExpandedSteps((prev) => (prev[failedStep.step_id] === undefined ? { ...prev, [failedStep.step_id]: true } : prev))
      }
    }
  }, [])

  const pollOnce = useCallback(async () => {
    if (!instanceId || pollInFlightRef.current) return
    pollInFlightRef.current = true
    const targetId = instanceId
    try {
      const next = await getMarketStack(targetId)
      if (activeIdRef.current !== targetId) return
      syncInstanceState(next, targetId)
    } catch {
      // 瞬时错误交由下次可见轮询重试
    } finally {
      pollInFlightRef.current = false
    }
  }, [instanceId, syncInstanceState])

  useEffect(() => {
    activeIdRef.current = instanceId
    if (!instanceId) {
      pollInFlightRef.current = false
      return
    }
    let alive = true
    pollInFlightRef.current = true
    void getMarketStack(instanceId)
      .then((next) => {
        if (!alive || activeIdRef.current !== instanceId) return
        syncInstanceState(next, instanceId)
      })
      .catch(() => {
        // 交由可见轮询重试
      })
      .finally(() => {
        pollInFlightRef.current = false
      })
    return () => {
      alive = false
      pollInFlightRef.current = false
    }
  }, [instanceId, syncInstanceState])

  const isTerminal = isTerminalStackStatus(instance?.status)

  useVisibilityPoll(pollOnce, 2000, {
    enabled: Boolean(instanceId) && !isTerminal,
  })

  async function handleRetryFromFailed(fromStepId?: string) {
    if (!instanceId || retrying) return
    setRetrying(true)
    try {
      const updated = await retryMarketStack(instanceId, fromStepId ? { from_step_id: fromStepId } : {})
      setInstance(updated)
      message.success('已触发从失败步骤续装，正在继续执行')
      onRetried?.(updated)
    } catch (e) {
      message.error((e as Error).message || '续装触发失败')
    } finally {
      setRetrying(false)
    }
  }

  const steps = useMemo(() => {
    return (instance?.steps ?? []).toSorted((a, b) => a.step_order - b.step_order)
  }, [instance?.steps])

  const progress = useMemo(() => {
    return summarizeStackStepProgress(steps, instance?.status)
  }, [instance?.status, steps])

  const instStatusMeta = STACK_INSTANCE_STATUS_META[instance?.status ?? ''] ?? {
    label: instance?.status || '等待中',
    dotKind: 'unknown' as const,
    tagColor: 'default',
  }

  const effectiveCluster = instance?.cluster || cluster || ''
  const effectiveNs = instance?.namespace || namespace || ''
  const failedStep = steps.find((s) => s.status === 'failed')

  return (
    <div className="flex flex-col gap-3">
      <CdsMetaGrid
        size="sm"
        columns={3}
        items={[
          {
            key: 'instance',
            label: 'Stack 实例',
            value: instance ? `${instance.cluster ? `${instance.cluster}/` : ''}${instance.namespace}/${instance.instance_name}` : instanceId,
            mono: true,
          },
          {
            key: 'version',
            label: '套装版本 / 当前步骤',
            value: `${instance?.chart_version || '—'} · ${instance?.current_step || '—'}`,
            mono: true,
          },
          {
            key: 'status',
            label: '编排状态',
            value: (
              <div className="flex items-center gap-1.5">
                <StatusDot kind={instStatusMeta.dotKind} />
                <Tag tone={tagColorToTone(instStatusMeta.tagColor)}>{instStatusMeta.label}</Tag>
              </div>
            ),
          },
        ]}
      />

      <div className="flex items-center gap-3">
        <Progress
          aria-label="Stack 部署进度"
          className="flex-1"
          percent={progress.percent}
          status={instance?.status === 'failed' ? 'exception' : instance?.status === 'deployed' ? 'success' : 'normal'}
        />
        <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>
          {progress.detailText}
        </Mono>
      </div>

      {instance?.status === 'failed' && (
        <Alert
          tone="error"
          showIcon
          title={failedStep ? `步骤 ${failedStep.step_id} 执行失败` : 'Stack 部署失败'}
          action={
            <WriteOnly perm="helm.write" cluster={effectiveCluster} namespace={effectiveNs} scopeLevel="namespace">
              <CdsButton
                variant="primary"
                size="sm"
                icon={<RotateCw size={14} aria-hidden="true" />}
                loading={retrying}
                onClick={() => void handleRetryFromFailed(failedStep?.step_id)}
              >
                从失败步骤续装
              </CdsButton>
            </WriteOnly>
          }
          description={instance.last_error || failedStep?.error_text || '请展开下方失败步骤日志查看详细原因后点击续装。'}
        />
      )}

      {steps.length > 0 && (
        <div className="flex flex-col gap-2">
          {steps.map((st: MarketStackStepRunView, idx: number) => {
            const stMeta = STACK_STEP_STATUS_META[st.status] ?? {
              label: st.status || 'pending',
              dotKind: 'unknown' as const,
              tagColor: 'default',
            }
            const isOpen = Boolean(expandedSteps[st.step_id])
            const hasDetails = Boolean(st.log_text || st.error_text || (st.applied_objects && st.applied_objects.length > 0))
            return (
              <div
                key={st.id || st.step_id}
                className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3 py-2"
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2">
                    <CdsButton
                      size="xs"
                      variant="ghost"
                      aria-label={`展开或收起步骤 ${st.step_id} 日志`}
                      aria-expanded={isOpen}
                      icon={isOpen ? <ChevronDown size={14} aria-hidden="true" /> : <ChevronRight size={14} aria-hidden="true" />}
                      disabled={!hasDetails}
                      onClick={() =>
                        setExpandedSteps((prev) => ({ ...prev, [st.step_id]: !prev[st.step_id] }))
                      }
                    />
                    <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                      #{idx + 1}
                    </Mono>
                    <StatusDot kind={stMeta.dotKind} />
                    <Mono className="font-semibold" style={{ fontSize: 13, color: 'var(--cds-text-primary)' }}>
                      {st.step_id}
                    </Mono>
                    <Tag tone={tagColorToTone(st.step_type === 'helm' ? 'blue' : 'purple')}>{st.step_type}</Tag>
                    <Tag tone={tagColorToTone(stMeta.tagColor)}>{stMeta.label}</Tag>
                  </div>
                  <div className="flex flex-wrap items-center gap-2.5">
                    {st.target_namespace && (
                      <Text type="secondary" size="caption">
                        NS: <Mono>{st.target_namespace}</Mono>
                      </Text>
                    )}
                    {st.release_name && (
                      <Text type="secondary" size="caption">
                        Release: <Mono>{st.release_name}</Mono>
                        {st.revision ? ` (r${st.revision})` : ''}
                      </Text>
                    )}
                    {(st.finished_at || st.started_at) && (
                      <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                        {formatDateTime(st.finished_at || st.started_at)}
                      </Mono>
                    )}
                  </div>
                </div>

                <div className="cds-grid-collapse" data-open={isOpen ? 'true' : 'false'}>
                  <div className="cds-grid-collapse-inner">
                    <div className="flex flex-col gap-2 pt-2">
                      {st.error_text && (
                        <Alert tone="error" showIcon title="步骤错误" description={st.error_text} />
                      )}
                      {st.applied_objects.length > 0 && (
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="text-caption text-[var(--cds-text-tertiary)]">已下发对象:</span>
                          {st.applied_objects.map((obj, idx) => (
                            <Tag key={`${obj.kind}-${obj.name}-${idx}`}>
                              <Mono style={{ fontSize: 11 }}>
                                {obj.kind}/{obj.namespace ? `${obj.namespace}/` : ''}{obj.name}
                              </Mono>
                            </Tag>
                          ))}
                        </div>
                      )}
                      {st.log_text && (
                        <div className="cds-sandbox max-h-[200px] overflow-y-auto whitespace-pre-wrap px-3 py-2 font-mono text-footnote text-[var(--cds-text-secondary)]">
                          {st.log_text}
                        </div>
                      )}
                    </div>
                  </div>
                </div>
              </div>
            )
          })}
        </div>
      )}
    </div>
  )
}

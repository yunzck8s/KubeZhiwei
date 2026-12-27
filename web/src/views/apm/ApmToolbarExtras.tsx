import { RefreshCw, Settings } from 'lucide-react'
import { useNavigate } from 'react-router-dom'
import type { ApmStatusResponse } from '../../api/coroot'
import { Card, CdsButton, Dot, EmptyState, SegmentedControl, WriteOnly } from '../../components/ui'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { APM_TIME_PRESETS } from './apmModel'
import type { ApmTimePreset } from './apmModel'

export function ApmTimeRangeBar({
  value,
  onChange,
  size = 'sm',
}: {
  value: ApmTimePreset
  onChange: (next: ApmTimePreset) => void
  size?: 'sm' | 'md'
}) {
  return (
    <SegmentedControl<ApmTimePreset>
      size={size}
      value={value}
      onChange={(next) => onChange(next)}
      options={APM_TIME_PRESETS.map((p) => ({
        value: p.value,
        label: p.label,
      }))}
    />
  )
}

export function CorootStatusPill({ status }: { status?: ApmStatusResponse | null }) {
  if (!status) return null
  const bothReady = status.metricsReady && status.clickhouseReady
  const anyReady = status.metricsReady || status.clickhouseReady
  const dotKind = bothReady ? 'ready' : anyReady ? 'clay' : 'error'

  const label = bothReady
    ? `原生 APM 就绪${status.nodeAgentNodes > 0 ? ` · ${status.nodeAgentNodes} 探针节点` : ''}`
    : status.metricsReady
      ? '指标就绪 · ClickHouse 待连接'
      : status.clickhouseReady
        ? 'ClickHouse 就绪 · 指标待连接'
        : 'APM 数据源待接入'

  const tipParts: string[] = []
  tipParts.push(
    status.metricsReady
      ? `指标引擎: ${status.metricsBackend || 'VictoriaMetrics / Prometheus'} (${status.metricsDetection || 'auto'})`
      : `指标引擎未就绪: ${status.metricsError || '未探测到可用实例'}`,
  )
  tipParts.push(
    status.clickhouseReady
      ? `ClickHouse: ${status.clickhouseAddr || '已连通'} / ${status.clickhouseDatabase || 'default'}`
      : `ClickHouse 未就绪: ${status.clickhouseError || '未配置或不可达'}`,
  )

  return (
    <SimpleTooltip title={tipParts.join(' ｜ ')}>
      <span
        className="tabular-nums"
        style={{
          display: 'inline-flex',
          alignItems: 'center',
          gap: 6,
          height: 26,
          paddingInline: 10,
          borderRadius: 999,
          background: 'var(--cds-surface-2)',
          boxShadow: 'var(--cds-panel-shadow)',
          fontSize: 12,
          color: 'var(--cds-text-secondary)',
          whiteSpace: 'nowrap',
        }}
      >
        <Dot kind={dotKind} />
        <span>{label}</span>
      </span>
    </SimpleTooltip>
  )
}

export function CorootDisconnectedCard({
  status,
  onRetry,
}: {
  status?: ApmStatusResponse | null
  onRetry?: () => void
}) {
  const navigate = useNavigate()

  const missingClickHouse = status ? !status.clickhouseReady : false
  const missingMetrics = status ? !status.metricsReady : false

  const title =
    missingClickHouse && !missingMetrics
      ? '当前集群尚未连通 ClickHouse 链路与性能剖析存储'
      : missingMetrics && !missingClickHouse
        ? '当前集群尚未连通 VictoriaMetrics / Prometheus 指标引擎'
        : '当前集群尚未连通原生 APM 可观测数据源'

  const baseHint =
    'KubeZhiwei 直接通过 VictoriaMetrics / Prometheus + K8s API 合成应用拓扑与健康巡检，并直连 ClickHouse 查询分布式调用链与 eBPF 火焰图（无需部署 Coroot Server）。可在「系统 → 平台设置」配置或覆盖数据源地址与凭据。'

  const errDetail = status?.error || status?.clickhouseError || status?.metricsError

  return (
    <Card>
      <EmptyState
        variant="workload"
        title={title}
        hint={[baseHint, errDetail ? `探测详情：${errDetail}` : undefined].filter(Boolean).join(' — ')}
        action={
          <div className="flex flex-wrap items-center justify-center gap-[10px]">
            <WriteOnly>
              <CdsButton
                size="sm"
                variant="primary"
                icon={<Settings size="1em" />}
                onClick={() => navigate('/settings')}
              >
                前往平台设置配置数据源
              </CdsButton>
            </WriteOnly>
            {onRetry && (
              <CdsButton size="sm" variant="secondary" icon={<RefreshCw size="1em" />} onClick={onRetry}>
                重新探测数据源
              </CdsButton>
            )}
          </div>
        }
      />
    </Card>
  )
}

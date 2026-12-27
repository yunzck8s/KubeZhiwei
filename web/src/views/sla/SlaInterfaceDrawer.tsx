// 接口详情抽屉。来自 Sla.tsx 原 InterfaceDrawer（原 455-563 行），antd Drawer / Tag / Timeline / Button 换 Sheet / Badge / Timeline / CdsButton。
import { FileSearch } from 'lucide-react'
import { useNavigate } from 'react-router-dom'
import { getMonitorTrend } from '../../api/monitor'
import type { InterfaceSLOItem, TimeRange, TrendPoint } from '../../api/monitor'
import { CdsButton, Loading, Mono } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Timeline } from '../../components/ui/timeline'
import { useApi } from '../../hooks/useApi'
import { toExactMonitorDomain } from '../../lib/slaNav'
import { burnColor, fmtAvail, fmtMs, fmtPct, fmtReq } from './slaFormat'
import { LatencyMiniChart, StatGrid, SummaryLine, VerdictTag } from './SlaParts'
import { RequestList } from './SlaRequestList'

export function SlaInterfaceDrawer({ item, range, onClose }: { item: InterfaceSLOItem; range: TimeRange; onClose: () => void }) {
  const navigate = useNavigate()
  const exactDomain = toExactMonitorDomain(item.domain)
  const displayDomain = item.domain || '默认入口'
  const trend = useApi(
    () => getMonitorTrend(exactDomain, item.path, range),
    [exactDomain, item.path, range],
    { resetKey: `${exactDomain}|${item.path}|${range}` },
  )
  const pts: TrendPoint[] = trend.data ?? []
  const errRate = item.error_rate ?? Math.max(0, 1 - item.availability)

  const stats = [
    { label: '请求成功率 (2xx/3xx)', value: fmtAvail(item.availability), color: item.breach ? 'var(--cds-error)' : 'var(--cds-success)' },
    { label: '总错误率 (非 2xx/3xx)', value: fmtPct(errRate, 3), color: errRate > 0.01 ? 'var(--cds-error)' : 'var(--cds-text-primary)' },
    { label: '所属微服务', value: item.service || '未匹配服务', color: 'var(--cds-text-primary)' },
    { label: '平均延迟 (Avg)', value: fmtMs(item.latency_avg ?? 0), color: 'var(--cds-text-primary)' },
    { label: 'P95 线延迟', value: fmtMs(item.latency_p95), color: 'var(--cds-info)' },
    { label: 'P99 线延迟', value: fmtMs(item.latency_p99), color: 'var(--cds-warning)' },
  ]

  return (
    <Sheet open onOpenChange={(next) => { if (!next) onClose() }}>
      <SheetContent width={920}>
        <SheetHeader
          extra={
            <CdsButton
              size="xs"
              icon={<FileSearch size="1em" />}
              onClick={() => navigate(`/logs?tab=k8s&keyword=${encodeURIComponent(item.path)}`)}
            >
              前往日志查询排查
            </CdsButton>
          }
        >
          <SheetTitle style={{ fontFamily: "'JetBrains Mono', monospace", wordBreak: 'break-all' }}>
            {item.domain ? `${item.domain}${item.path}` : item.path}
          </SheetTitle>
          <SheetDescription>
            {displayDomain} · {item.service ? `所属服务 ${item.service} · ` : ''}SLO {(item.slo * 100).toFixed(2)}%
          </SheetDescription>
        </SheetHeader>
        <SheetBody>
          <div style={{ marginBottom: 14, display: 'flex', alignItems: 'center', gap: 8 }}>
            <VerdictTag breach={item.breach} />
            {item.service && (
              <Tag>
                <Mono style={{ fontSize: 11 }}>{item.service}</Mono>
              </Tag>
            )}
          </div>

          {trend.loading && !trend.data ? <Loading /> : <LatencyMiniChart pts={pts} range={range} />}

          <StatGrid stats={stats} />

          <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-tertiary)', marginBottom: 12 }}>统计摘要</div>
          <Timeline
            style={{ marginBottom: 20 }}
            items={[
              {
                color: 'var(--cds-interact)',
                children: (
                  <SummaryLine
                    text={`窗口内累计请求 ${fmtReq(item.total_requests)} 次 · 30d 累计请求 ${fmtReq(item.budget_total_requests ?? 0)} 次`}
                    time={`统计窗口 ${range}（已排除 WebSocket）`}
                  />
                ),
              },
              {
                color: burnColor(item.burn_rate),
                children: (
                  <SummaryLine
                    text={`30d 错误预算剩余 ${(item.error_budget_remaining * 100).toFixed(1)}% · 剩余错误配额 ${item.budget_remaining_errors ?? 0} 次`}
                    time="错误预算账本（2xx/3xx 成功口径）"
                  />
                ),
              },
              {
                color: 'var(--cds-text-muted)',
                children: (
                  <SummaryLine
                    text={`平均 ${fmtMs(item.latency_avg ?? 0)} · P50 ${fmtMs(item.latency_p50 ?? 0)} · P95 ${fmtMs(item.latency_p95)} · P99 ${fmtMs(item.latency_p99)}`}
                    time="接口响应延迟分布"
                  />
                ),
              },
            ]}
          />

          <RequestList key={`${exactDomain}|${item.path}|${range}`} domain={exactDomain} path={item.path} range={range} />
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}

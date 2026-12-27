// 首屏态势带：四格「有没有事」。
//
// 作战台的第一屏只回答一个问题——现在有没有事、事在哪。所有细节都在下方分区，
// 这里每格只给一个数字、一个状态点、一行次要信息，整格可点直接下钻到对应专页。
//
// 数据来自 GET /api/k8s/overview/summary（服务端分项聚合 + 分项独立降级）：
// 某一格取数失败时只有那一格显示「—」并给出原因，其余三格照常。
import { useNavigate } from 'react-router-dom'
import { SimpleTooltip } from '../../components/ui/tooltip'
import type { OverviewSummary, SectionEnvelope } from '../../api/types'
import { Card, Dot, RollingNumber, SkeletonSweep } from '../../components/ui'
import { age } from '../../lib/format'
import { useClaudeRovingFocus } from '../../hooks/useClaudeRovingFocus'
import { THRESHOLDS } from './thresholds'

/** 语义色令牌（引用 styles/tokens.css CDS 4.0，随主题明暗自动重映射） */
const TONE_COLOR = {
  good: 'var(--cds-success)',
  warn: 'var(--cds-warning)',
  bad: 'var(--cds-error)',
  idle: 'var(--cds-text-muted)',
} as const
type Tone = keyof typeof TONE_COLOR

interface Cell {
  label: string
  value: string
  numericValue?: number
  sub: string
  tone: Tone
  to: string
  /** 该分项的取数状态，用于渲染「—」与失败原因 */
  env: SectionEnvelope<unknown>
}

/** 距今小时数；无法解析时返回 undefined */
function hoursSince(iso?: string): number | undefined {
  if (!iso) return undefined
  const t = new Date(iso).getTime()
  if (Number.isNaN(t)) return undefined
  return (Date.now() - t) / 3_600_000
}

function buildCells(s: OverviewSummary): Cell[] {
  const alerts = s.alerts.data
  const sla = s.sla.data
  const backup = s.backup.data
  const oom = s.oom.data

  const backupHours = hoursSince(backup?.last_success_at)

  return [
    {
      label: 'firing 告警',
      env: s.alerts,
      value: alerts ? String(alerts.firing) : '—',
      numericValue: alerts && Number.isInteger(alerts.firing) && alerts.firing >= 0 ? alerts.firing : undefined,
      sub: alerts
        ? alerts.critical > 0
          ? `${alerts.critical} 条 critical`
          : alerts.firing > 0
            ? '无 critical'
            : `${alerts.silenced} 条静默中`
        : '',
      tone: !alerts ? 'idle' : alerts.critical > 0 ? 'bad' : alerts.firing > 0 ? 'warn' : 'good',
      to: '/alerts',
    },
    {
      label: 'SLA 可用率 · 24h',
      env: s.sla,
      value: sla ? `${(sla.availability > 0 && sla.availability <= 1 ? sla.availability * 100 : sla.availability).toFixed(2)}%` : '—',
      sub: sla
        ? `错误预算剩余 ${(Math.abs(sla.error_budget_remaining) <= 1 && sla.availability <= 1 ? sla.error_budget_remaining * 100 : sla.error_budget_remaining).toFixed(1)}% · 燃烧率 ${sla.burn_rate.toFixed(2)}`
        : '',
      tone: !sla
        ? 'idle'
        : (sla.availability > 0 && sla.availability <= 1 ? sla.availability * 100 : sla.availability) < THRESHOLDS.slaBad
          ? 'bad'
          : (sla.availability > 0 && sla.availability <= 1 ? sla.availability * 100 : sla.availability) < THRESHOLDS.slaWarn
            ? 'warn'
            : 'good',
      to: '/sla',
    },
    {
      label: '最近备份',
      env: s.backup,
      value: backup ? (backup.last_success_at ? age(backup.last_success_at) : '无') : '—',
      sub: backup
        ? backup.failed_recent > 0
          ? `24h 内 ${backup.failed_recent} 次失败`
          : `${backup.total_schedules} 个策略 · ${backup.paused_schedules} 个暂停`
        : '',
      tone: !backup
        ? 'idle'
        : backupHours === undefined || backup.failed_recent > 0
          ? 'bad'
          : backupHours > THRESHOLDS.backupStaleHours
            ? 'warn'
            : 'good',
      to: '/backup',
    },
    {
      label: '自动 Dump',
      env: s.oom,
      value: oom ? String(oom.triggered) : '—',
      numericValue: oom && Number.isInteger(oom.triggered) && oom.triggered >= 0 ? oom.triggered : undefined,
      sub: oom
        ? oom.last_oom_at
          ? `最近 OOM ${age(oom.last_oom_at)}`
          : oom.running
            ? '监听中 · 暂未发现 OOM'
            : '未运行'
        : '',
      // 累计触发数是「已处理」而非「有事」，因此不判红；仅未运行时置灰
      tone: !oom ? 'idle' : oom.running ? 'good' : 'idle',
      to: '/diagnosis',
    },
  ]
}

export function SituationStrip({ summary }: { summary: OverviewSummary | null }) {
  const navigate = useNavigate()
  const cells = summary ? buildCells(summary) : []
  const { getItemProps } = useClaudeRovingFocus(4, {
    orientation: 'horizontal',
    loop: true,
    onSelect: (idx) => {
      const target = cells[idx]
      if (target) navigate(target.to)
    },
  })

  return (
    <div className="mb-4 grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
      {(cells.length ? cells : Array.from({ length: 4 })).map((cell, i) => {
        const c = cell as Cell | undefined
        const failed = c && !c.env.data && c.env.error
        const body = (
          <Card
            pad="14px 16px 13px"
            className={`h-full min-w-0 overflow-hidden rounded-bento ${c ? 'cursor-pointer' : 'cursor-default'}`}
            onClick={c ? () => navigate(c.to) : undefined}
          >
            {c ? (
              <>
                <div className="flex min-h-[18px] min-w-0 items-center gap-2">
                  <Dot color={TONE_COLOR[c.tone]} pulse={c.tone === 'bad'} />
                  <span className="truncate text-footnote font-medium text-[var(--cds-text-secondary)]">
                    {c.label}
                  </span>
                  {c.env.stale && (
                    <span className="shrink-0 text-caption font-medium text-[var(--cds-warning)]">陈旧</span>
                  )}
                </div>
                <div
                  className={`mt-2.5 min-h-[30px] text-[26px] font-semibold leading-[1.15] tracking-[-0.03em] tabular-nums ${
                    failed ? 'text-[var(--cds-text-muted)]' : 'text-[var(--cds-text-primary)]'
                  }`}
                >
                  {c.numericValue !== undefined ? <RollingNumber value={c.numericValue} /> : c.value}
                </div>
                <div className="mt-2 min-h-[18px] truncate text-footnote font-normal text-[var(--cds-text-tertiary)] tabular-nums">
                  {failed ? c.env.error : c.sub}
                </div>
              </>
            ) : (
              <>
                <div className="flex h-[18px] min-w-0 items-center gap-2">
                  <SkeletonSweep width={9} height={9} radius={999} motion="lockstep" className="shrink-0" />
                  <SkeletonSweep width="54%" height={13} radius={5} index={i} />
                </div>
                <div className="mt-2.5 flex h-[30px] items-center">
                  <SkeletonSweep width="46%" height={22} radius={6} index={i} />
                </div>
                <div className="mt-2 flex h-[18px] items-center">
                  <SkeletonSweep width="74%" height={12} radius={5} index={i} />
                </div>
              </>
            )}
          </Card>
        )
        // 失败/陈旧时把原因挂到 tooltip，格子本身保持简洁
        const rovingProps = getItemProps(i)
        return c?.env.error ? (
          <SimpleTooltip key={i} title={c.env.error}>
            <div {...rovingProps} className="min-w-0 rounded-bento">
              {body}
            </div>
          </SimpleTooltip>
        ) : (
          <div key={i} {...rovingProps} className="min-w-0 rounded-bento">
            {body}
          </div>
        )
      })}
    </div>
  )
}

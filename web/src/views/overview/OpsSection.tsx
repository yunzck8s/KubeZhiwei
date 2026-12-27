// 总览分区 4 · 运维作业。
//
// 回答「那些兼职跑着的保障还在不在干活」——备份、自动 Dump。
// 备份的汇总数字已在服务端聚合（态势带同源），这里补充明细；
// Warning 事件流从原来的 30 条全量收窄到 8 条：/api/k8s/events 实际是拉全集群
// events 再在 Go 里排序截断，limit 并没传给 apiserver，是本页最重的「看起来很便宜」的调用。
import { Link } from 'react-router-dom'
import type { EventItem, OverviewBackupStat, OverviewOomStat, SectionEnvelope } from '../../api/types'
import { Card, CardTitle, EmptyState, ErrorState, Loading, Mono } from '../../components/ui'
import { age } from '../../lib/format'

/** 单行「标签 — 值」，值右对齐并可着色 */
function Row({ label, value, tone }: { label: string; value: string; tone?: string }) {
  return (
    <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 12 }}>
      <span style={{ fontSize: 13, fontWeight: 400, color: 'var(--cds-text-secondary)' }}>{label}</span>
      <span className="tabular-nums" style={{ fontSize: 13, fontWeight: 600, color: tone ?? 'var(--cds-text-primary)' }}>{value}</span>
    </div>
  )
}

export function OpsSection({
  backup,
  oom,
  events,
}: {
  backup: SectionEnvelope<OverviewBackupStat>
  oom: SectionEnvelope<OverviewOomStat>
  events: { data: EventItem[]; hasData: boolean; loading: boolean; error: string | null }
}) {
  const b = backup.data
  const o = oom.data

  return (
    <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr 380px', gap: 16 }}>
      <Card>
        <CardTitle
          extra={
            <Link to="/backup" style={{ fontSize: 12, color: 'var(--cds-interact-text)', fontWeight: 500 }}>
              备份 →
            </Link>
          }
        >
          备份保障
        </CardTitle>
        {backup.error && !b ? (
          <EmptyState title="备份状态暂不可用" hint={backup.error} pending />
        ) : !b ? (
          <Loading />
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 11 }}>
            <Row
              label="最近成功备份"
              value={b.last_success_at ? age(b.last_success_at) : '从无成功记录'}
              tone={b.last_success_at ? undefined : 'var(--cds-error)'}
            />
            <Row
              label="24h 内失败"
              value={`${b.failed_recent} 次`}
              tone={b.failed_recent > 0 ? 'var(--cds-error)' : 'var(--cds-success)'}
            />
            <Row label="备份策略" value={`${b.total_schedules} 个`} />
            <Row
              label="已暂停策略"
              value={`${b.paused_schedules} 个`}
              tone={b.paused_schedules > 0 ? 'var(--cds-warning)' : undefined}
            />
          </div>
        )}
      </Card>

      <Card>
        <CardTitle
          extra={
            <Link to="/diagnosis" style={{ fontSize: 12, color: 'var(--cds-interact-text)', fontWeight: 500 }}>
              内存诊断 →
            </Link>
          }
        >
          OOM 自动 Dump
        </CardTitle>
        {oom.error && !o ? (
          <EmptyState title="自动 Dump 未启用" hint={oom.error} pending />
        ) : !o ? (
          <Loading />
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 11 }}>
            <Row
              label="监听状态"
              value={o.running ? '运行中' : '已停止'}
              tone={o.running ? 'var(--cds-success)' : 'var(--cds-text-tertiary)'}
            />
            <Row label="累计发现 OOM" value={`${o.oom_found} 次`} />
            <Row label="累计触发 Dump" value={`${o.triggered} 次`} />
            <Row label="最近一次 OOM" value={o.last_oom_at ? age(o.last_oom_at) : '无记录'} />
          </div>
        )}
      </Card>

      <Card>
        <CardTitle
          extra={
            <Link to="/events" style={{ fontSize: 12, color: 'var(--cds-interact-text)', fontWeight: 500 }}>
              全部事件 →
            </Link>
          }
        >
          Warning 事件
        </CardTitle>
        {events.loading && !events.hasData ? (
          <Loading />
        ) : events.error && !events.hasData ? (
          <ErrorState message={events.error} />
        ) : events.data.length === 0 ? (
          <EmptyState title="无 Warning 事件" hint="最近的集群事件里没有 Warning。" />
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 2, margin: '0 -6px' }}>
            {events.data.map((ev, i) => (
              <div key={i} style={{ display: 'flex', gap: 10, padding: '8px 6px', borderRadius: 8 }}>
                <span
                  style={{
                    width: 7,
                    height: 7,
                    borderRadius: '50%',
                    background: 'var(--cds-warning)',
                    marginTop: 5,
                    flex: 'none',
                  }}
                />
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 7 }}>
                    <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-warning)' }}>{ev.reason}</span>
                    <Mono
                      style={{
                        fontSize: 11,
                        color: 'var(--cds-text-tertiary)',
                        fontWeight: 400,
                        whiteSpace: 'nowrap',
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                      }}
                    >
                      {ev.object}
                    </Mono>
                  </div>
                  <div
                    style={{
                      fontSize: 12,
                      color: 'var(--cds-text-secondary)',
                      fontWeight: 400,
                      marginTop: 3,
                      lineHeight: 1.5,
                    }}
                  >
                    {ev.message}
                  </div>
                </div>
              </div>
            ))}
          </div>
        )}
      </Card>
    </div>
  )
}

// 活动告警「按服务 / 按规则聚合」视图：单实例账本行、多实例分组头与子行。
// 来自原 ActiveAlertsPanel.tsx 的 groups.map（L~545-1080；antd Tag / Tooltip / RightOutlined 换成 Badge / SimpleTooltip / lucide，其余原样）。
import { ChevronRight } from 'lucide-react'
import type { ReactElement } from 'react'
import type { ActiveAlert, AlertReportSummary } from '../../api/alerts'
import { RowActions } from '../../components/list'
import type { RowAction } from '../../components/list'
import { CdsButton, Mono, StatusDot, WriteOnly } from '../../components/ui'
import { Badge as Tag, TAG_COLOR_TO_TONE } from '../../components/ui/badge'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { LabelFilterChipButton } from './LabelFilterChipButton'
import { ReportBadgePill } from './ReportBadgePill'
import { SUB_BLOCK_LIMIT, findMatchingReport } from './activeAlertsModel'
import {
  cleanAnnotationText,
  extractAlertEntity,
  extractUniqueRowLabels,
  extractVisibleCommonLabels,
  fmtShortTime,
  fmtTime,
  sevOf,
  sinceCn,
} from './alertModel'
import type { AlertGroup, AlertViewMode } from './alertModel'
import { groupServiceSeed } from './serviceSilenceModel'

interface SharedProps {
  viewMode: AlertViewMode
  selectedFingerprint: string | null
  reportByAlertKey: Map<string, AlertReportSummary>
  reportByFingerprint: Map<string, AlertReportSummary>
  onSelectAlert: (a: ActiveAlert) => void
  onOpenReport: (reportId: string) => void
  onToggleLabelFilter: (name: string, value: string, equal: boolean) => void
  rowActions: (a: ActiveAlert) => RowAction[]
}

const stop = (e: { stopPropagation: () => void }) => e.stopPropagation()

function StatusTags({ a }: { a: ActiveAlert }) {
  return (
    <>
      {a.status === 'silenced' && <Tag tone="neutral">已静默</Tag>}
      {a.status === 'inhibited' && <Tag tone="neutral">被抑制</Tag>}
    </>
  )
}

function SinceTip({ a, children }: { a: ActiveAlert; children: ReactElement }) {
  return <SimpleTooltip title={`触发于 ${fmtTime(a.starts_at)}`}>{children}</SimpleTooltip>
}

/** 单实例分组直接扁平化为单行账本，消除「1 条卡片包 1 条子行」冗余噪音 */
function SingleAlertRow({ grp, isLastGroup, barColor, onSilenceGroup, ...p }: SharedProps & {
  grp: AlertGroup
  isLastGroup: boolean
  barColor: string
  onSilenceGroup: (group: AlertGroup) => void
}) {
  const { viewMode, selectedFingerprint, reportByAlertKey, reportByFingerprint, onSelectAlert, onOpenReport, onToggleLabelFilter, rowActions } = p
  const a = grp.alerts[0]
  const ent = extractAlertEntity(a.labels, a.annotations)
  const sev = sevOf(a)
  const summary = cleanAnnotationText(a.annotations.summary || a.annotations.description)
  const report = findMatchingReport(a, reportByAlertKey, reportByFingerprint)
  const selected = selectedFingerprint === a.fingerprint
  const rowLabels = extractUniqueRowLabels(a.labels, {}).slice(0, 4)

  return (
    <div
      onClick={() => onSelectAlert(a)}
      className="cds-alerts-ledger-row"
      data-selected={selected ? 'true' : undefined}
      style={{
        position: 'relative',
        display: 'flex',
        alignItems: 'flex-start',
        justifyContent: 'space-between',
        gap: 16,
        padding: '13px 16px 13px 18px',
        borderBottom: isLastGroup ? 'none' : 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
        borderLeft: `3px solid ${selected ? 'var(--cds-interact)' : barColor}`,
        cursor: 'pointer',
      }}
    >
      <div style={{ flex: 1, minWidth: 0 }}>
        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          <Tag tone={TAG_COLOR_TO_TONE[sev.tag]}>{sev.label}</Tag>
          <StatusTags a={a} />
          <span style={{ fontSize: 14, fontWeight: 600, color: 'var(--cds-text-primary)' }}>
            {viewMode === 'service' ? (
              <>
                {ent.scope && <span style={{ color: 'var(--cds-text-tertiary)', fontWeight: 400 }}>{ent.scope}/</span>}
                {ent.service}
              </>
            ) : (
              a.labels.alertname || '未命名告警'
            )}
          </span>
          <span style={{ fontSize: 13, color: 'var(--cds-text-tertiary)' }}>
            {viewMode === 'service'
              ? `${a.labels.alertname || '未命名告警'}${ent.subTarget ? ` · ${ent.subTarget}` : ''}`
              : `${ent.scope ? `${ent.scope}/` : ''}${ent.service}${ent.subTarget ? ` · ${ent.subTarget}` : ''}`}
          </span>
          <ReportBadgePill report={report} onOpenReport={onOpenReport} />
        </div>

        {summary && (
          <SimpleTooltip title={summary}>
            <div
              className="line-clamp-1"
              style={{ marginTop: 5, fontSize: 13, color: a.status === 'firing' ? 'var(--cds-text-secondary)' : 'var(--cds-text-tertiary)' }}
            >
              {summary}
            </div>
          </SimpleTooltip>
        )}

        {(rowLabels.length > 0 || a.silenced_by || (a.inhibited_by?.length ?? 0) > 0) && (
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap', marginTop: 6 }}>
            {a.silenced_by && (
              <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                静默规则：{a.silenced_by.comment || a.silenced_by.created_by}
              </span>
            )}
            {a.status === 'inhibited' && a.inhibited_by && a.inhibited_by.length > 0 && (
              <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>被上游严重告警抑制</span>
            )}
            {rowLabels.map(([k, v]) => (
              <LabelFilterChipButton key={k} k={k} v={v} onToggle={onToggleLabelFilter} />
            ))}
          </div>
        )}
      </div>

      <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexShrink: 0 }}>
        <SinceTip a={a}>
          <div className="tabular-nums" style={{ textAlign: 'right' }}>
            <div style={{ fontSize: 13, fontWeight: 500, color: 'var(--cds-text-primary)' }}>{sinceCn(a.starts_at)}</div>
            <div className="cds-col-optional" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
              {fmtShortTime(a.starts_at)}
            </div>
          </div>
        </SinceTip>
        {viewMode === 'service' && groupServiceSeed(grp.alerts) && (
          <WriteOnly perm="alert.write" scopeLevel="cluster" cluster={a.labels.cluster}>
            <CdsButton size="xs" variant="secondary" onClick={(e) => { stop(e); onSilenceGroup(grp) }}>
              服务静默
            </CdsButton>
          </WriteOnly>
        )}
        <div onClick={stop}>
          <RowActions items={rowActions(a)} />
        </div>
      </div>
    </div>
  )
}

/** 多实例聚合分组：组头（提升共性摘要与公共标签） + 结构化发丝线子行 */
function AlertGroupBlock({
  grp,
  isLastGroup,
  barColor,
  collapsed,
  expandedSub,
  groupResolving,
  onToggleCollapsed,
  onToggleExpandedSub,
  onSilenceGroup,
  onResolveGroup,
  ...p
}: SharedProps & {
  grp: AlertGroup
  isLastGroup: boolean
  barColor: string
  collapsed: boolean
  expandedSub: boolean
  groupResolving: boolean
  onToggleCollapsed: () => void
  onToggleExpandedSub: () => void
  onSilenceGroup: (group: AlertGroup) => void
  onResolveGroup: (group: AlertGroup) => void
}) {
  const { viewMode, selectedFingerprint, reportByAlertKey, reportByFingerprint, onSelectAlert, onOpenReport, onToggleLabelFilter, rowActions } = p
  const visibleAlerts = expandedSub ? grp.alerts : grp.alerts.slice(0, SUB_BLOCK_LIMIT)
  const hiddenSubCount = Math.max(0, grp.alerts.length - SUB_BLOCK_LIMIT)
  const commonChips = extractVisibleCommonLabels(grp.commonLabels, viewMode).slice(0, 4)

  return (
    <div
      style={{
        borderBottom: isLastGroup ? 'none' : 'var(--cds-ring-hairline) solid var(--cds-border)',
        borderLeft: `3px solid ${barColor}`,
      }}
    >
      {/* 分组头部 */}
      <div
        role="button"
        tabIndex={0}
        aria-expanded={!collapsed}
        onClick={onToggleCollapsed}
        onKeyDown={(e) => {
          // 只响应分组头自己的按键；内部的筛选标签、整组静默 / 恢复按钮各自处理 Enter / Space
          if (e.target !== e.currentTarget || (e.key !== 'Enter' && e.key !== ' ')) return
          e.preventDefault()
          onToggleCollapsed()
        }}
        className="cds-alerts-group-head"
        style={{
          display: 'flex',
          alignItems: 'flex-start',
          justifyContent: 'space-between',
          gap: 12,
          padding: '12px 16px 12px 15px',
          cursor: 'pointer',
        }}
      >
        <div style={{ flex: 1, minWidth: 0 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
            <ChevronRight
              size={11}
              aria-hidden="true"
              style={{
                color: 'var(--cds-text-tertiary)',
                transform: collapsed ? 'none' : 'rotate(90deg)',
                transition: 'transform 150ms var(--cds-ease-swift)',
              }}
            />
            <Tag tone={TAG_COLOR_TO_TONE[grp.worstSev.tag]}>{grp.worstSev.label}</Tag>
            <span style={{ fontSize: 14, fontWeight: 600, color: 'var(--cds-text-primary)' }}>
              {grp.scopeLabel && <span style={{ color: 'var(--cds-text-tertiary)', fontWeight: 400 }}>{grp.scopeLabel}/</span>}
              {grp.displayTitle}
            </span>
            <span
              className="tabular-nums"
              style={{
                fontSize: 12,
                padding: '1px 8px',
                borderRadius: 999,
                background: 'var(--cds-surface-3)',
                color: 'var(--cds-text-secondary)',
                fontWeight: 500,
              }}
            >
              {grp.firingInGroup > 0 ? `触发 ${grp.firingInGroup} / 共 ${grp.alerts.length} 条` : `已拦截 ${grp.alerts.length} 条`}
            </span>
            {viewMode === 'karma' && grp.distinctServices > 1 && (
              <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                波及 {grp.distinctServices} 个服务
              </span>
            )}
          </div>

          {grp.commonSummary && (
            <SimpleTooltip title={grp.commonSummary}>
              <div className="line-clamp-1" style={{ marginTop: 5, paddingLeft: 19, fontSize: 13, color: 'var(--cds-text-secondary)' }}>
                {grp.commonSummary}
              </div>
            </SimpleTooltip>
          )}

          {commonChips.length > 0 && (
            <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap', marginTop: 6, paddingLeft: 19 }}>
              {commonChips.map(([k, v]) => (
                <LabelFilterChipButton key={k} k={k} v={v} onToggle={onToggleLabelFilter} />
              ))}
            </div>
          )}
        </div>

        <div onClick={stop} style={{ display: 'flex', alignItems: 'center', gap: 8, flexShrink: 0 }}>
          <span className="tabular-nums cds-col-optional" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
            最久 {sinceCn(grp.oldestStartsAt)}
          </span>
          <WriteOnly perm="alert.write" scopeLevel="cluster" cluster={grp.alerts[0].labels.cluster}>
            <CdsButton size="xs" variant="secondary" onClick={() => onSilenceGroup(grp)}>
              {viewMode === 'service' && groupServiceSeed(grp.alerts) ? '服务静默' : '整组静默'}
            </CdsButton>
            {grp.firingInGroup > 0 && (
              <CdsButton size="xs" variant="ghost" loading={groupResolving} onClick={() => onResolveGroup(grp)}>
                整组恢复
              </CdsButton>
            )}
          </WriteOnly>
        </div>
      </div>

      {/* 分组实例列表 */}
      {!collapsed && (
        <div style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
          {visibleAlerts.map((a, idx) => {
            const ent = extractAlertEntity(a.labels, a.annotations)
            const sev = sevOf(a)
            const summary = cleanAnnotationText(a.annotations.summary || a.annotations.description)
            const showInstanceSummary = Boolean(summary) && summary !== grp.commonSummary
            const uniqueChips = extractUniqueRowLabels(a.labels, grp.commonLabels).slice(0, 3)
            const report = findMatchingReport(a, reportByAlertKey, reportByFingerprint)
            const selected = selectedFingerprint === a.fingerprint

            const primarySubIdentity =
              viewMode === 'service' ? a.labels.alertname || '未命名告警' : `${ent.scope ? `${ent.scope}/` : ''}${ent.service}`
            const secondarySubIdentity =
              viewMode === 'service' ? ent.subTarget || a.labels.pod || a.labels.instance || '' : ent.subTarget

            return (
              <div
                key={a.fingerprint}
                onClick={() => onSelectAlert(a)}
                className="cds-alerts-ledger-row"
                data-selected={selected ? 'true' : undefined}
                style={{
                  display: 'flex',
                  alignItems: 'center',
                  justifyContent: 'space-between',
                  gap: 12,
                  padding: '10px 16px 10px 34px',
                  borderBottom:
                    idx < visibleAlerts.length - 1 || hiddenSubCount > 0
                      ? 'var(--cds-ring-hairline) solid var(--cds-border-subtle)'
                      : 'none',
                  boxShadow: selected ? 'inset 3px 0 0 var(--cds-interact)' : 'none',
                  cursor: 'pointer',
                }}
              >
                <div style={{ flex: 1, minWidth: 0 }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                    <StatusDot color={a.status === 'firing' ? sev.c : 'var(--cds-text-tertiary)'} />
                    <span
                      style={{
                        fontSize: 13,
                        fontWeight: 500,
                        color: a.status === 'firing' ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)',
                      }}
                    >
                      {primarySubIdentity}
                    </span>
                    {secondarySubIdentity && (
                      <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>{secondarySubIdentity}</Mono>
                    )}
                    <StatusTags a={a} />
                    <ReportBadgePill report={report} onOpenReport={onOpenReport} />
                    {uniqueChips.map(([k, v]) => (
                      <LabelFilterChipButton key={k} k={k} v={v} onToggle={onToggleLabelFilter} />
                    ))}
                  </div>

                  {showInstanceSummary && (
                    <SimpleTooltip title={summary}>
                      <div className="line-clamp-1" style={{ marginTop: 4, paddingLeft: 14, fontSize: 13, color: 'var(--cds-text-secondary)' }}>
                        {summary}
                      </div>
                    </SimpleTooltip>
                  )}
                </div>

                <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexShrink: 0 }}>
                  <SinceTip a={a}>
                    <span className="tabular-nums" style={{ fontSize: 13, color: 'var(--cds-text-secondary)' }}>
                      {sinceCn(a.starts_at)}
                    </span>
                  </SinceTip>
                  <div onClick={stop}>
                    <RowActions items={rowActions(a)} />
                  </div>
                </div>
              </div>
            )
          })}

          {hiddenSubCount > 0 && (
            <button
              type="button"
              onClick={onToggleExpandedSub}
              className="tabular-nums cds-hover-ghost"
              style={{
                width: '100%',
                padding: '8px 34px',
                border: 'none',
                background: 'transparent',
                color: 'var(--cds-text-tertiary)',
                fontSize: 12,
                fontFamily: 'inherit',
                textAlign: 'left',
                cursor: 'pointer',
              }}
            >
              {expandedSub ? '收起已展开实例' : `展开其余 ${hiddenSubCount} 条告警实例`}
            </button>
          )}
        </div>
      )}
    </div>
  )
}

export function ActiveAlertGroups({
  groups,
  collapsedGroups,
  expandedSubGroups,
  resolvingKey,
  onToggleCollapsed,
  onToggleExpandedSub,
  onSilenceGroup,
  onResolveGroup,
  ...shared
}: SharedProps & {
  groups: AlertGroup[]
  collapsedGroups: Record<string, boolean>
  expandedSubGroups: Record<string, boolean>
  resolvingKey: string | null
  onToggleCollapsed: (groupKey: string) => void
  onToggleExpandedSub: (groupKey: string) => void
  onSilenceGroup: (group: AlertGroup) => void
  onResolveGroup: (group: AlertGroup) => void
}) {
  return (
    <div>
      {groups.map((grp, grpIdx) => {
        const isLastGroup = grpIdx === groups.length - 1
        const barColor = grp.firingInGroup > 0 ? grp.worstSev.c : 'var(--cds-border-strong)'
        if (grp.alerts.length === 1) {
          return <SingleAlertRow key={grp.groupKey} grp={grp} isLastGroup={isLastGroup} barColor={barColor} onSilenceGroup={onSilenceGroup} {...shared} />
        }
        return (
          <AlertGroupBlock
            key={grp.groupKey}
            grp={grp}
            isLastGroup={isLastGroup}
            barColor={barColor}
            collapsed={Boolean(collapsedGroups[grp.groupKey])}
            expandedSub={Boolean(expandedSubGroups[grp.groupKey])}
            groupResolving={resolvingKey === `group:${grp.groupKey}`}
            onToggleCollapsed={() => onToggleCollapsed(grp.groupKey)}
            onToggleExpandedSub={() => onToggleExpandedSub(grp.groupKey)}
            onSilenceGroup={onSilenceGroup}
            onResolveGroup={onResolveGroup}
            {...shared}
          />
        )
      })}
    </div>
  )
}

// K8s 写操作服务端预检与风险提示条 (ToolPreviewBanner) - CDS 2.0
// 严格遵守单闭合边框铁律：仅使用 Surface 3 / tint 底衬 + 左侧色条 + cds-sandbox，不叠加内层闭合边框。
import { useState } from 'react'
import { ChevronDown, ChevronUp } from 'lucide-react'
import type { K8sToolPreviewResponse } from '../../api/ai'
import type { ClientDecisionRisk } from '../../lib/toolDecisionPolicy'
import { CdsButton, Spinner, StatusDot } from '../ui'

const MONO = 'var(--cds-font-mono)'

export interface ToolPreviewBannerProps {
  preview: K8sToolPreviewResponse | null
  loading: boolean
  error: string | null
  clientRisk: ClientDecisionRisk
  sidecarRiskWarning?: string
}

function dedupeMessages(items: Array<string | null | undefined>): string[] {
  const out: string[] = []
  for (const item of items) {
    const t = (item ?? '').trim()
    if (t && !out.includes(t)) out.push(t)
  }
  return out
}

function renderDiffLineStyle(line: string): { background?: string; color: string } {
  if (line.startsWith('+++') || line.startsWith('---')) {
    return { color: 'var(--cds-text-tertiary)' }
  }
  if (line.startsWith('@@')) {
    return { background: 'var(--cds-tint-info)', color: 'var(--cds-info)' }
  }
  if (line.startsWith('+')) {
    return { background: 'var(--diffs-addition-bg)', color: 'var(--diffs-addition-fg)' }
  }
  if (line.startsWith('-')) {
    return { background: 'var(--diffs-deletion-bg)', color: 'var(--diffs-deletion-fg)' }
  }
  return { color: 'var(--cds-text-secondary)' }
}

export function ToolPreviewBanner({
  preview,
  loading,
  error,
  clientRisk,
  sidecarRiskWarning,
}: ToolPreviewBannerProps) {
  const [diffExpanded, setDiffExpanded] = useState(true)

  const isSystemNs = Boolean(preview?.system_namespace || clientRisk.systemNamespace)
  const isBlocked = Boolean(preview?.blocked)
  const isHighRisk =
    isBlocked ||
    isSystemNs ||
    preview?.risk_level === 'high' ||
    clientRisk.riskLevel === 'high' ||
    Boolean(sidecarRiskWarning)

  const highRiskMessages = dedupeMessages([
    sidecarRiskWarning,
    ...clientRisk.reasons,
    ...(preview?.risk_reasons ?? []),
    ...(isHighRisk ? (preview?.warnings ?? []) : []),
  ])

  const amberWarnings = isHighRisk ? [] : dedupeMessages(preview?.warnings ?? [])
  const dryRun = preview?.dry_run_error
    ? { kind: 'error', color: 'var(--cds-error)', label: 'Dry-Run 失败' } as const
    : preview?.dry_run_ok
      ? { kind: 'ready', color: 'var(--cds-success)', label: 'Dry-Run 通过' } as const
      : { kind: 'muted', color: 'var(--cds-text-tertiary)', label: 'Dry-Run 未执行' } as const
  const managedBy = preview?.managed_by
  const diffLines = preview?.diff ? preview.diff.split('\n') : []
  const diffStats = diffLines.reduce(
    (acc, line) => {
      if (line.startsWith('+') && !line.startsWith('+++')) acc.add++
      else if (line.startsWith('-') && !line.startsWith('---')) acc.del++
      return acc
    },
    { add: 0, del: 0 },
  )

  const hasContent =
    loading ||
    Boolean(error) ||
    isBlocked ||
    (isHighRisk && highRiskMessages.length > 0) ||
    amberWarnings.length > 0 ||
    Boolean(managedBy) ||
    Boolean(preview?.summary) ||
    Boolean(preview?.dry_run_error) ||
    diffLines.length > 0

  if (!hasContent) return null

  return (
    <div
      style={{
        padding: '0 14px 10px',
        display: 'flex',
        flexDirection: 'column',
        gap: 8,
      }}
    >
      {loading && !preview && (
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 8,
            padding: '7px 10px',
            borderRadius: 8,
            background: 'var(--cds-surface-3)',
            fontSize: 12,
            color: 'var(--cds-text-secondary)',
          }}
        >
          <Spinner size={12} />
          <span>正在执行 K8s 变更预检与 Dry-Run Diff…</span>
        </div>
      )}

      {error && (
        <div
          style={{
            display: 'flex',
            alignItems: 'flex-start',
            gap: 8,
            padding: '8px 10px',
            borderRadius: 8,
            background: 'var(--cds-tint-warning)',
            borderLeft: '3px solid var(--cds-warning)',
            fontSize: 12,
            lineHeight: 1.5,
            color: 'var(--cds-warning)',
          }}
        >
          <StatusDot kind="warning" style={{ marginTop: 4 }} />
          <span>预检请求未完成（{error}），请人工核对下方参数后再决定是否批准。</span>
        </div>
      )}

      {isBlocked && (
        <div
          role="alert"
          style={{
            display: 'flex',
            alignItems: 'flex-start',
            gap: 8,
            padding: '9px 11px',
            borderRadius: 8,
            background: 'var(--cds-tint-error)',
            borderLeft: '3px solid var(--cds-error)',
            fontSize: 12,
            lineHeight: 1.5,
            color: 'var(--cds-error)',
          }}
        >
          <StatusDot kind="error" style={{ marginTop: 4 }} />
          <div style={{ minWidth: 0 }}>
            <div style={{ fontWeight: 'var(--cds-wght-semibold, 580)' }}>操作已被平台安全策略拦截</div>
            <div style={{ color: 'var(--cds-text-primary)', marginTop: 2 }}>
              {preview?.block_reason || '命中平台保护策略，禁止批准执行此操作。'}
            </div>
          </div>
        </div>
      )}

      {isHighRisk && highRiskMessages.length > 0 && (
        <div
          role="alert"
          style={{
            display: 'flex',
            alignItems: 'flex-start',
            gap: 8,
            padding: '9px 11px',
            borderRadius: 8,
            background: 'var(--cds-tint-error)',
            borderLeft: '3px solid var(--cds-error)',
            fontSize: 12,
            lineHeight: 1.5,
          }}
        >
          <StatusDot kind="error" style={{ marginTop: 4 }} />
          <div style={{ flex: 1, minWidth: 0 }}>
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                flexWrap: 'wrap',
                gap: 6,
                fontWeight: 'var(--cds-wght-semibold, 580)',
                color: 'var(--cds-error)',
              }}
            >
              <span>高风险操作预警（仅支持单次确认）</span>
              {isSystemNs && (preview?.namespace || clientRisk.targetNamespace) && (
                <span
                  style={{
                    fontFamily: MONO,
                    fontSize: 11,
                    padding: '1px 6px',
                    borderRadius: 4,
                    background: 'var(--cds-surface-3)',
                    color: 'var(--cds-error)',
                  }}
                >
                  ns: {preview?.namespace || clientRisk.targetNamespace}
                </span>
              )}
            </div>
            <ul style={{ margin: '4px 0 0', paddingLeft: 16, color: 'var(--cds-text-primary)' }}>
              {highRiskMessages.map((msg) => (
                <li key={msg}>{msg}</li>
              ))}
            </ul>
          </div>
        </div>
      )}

      {amberWarnings.length > 0 && (
        <div
          style={{
            display: 'flex',
            alignItems: 'flex-start',
            gap: 8,
            padding: '8px 10px',
            borderRadius: 8,
            background: 'var(--cds-tint-warning)',
            borderLeft: '3px solid var(--cds-warning)',
            fontSize: 12,
            lineHeight: 1.5,
          }}
        >
          <StatusDot kind="warning" style={{ marginTop: 4 }} />
          <ul style={{ margin: 0, paddingLeft: 16, color: 'var(--cds-text-primary)' }}>
            {amberWarnings.map((w) => (
              <li key={w}>{w}</li>
            ))}
          </ul>
        </div>
      )}

      {managedBy && (
        <div
          style={{
            display: 'flex',
            alignItems: 'flex-start',
            gap: 8,
            padding: '8px 10px',
            borderRadius: 8,
            background: 'var(--cds-tint-warning)',
            borderLeft: '3px solid var(--cds-warning)',
            fontSize: 12,
            lineHeight: 1.5,
          }}
        >
          <StatusDot kind="warning" style={{ marginTop: 4 }} />
          <div style={{ minWidth: 0 }}>
            <div style={{ fontWeight: 'var(--cds-wght-semibold, 580)', color: 'var(--cds-warning)' }}>
              托管漂移提示（{managedBy.tool}
              {managedBy.release ? ` · ${managedBy.release}` : ''}）
            </div>
            <div style={{ color: 'var(--cds-text-primary)', marginTop: 2 }}>
              {managedBy.warning || '该资源受外部声明式控制器托管，在线修改可能在下次同步时被覆盖。'}
            </div>
          </div>
        </div>
      )}

      {preview && (preview.summary || preview.dry_run_error) && (
        <div
          style={{
            display: 'flex',
            flexDirection: 'column',
            gap: 6,
            padding: '8px 10px',
            borderRadius: 8,
            background: 'var(--cds-surface-3)',
            fontSize: 12,
          }}
        >
          {preview.summary && (
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8, flexWrap: 'wrap' }}>
              <span style={{ color: 'var(--cds-text-primary)', fontWeight: 500 }}>{preview.summary}</span>
              <span
                style={{
                  display: 'inline-flex',
                  alignItems: 'center',
                  gap: 5,
                  fontSize: 11,
                  fontWeight: 'var(--cds-wght-semibold, 580)',
                  color: dryRun.color,
                }}
              >
                <StatusDot kind={dryRun.kind} />
                <span>{dryRun.label}</span>
              </span>
            </div>
          )}
          {preview.dry_run_error && (
            <div
              style={{
                padding: '6px 8px',
                borderRadius: 6,
                background: 'var(--cds-tint-error)',
                color: 'var(--cds-error)',
                fontFamily: MONO,
                fontSize: 12,
                whiteSpace: 'pre-wrap',
                wordBreak: 'break-word',
              }}
            >
              {preview.dry_run_error}
            </div>
          )}
        </div>
      )}

      {diffLines.length > 0 && (
        <div
          style={{
            borderRadius: 8,
            background: 'var(--cds-surface-3)',
            overflow: 'hidden',
          }}
        >
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              padding: '6px 10px',
              gap: 8,
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
              <span style={{ fontSize: 12, fontWeight: 'var(--cds-wght-semibold, 580)', color: 'var(--cds-text-secondary)' }}>
                Dry-Run Diff 预览
              </span>
              <span className="tabular-nums" style={{ fontFamily: MONO, fontSize: 11, color: 'var(--diffs-addition-fg)' }}>
                +{diffStats.add}
              </span>
              <span className="tabular-nums" style={{ fontFamily: MONO, fontSize: 11, color: 'var(--diffs-deletion-fg)' }}>
                -{diffStats.del}
              </span>
            </div>
            <CdsButton
              size="xs"
              variant="ghost"
              icon={diffExpanded ? <ChevronUp size={11} /> : <ChevronDown size={11} />}
              iconPosition="right"
              onClick={() => setDiffExpanded((v) => !v)}
              style={{ fontSize: 11 }}
            >
              {diffExpanded ? '收起 Diff' : '展开 Diff'}
            </CdsButton>
          </div>
          {diffExpanded && (
            <pre
              className="cds-sandbox"
              style={{
                margin: 0,
                padding: '6px 0',
                fontFamily: MONO,
                fontSize: 12,
                lineHeight: 1.5,
                maxHeight: 240,
                overflowY: 'auto',
                whiteSpace: 'pre-wrap',
                wordBreak: 'break-word',
              }}
            >
              {diffLines.map((line, idx) => {
                const lineStyle = renderDiffLineStyle(line)
                return (
                  <div
                    key={`${idx}:${line.slice(0, 24)}`}
                    style={{
                      padding: '0 10px',
                      ...lineStyle,
                    }}
                  >
                    {line || ' '}
                  </div>
                )
              })}
            </pre>
          )}
        </div>
      )}
    </div>
  )
}

import { useEffect, useMemo, useState } from 'react'
import { ChevronDown, ChevronRight } from 'lucide-react'
import { getSilenceServiceTargets } from '../../api/alerts'
import type { ServiceSilenceScope, ServiceSilenceTargetOption } from '../../api/alerts'
import { getClusters } from '../../api/k8s'
import { CdsButton, Spinner } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Checkbox } from '../../components/ui/checkbox'
import { Combobox } from '../../components/ui/combobox'
import type { SelectOption } from '../../components/ui/combobox-model'
import { Input } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import {
  ALL_SERVICE_SILENCE_SCOPES,
  SERVICE_SILENCE_PRESETS,
  SERVICE_SILENCE_SCOPE_META,
  normalizeServiceScopes,
  scopesForTarget,
  serviceScopeNeeds,
} from './serviceSilenceModel'
import type { ServiceSeed, ServiceTarget } from './serviceSilenceModel'

export interface ServiceSilenceFieldsProps {
  cluster: string
  onClusterChange: (cluster: string) => void
  /** 当前规则仍是旧格式，空 cluster 只匹配无集群标签的告警。 */
  exactCluster: boolean
  target: ServiceTarget
  onTargetChange: (next: ServiceTarget) => void
  /** 用户最后一次手动选定的板块；换选目标时据此推导，不受上一个目标的收窄影响。 */
  scopeIntent: ServiceSilenceScope[] | undefined
  onScopeIntentChange: (next: ServiceSilenceScope[] | undefined) => void
  seed?: ServiceSeed
  isEdit: boolean
  defaultShowDetails: boolean
  candidates: ServiceTarget[]
  resolving: boolean
  lookupFailed: boolean
}

const fieldLabelStyle: React.CSSProperties = {
  fontSize: 12,
  fontWeight: 'var(--cds-wght-medium)',
  color: 'var(--cds-text-secondary)',
}

const targetOptionKey = (
  t: Pick<ServiceSilenceTargetOption, 'application' | 'namespace' | 'deployment'>,
) => `${t.application}\u0000${t.namespace}\u0000${t.deployment}`

function sameScopes(a: readonly ServiceSilenceScope[], b: readonly ServiceSilenceScope[]): boolean {
  return a.length === b.length && a.every((scope, idx) => scope === b[idx])
}

function isValidTargetOption(item: unknown): item is ServiceSilenceTargetOption {
  if (!item || typeof item !== 'object') return false
  const rec = item as Record<string, unknown>
  return (
    typeof rec.application === 'string' &&
    typeof rec.deployment === 'string' &&
    typeof rec.namespace === 'string' &&
    (rec.application.trim() !== '' || rec.deployment.trim() !== '')
  )
}

export function ServiceSilenceFields({
  cluster,
  onClusterChange,
  exactCluster,
  target,
  onTargetChange,
  scopeIntent,
  onScopeIntentChange,
  seed,
  isEdit,
  defaultShowDetails,
  candidates,
  resolving,
  lookupFailed,
}: ServiceSilenceFieldsProps) {
  const [clusters, setClusters] = useState<string[]>([])
  const [targetsState, setTargetsState] = useState<{
    cluster: string
    items: ServiceSilenceTargetOption[]
    error: string | null
  } | null>(null)
  const [showDetails, setShowDetails] = useState(defaultShowDetails)

  useEffect(() => {
    if (isEdit || seed) return
    let alive = true
    getClusters()
      .then((res) => {
        if (!alive) return
        setClusters(Array.isArray(res) ? res.filter((c): c is string => typeof c === 'string') : [])
      })
      .catch(() => {
        if (!alive) return
        setClusters([])
      })
    return () => {
      alive = false
    }
  }, [isEdit, seed])

  useEffect(() => {
    let alive = true
    getSilenceServiceTargets(cluster || undefined)
      .then((res) => {
        if (!alive) return
        const valid = Array.isArray(res?.items) ? res.items.filter(isValidTargetOption) : []
        setTargetsState({ cluster, items: valid, error: null })
      })
      .catch((e: unknown) => {
        if (!alive) return
        setTargetsState({
          cluster,
          items: [],
          error: e instanceof Error ? e.message : '加载候选服务失败',
        })
      })
    return () => {
      alive = false
    }
  }, [cluster])

  const loadingTargets = targetsState?.cluster !== cluster
  const targetOptions = useMemo(
    () => (targetsState?.cluster === cluster ? targetsState.items : []),
    [targetsState, cluster],
  )
  const targetsError = targetsState?.cluster === cluster ? targetsState.error : null

  const selectedScopes = normalizeServiceScopes(target.scopes)
  const { needApp, needWorkload } = serviceScopeNeeds(selectedScopes)

  const optionByKey = useMemo(() => {
    const map = new Map<string, ServiceSilenceTargetOption>()
    for (const opt of targetOptions) {
      map.set(targetOptionKey(opt), opt)
    }
    return map
  }, [targetOptions])

  const currentKey = targetOptionKey(target)
  const selectedOption = optionByKey.get(currentKey) ?? null
  const activeScopesSet = useMemo(
    () => new Set<ServiceSilenceScope>(selectedOption?.active_scopes ?? []),
    [selectedOption],
  )

  const comboboxOptions = useMemo<SelectOption<string>[]>(
    () =>
      targetOptions.map((opt) => {
        const display = opt.application || opt.deployment || opt.namespace
        const subtitle = [opt.namespace, opt.deployment].filter(Boolean).join('/')
        const alertCount = opt.active_alert_count ?? 0
        return {
          value: targetOptionKey(opt),
          label: display,
          description: subtitle || undefined,
          trailing:
            alertCount > 0 ? (
              <Tag tone="warning" className="tabular-nums">
                {alertCount} 告警
              </Tag>
            ) : undefined,
          keywords: [opt.application, opt.deployment, opt.namespace, ...(opt.sources ?? [])]
            .filter(Boolean)
            .join(' '),
        }
      }),
    [targetOptions],
  )

  const commitScopes = (nextScopes: ServiceSilenceScope[]) => {
    const canonical = ALL_SERVICE_SILENCE_SCOPES.filter((scope) => nextScopes.includes(scope))
    const scopes = canonical.length === ALL_SERVICE_SILENCE_SCOPES.length ? undefined : canonical
    onScopeIntentChange(scopes)
    onTargetChange({ ...target, scopes })
  }

  const toggleScope = (scope: ServiceSilenceScope, checked: boolean) => {
    const next = checked
      ? [...selectedScopes, scope]
      : selectedScopes.filter((item) => item !== scope)
    commitScopes(next)
  }

  const handleSelectOption = (key: string | number | null) => {
    if (key == null) return
    const opt = optionByKey.get(String(key))
    if (!opt) return
    const hasApp = opt.application.trim() !== ''
    const hasWorkload = opt.namespace.trim() !== '' && opt.deployment.trim() !== ''
    const nextScopes = scopesForTarget(scopeIntent, opt)
    onTargetChange({
      application: opt.application,
      namespace: opt.namespace,
      deployment: opt.deployment,
      scopes: nextScopes,
    })
    const nextNeeds = serviceScopeNeeds(nextScopes)
    if (
      (nextNeeds.needApp && !hasApp) ||
      (nextNeeds.needWorkload && !hasWorkload)
    ) {
      setShowDetails(true)
    }
  }

  const showClusterSelect = !isEdit && !seed && clusters.length > 1
  const clusterSelectOptions = useMemo(
    () => clusters.map((name) => ({ value: name, label: name })),
    [clusters],
  )

  const selectedCandidateIdx = candidates.findIndex(
    (c) =>
      c.application === target.application &&
      c.namespace === target.namespace &&
      c.deployment === target.deployment,
  )

  return (
    <div className="mb-3 grid gap-3">
      {/* 集群范围 */}
      {showClusterSelect ? (
        <div className="grid grid-cols-[100px_1fr] items-center gap-2">
          <span style={fieldLabelStyle}>集群范围</span>
          <Select<string>
            aria-label="选择集群"
            placeholder="默认集群（含无集群标签）"
            value={cluster || null}
            options={clusterSelectOptions}
            onValueChange={(next) => {
              if (next) onClusterChange(next)
            }}
          />
        </div>
      ) : (
        <div style={fieldLabelStyle}>
          集群范围 · {cluster || (exactCluster ? '仅无集群标签的告警' : '默认集群（含无集群标签）')}
        </div>
      )}

      {resolving ? (
        <span
          style={{
            display: 'inline-flex',
            alignItems: 'center',
            gap: 6,
            fontSize: 12,
            color: 'var(--cds-text-tertiary)',
          }}
        >
          <Spinner size={12} /> 正在查找关联工作负载…
        </span>
      ) : (
        <>
          {seed && candidates.length === 0 && (
            <Alert
              tone="warning"
              title={
                lookupFailed
                  ? '工作负载查询失败，请手动核对并补全关联'
                  : '未找到关联工作负载，请手动核对并补全关联'
              }
            />
          )}

          {candidates.length > 1 && (
            <Select
              aria-label="选择关联工作负载"
              placeholder="找到多个候选，请选择或手动填写"
              options={candidates.map((c, i) => ({
                value: String(i),
                label: `${c.namespace}/${c.deployment} · ${c.application}`,
              }))}
              value={selectedCandidateIdx >= 0 ? String(selectedCandidateIdx) : null}
              onValueChange={(v) => {
                if (!v) return
                const chosen = candidates[Number(v)]
                if (chosen) {
                  onTargetChange({ ...chosen, scopes: scopesForTarget(scopeIntent, chosen) })
                }
              }}
            />
          )}

          {/* 搜索选择服务 */}
          {!isEdit && (
            <div className="grid gap-1.5">
              <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 8 }}>
                <span style={fieldLabelStyle}>选择服务</span>
                {selectedOption && (selectedOption.active_alert_count ?? 0) > 0 && (
                  <span className="tabular-nums" style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                    当前有 {selectedOption.active_alert_count} 条活动告警
                  </span>
                )}
              </div>
              <Combobox
                aria-label="选择服务"
                placeholder="搜索应用名、Deployment 或命名空间"
                options={comboboxOptions}
                value={selectedOption ? currentKey : null}
                onValueChange={handleSelectOption}
                loading={loadingTargets}
                emptyText={targetsError ? `候选加载失败：${targetsError}` : '未找到匹配服务，可展开下方手动填写'}
              />
            </div>
          )}

          {/* 4 板块静默范围子卡（Surface 3，无闭合边框） */}
          <div
            style={{
              background: 'var(--cds-surface-3)',
              borderRadius: 'var(--cds-radius)',
              padding: '12px 14px',
              display: 'grid',
              gap: 10,
            }}
          >
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 8,
                flexWrap: 'wrap',
              }}
            >
              <span style={{ fontSize: 12, fontWeight: 'var(--cds-wght-semibold)', color: 'var(--cds-text-secondary)' }}>
                静默覆盖板块
              </span>
              <div style={{ display: 'flex', alignItems: 'center', gap: 4, flexWrap: 'wrap' }}>
                {SERVICE_SILENCE_PRESETS.map((preset) => {
                  const active = sameScopes(selectedScopes, preset.scopes)
                  return (
                    <CdsButton
                      key={preset.key}
                      type="button"
                      size="xs"
                      variant={active ? 'tinted' : 'ghost'}
                      onClick={() => commitScopes([...preset.scopes])}
                    >
                      {preset.label}
                    </CdsButton>
                  )
                })}
              </div>
            </div>

            <div className="grid gap-2">
              {ALL_SERVICE_SILENCE_SCOPES.map((scope) => {
                const meta = SERVICE_SILENCE_SCOPE_META[scope]
                const checked = selectedScopes.includes(scope)
                const hasActive = activeScopesSet.has(scope)
                return (
                  <label
                    key={scope}
                    style={{
                      display: 'flex',
                      alignItems: 'flex-start',
                      gap: 8,
                      cursor: 'pointer',
                    }}
                  >
                    <Checkbox
                      checked={checked}
                      onCheckedChange={(next) => toggleScope(scope, next)}
                      aria-label={meta.label}
                      className="mt-0.5"
                    />
                    <span className="min-w-0 flex-1">
                      <span
                        style={{
                          display: 'inline-flex',
                          alignItems: 'center',
                          gap: 6,
                          flexWrap: 'wrap',
                          fontSize: 13,
                          fontWeight: 'var(--cds-wght-medium)',
                          color: 'var(--cds-text-primary)',
                        }}
                      >
                        <span>{meta.label}</span>
                        {hasActive && (
                          <Tag tone="warning" className="tabular-nums">
                            有活动告警
                          </Tag>
                        )}
                      </span>
                      <span
                        style={{
                          display: 'block',
                          fontSize: 12,
                          color: 'var(--cds-text-tertiary)',
                          marginTop: 2,
                        }}
                      >
                        {meta.description}
                      </span>
                    </span>
                  </label>
                )
              })}
            </div>

            {selectedScopes.length === 0 && (
              <div
                role="alert"
                style={{ fontSize: 12, fontWeight: 'var(--cds-wght-medium)', color: 'var(--cds-warning)' }}
              >
                请至少选择一个静默板块
              </div>
            )}
          </div>

          {/* 关联明细输入（折叠/展开） */}
          <div className="grid gap-2">
            {!defaultShowDetails && (
              <div>
                <CdsButton
                  type="button"
                  size="xs"
                  variant="ghost"
                  icon={
                    showDetails ? (
                      <ChevronDown size={13} aria-hidden="true" />
                    ) : (
                      <ChevronRight size={13} aria-hidden="true" />
                    )
                  }
                  onClick={() => setShowDetails((prev) => !prev)}
                >
                  核对/手动调整关联字段
                </CdsButton>
              </div>
            )}

            {(showDetails || defaultShowDetails) && (
              <div className="grid gap-2">
                {([
                  { key: 'application', label: '应用名', required: needApp },
                  { key: 'namespace', label: '命名空间', required: needWorkload },
                  { key: 'deployment', label: 'Deployment', required: needWorkload },
                ] as const).map(({ key, label, required }) => (
                  <label key={key} className="grid grid-cols-[100px_1fr] items-center gap-2">
                    <span style={fieldLabelStyle}>
                      {label}
                      <span
                        style={{
                          marginLeft: 4,
                          fontSize: 12,
                          color: required ? 'var(--cds-text-tertiary)' : 'var(--cds-text-muted)',
                        }}
                      >
                        {required ? '*' : '可选'}
                      </span>
                    </span>
                    <Input
                      aria-label={key}
                      placeholder={required ? `请输入${label}` : '当前板块可留空'}
                      value={target[key]}
                      onValueChange={(v) => onTargetChange({ ...target, [key]: v })}
                    />
                  </label>
                ))}
                <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
                  {seed && !seed.application && '未确认应用名，请核对 Deployment 同名建议。'}
                  缺少命名空间标签时，无法区分同一集群内的同名应用。
                </div>
              </div>
            )}
          </div>
        </>
      )}
    </div>
  )
}

import { useMemo, useState } from 'react'
import { ExternalLink, Filter, RefreshCw, X } from 'lucide-react'
import type {
  NginxAnalyticsOptions,
  NginxAnalyticsPresetRange,
  NginxAnalyticsUriMode,
} from '../../api/nginxAnalytics'
import { CdsButton, Card, SegmentedControl, StatusDot } from '../../components/ui'
import { Combobox } from '../../components/ui/combobox'
import { DateRangePicker } from '../../components/ui/date-range-picker'
import { Select } from '../../components/ui/select'
import { SimpleTooltip } from '../../components/ui/tooltip'
import {
  NGINX_EMPTY_DOMAIN_SENTINEL,
  NGINX_RANGE_PRESETS,
  NGINX_REFRESH_OPTIONS,
  NGINX_STEP_OPTIONS,
  NGINX_STATUS_OPTIONS,
  buildActiveFilterChips,
  type ActiveFilterChip,
  type NginxAnalyticsRange,
  type NginxAnalyticsRefreshSec,
  type NginxAnalyticsStep,
} from './nginxAnalyticsModel'
import { SuggestInput } from './SuggestInput'

export interface NginxAnalyticsToolbarProps {
  options: NginxAnalyticsOptions | null
  effectiveStepSec?: number
  rangePreset: NginxAnalyticsRange
  customRangeMs: [number, number] | null
  step: NginxAnalyticsStep
  refreshSec: NginxAnalyticsRefreshSec
  refreshing: boolean
  serverIp: string
  domain: string
  status: string
  path: string
  uriMode: NginxAnalyticsUriMode
  clientIp: string
  onChangeRangePreset: (preset: NginxAnalyticsPresetRange) => void
  onChangeCustomRange: (rangeMs: [number, number] | null) => void
  onChangeStep: (step: NginxAnalyticsStep) => void
  onChangeRefreshSec: (sec: NginxAnalyticsRefreshSec) => void
  onManualRefresh: () => void
  onChangeServerIp: (ip: string) => void
  onChangeDomain: (domain: string) => void
  onChangeStatus: (status: string) => void
  onChangePath: (path: string, mode?: NginxAnalyticsUriMode) => void
  onChangeClientIp: (ip: string) => void
  onClearAllFilters: () => void
  onJumpSla: () => void
}

export function NginxAnalyticsToolbar({
  options,
  effectiveStepSec,
  rangePreset,
  customRangeMs,
  step,
  refreshSec,
  refreshing,
  serverIp,
  domain,
  status,
  path,
  uriMode,
  clientIp,
  onChangeRangePreset,
  onChangeCustomRange,
  onChangeStep,
  onChangeRefreshSec,
  onManualRefresh,
  onChangeServerIp,
  onChangeDomain,
  onChangeStatus,
  onChangePath,
  onChangeClientIp,
  onClearAllFilters,
  onJumpSla,
}: NginxAnalyticsToolbarProps) {
  // 输入框本地草稿态（渲染期同步外部下钻点击，回车/失焦/选中候选时提交）
  const [prevPathProp, setPrevPathProp] = useState(path)
  const [pathDraft, setPathDraft] = useState(path)
  if (prevPathProp !== path) {
    setPrevPathProp(path)
    setPathDraft(path)
  }

  const [prevIpProp, setPrevIpProp] = useState(clientIp)
  const [ipDraft, setIpDraft] = useState(clientIp)
  if (prevIpProp !== clientIp) {
    setPrevIpProp(clientIp)
    setIpDraft(clientIp)
  }

  const serverIpOptions = useMemo(() => {
    const list = options?.serverIps ?? []
    const merged = serverIp && !list.includes(serverIp) ? [serverIp, ...list] : list
    return [
      { value: '', label: '网关节点：全部' },
      ...merged.map((ip) => ({ value: ip, label: `网关：${ip}` })),
    ]
  }, [options?.serverIps, serverIp])

  const domainOptions = useMemo(() => {
    const list = (options?.domains ?? []).filter((d) => d.trim() !== '')
    const showEmpty = Boolean(options?.hasEmptyDomain) || domain === NGINX_EMPTY_DOMAIN_SENTINEL
    const extraNamed =
      domain &&
      domain !== NGINX_EMPTY_DOMAIN_SENTINEL &&
      !list.includes(domain)
        ? [domain]
        : []

    return [
      { value: '', label: '访问域名：全部（含空域名）' },
      ...(showEmpty
        ? [{ value: NGINX_EMPTY_DOMAIN_SENTINEL, label: '宿主机空域名 (__EMPTY__)' }]
        : []),
      ...[...extraNamed, ...list].map((d) => ({ value: d, label: d })),
    ]
  }, [options?.domains, options?.hasEmptyDomain, domain])

  const statusSelectOptions = useMemo(() => {
    const exists = NGINX_STATUS_OPTIONS.some((o) => o.value === status)
    if (status && !exists) {
      return [...NGINX_STATUS_OPTIONS, { value: status, label: `HTTP ${status}` }]
    }
    return NGINX_STATUS_OPTIONS
  }, [status])

  const activeChips = useMemo(
    () =>
      buildActiveFilterChips({
        serverIp,
        domain,
        status,
        path,
        uriMode,
        clientIp,
      }),
    [serverIp, domain, status, path, uriMode, clientIp],
  )

  const handleRemoveChip = (key: ActiveFilterChip['key']) => {
    if (key === 'serverIp') onChangeServerIp('')
    if (key === 'domain') onChangeDomain('')
    if (key === 'status') onChangeStatus('')
    if (key === 'path') onChangePath('', 'path')
    if (key === 'clientIp') onChangeClientIp('')
  }

  const connected = options ? options.connected : true

  return (
    <Card style={{ padding: '12px 16px', marginBottom: 14 }}>
      {/* 第 1 行：标题与连通徽标 + 时间窗分段 + 自定义区间 + 步长 + 自动刷新 */}
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 12,
          flexWrap: 'wrap',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
          <span style={{ fontSize: 15, fontWeight: 600, color: 'var(--cds-text-primary)' }}>
            Nginx 流量分析
          </span>

          {options && (
            <span
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: 6,
                height: 24,
                padding: '0 10px',
                borderRadius: 999,
                background: 'var(--cds-surface-3)',
                fontSize: 12,
                color: 'var(--cds-text-secondary)',
              }}
            >
              <StatusDot kind={connected ? 'ready' : 'error'} />
              <span className="tabular-nums">
                {connected
                  ? `${options.database || 'nginxlogs'}.nginx_access`
                  : 'ClickHouse 未连接'}
              </span>
            </span>
          )}

          {Boolean(effectiveStepSec && effectiveStepSec > 0 && connected) && (
            <span
              className="tabular-nums"
              style={{
                fontSize: 11,
                padding: '2px 8px',
                borderRadius: 999,
                background: 'var(--cds-alpha-1)',
                color: 'var(--cds-text-tertiary)',
              }}
            >
              当前聚合步长 {effectiveStepSec}s
            </span>
          )}

          <CdsButton
            size="xs"
            variant="ghost"
            icon={<ExternalLink size="1em" aria-hidden="true" />}
            onClick={onJumpSla}
            style={{ color: 'var(--cds-text-tertiary)', fontSize: 12 }}
          >
            SLA / SLO 评估
          </CdsButton>
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          <SegmentedControl<NginxAnalyticsRange>
            size="sm"
            value={rangePreset}
            onChange={(next) => {
              if (next !== 'custom') {
                onChangeRangePreset(next)
              }
            }}
            options={
              rangePreset === 'custom'
                ? [
                    ...NGINX_RANGE_PRESETS.map((p) => ({
                      value: p.value as NginxAnalyticsRange,
                      label: p.label,
                    })),
                    { value: 'custom', label: '自定义' },
                  ]
                : NGINX_RANGE_PRESETS.map((p) => ({
                    value: p.value as NginxAnalyticsRange,
                    label: p.label,
                  }))
            }
          />

          <DateRangePicker
            size="sm"
            showTime
            format="MM-DD HH:mm"
            placeholder="开始时间 ~ 结束时间"
            aria-label="自定义时间区间"
            className="w-[232px]"
            value={customRangeMs ? { from: new Date(customRangeMs[0]), to: new Date(customRangeMs[1]) } : undefined}
            onChange={(r) => {
              if (r.from && r.to) {
                onChangeCustomRange([r.from.getTime(), r.to.getTime()])
              } else {
                onChangeCustomRange(null)
              }
            }}
          />

          <div className="w-[116px]">
            <Select<NginxAnalyticsStep>
              size="sm"
              aria-label="步长"
              value={step}
              onValueChange={(v) => {
                if (v !== null) onChangeStep(v)
              }}
              options={NGINX_STEP_OPTIONS}
              popupMatchWidth={false}
            />
          </div>

          <div className="w-[128px]">
            <Select<NginxAnalyticsRefreshSec>
              size="sm"
              aria-label="自动刷新"
              value={refreshSec}
              onValueChange={(v) => {
                if (v !== null) onChangeRefreshSec(v)
              }}
              options={NGINX_REFRESH_OPTIONS}
              popupMatchWidth={false}
            />
          </div>

          <SimpleTooltip title="立即刷新流量数据">
            <CdsButton
              size="icon"
              aria-label="刷新 Nginx 流量分析"
              icon={<RefreshCw size="1em" aria-hidden="true" className={refreshing ? 'animate-spin motion-reduce:animate-none' : undefined} />}
              onClick={onManualRefresh}
            />
          </SimpleTooltip>
        </div>
      </div>

      {/* 第 2 行：多维过滤与专项下钻（网关节点 / 域名[含 __EMPTY__] / 状态码 / 接口路径 / 访客 IP） */}
      <div
        style={{
          marginTop: 10,
          paddingTop: 10,
          borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          display: 'flex',
          alignItems: 'center',
          gap: 8,
          flexWrap: 'wrap',
        }}
      >
        <div className="w-[184px]">
          <Combobox
            size="sm"
            aria-label="网关节点"
            value={serverIp}
            onValueChange={(val) => onChangeServerIp(val === null ? '' : String(val))}
            options={serverIpOptions}
          />
        </div>

        <div className="w-[264px]">
          <Combobox
            size="sm"
            aria-label="访问域名"
            value={domain}
            onValueChange={(val) => onChangeDomain(val === null ? '' : String(val))}
            options={domainOptions}
          />
        </div>

        <div className="w-[176px]">
          <Combobox
            size="sm"
            aria-label="状态码"
            value={status}
            onValueChange={(val) => onChangeStatus(val === null ? '' : String(val))}
            options={statusSelectOptions}
          />
        </div>

        <SuggestInput
          className="max-w-[360px] min-w-[236px] flex-[1_1_220px]"
          ariaLabel="接口路径"
          placeholder="指定接口路径下钻 (Enter 确认)…"
          draft={pathDraft}
          committed={path}
          options={options?.topPaths ?? []}
          onDraft={setPathDraft}
          onCommit={(v, picked) => onChangePath(v, picked || !v ? 'path' : uriMode)}
        />

        <SuggestInput
          className="max-w-[240px] min-w-[184px]"
          ariaLabel="访客 IP"
          placeholder="指定访客 IP 下钻…"
          draft={ipDraft}
          committed={clientIp}
          options={options?.topClientIps ?? []}
          onDraft={setIpDraft}
          onCommit={(v) => onChangeClientIp(v)}
        />      </div>

      {/* 活跃下钻胶囊清除条 */}
      {activeChips.length > 0 && (
        <div
          style={{
            marginTop: 8,
            display: 'flex',
            alignItems: 'center',
            gap: 6,
            flexWrap: 'wrap',
          }}
        >
          <span
            style={{
              display: 'inline-flex',
              alignItems: 'center',
              gap: 4,
              fontSize: 11,
              color: 'var(--cds-text-tertiary)',
              marginRight: 2,
            }}
          >
            <Filter size="1em" aria-hidden="true" /> 活跃下钻：
          </span>

          {activeChips.map((chip) => (
            <span
              key={chip.key}
              style={{
                display: 'inline-flex',
                alignItems: 'center',
                gap: 6,
                height: 24,
                padding: '0 8px 0 10px',
                borderRadius: 999,
                background: 'var(--cds-surface-3)',
                fontSize: 12,
                color: 'var(--cds-text-primary)',
              }}
            >
              <span style={{ color: 'var(--cds-text-tertiary)' }}>{chip.label}:</span>
              <span
                className="tabular-nums"
                style={{
                  fontWeight: 500,
                  maxWidth: 260,
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                }}
                title={chip.valueText}
              >
                {chip.valueText}
              </span>
              <button
                type="button"
                aria-label={`移除 ${chip.label} 过滤条件`}
                onClick={() => handleRemoveChip(chip.key)}
                style={{
                  border: 'none',
                  background: 'transparent',
                  padding: 2,
                  cursor: 'pointer',
                  color: 'var(--cds-text-tertiary)',
                  display: 'inline-flex',
                  alignItems: 'center',
                  fontSize: 11,
                }}
              >
                <X size="1em" aria-hidden="true" />
              </button>
            </span>
          ))}

          <CdsButton size="xs" variant="link" onClick={onClearAllFilters}>
            清空全部筛选
          </CdsButton>
        </div>
      )}
    </Card>
  )
}

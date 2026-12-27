import { Search } from 'lucide-react'
import { StatusFilterPills } from '../../components/list'
import { CdsButton, SegmentedControl } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { Switch } from '../../components/ui/switch'
import { ALL_NAMESPACES_SENTINEL } from './apmModel'
import type { BlastRadiusMode } from './apmModel'
import { MIN_RPS_OPTIONS } from './serviceMapPageModel'
import type { ServiceMapModel } from './useServiceMapModel'

function LabeledSwitch({ label, checked, onChange }: { label: string; checked: boolean; onChange: (checked: boolean) => void }) {
  return (
    <div className="flex items-center gap-1.5">
      <span className="text-footnote text-[var(--cds-text-tertiary)]">{label}</span>
      <Switch size="sm" aria-label={label} checked={checked} onCheckedChange={onChange} />
    </div>
  )
}

/** 服务地图过滤条：搜索、命名空间、流量阈值、异常筛选、显隐开关、孤立服务入口、邻域模式。全部为读操作。 */
export function ServiceMapToolbar({ m }: { m: ServiceMapModel }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-2.5 border-b-[length:var(--cds-ring-hairline,1px)] border-b-[var(--cds-border-subtle)] px-3.5 py-2.5">
      <div className="flex flex-wrap items-center gap-2">
        <div className="w-[300px]">
          <Input
            size="sm"
            allowClear
            aria-label="搜索服务"
            prefix={<Search size={14} aria-hidden="true" className="text-[var(--cds-text-muted)]" />}
            placeholder="搜索服务名、IP、端口、技术栈（回车定位）…"
            value={m.searchInput}
            onValueChange={m.setSearchInput}
            onClear={() => m.setSearchInput('')}
            onPressEnter={m.handleSearchEnter}
          />
        </div>
        <div className="min-w-[148px]">
          <Select
            size="sm"
            aria-label="命名空间筛选"
            value={m.effectiveNamespace || ALL_NAMESPACES_SENTINEL}
            onValueChange={(v) => {
              if (v === null) return
              m.setEgoState(null)
              m.setLocalNsOverride(v === ALL_NAMESPACES_SENTINEL ? ALL_NAMESPACES_SENTINEL : v)
            }}
            options={[{ value: ALL_NAMESPACES_SENTINEL, label: '全部命名空间' }, ...m.availableNamespaces.map((ns) => ({ value: ns, label: ns }))]}
          />
        </div>
        <div className="min-w-[108px]">
          <Select<number>
            size="sm"
            aria-label="最低流量阈值"
            value={m.minRps}
            onValueChange={(v) => {
              if (v !== null) m.setMinRps(v)
            }}
            options={MIN_RPS_OPTIONS}
          />
        </div>
        <StatusFilterPills
          value={m.onlyIssues ? 'issues' : 'all'}
          onChange={(k) => m.setOnlyIssues(k === 'issues')}
          items={[
            { key: 'all', label: '可见节点', count: m.baseSubgraph.nodes.length },
            { key: 'issues', label: '异常节点/边', count: m.baseIssueCount, tone: 'err' },
          ]}
        />
        {m.expandedGroupKeys.size > 0 && (
          <Badge
            size="sm"
            onClose={() => {
              m.setExpandedGroupKeys(new Set())
              m.setManualExploreMode('group')
            }}
          >
            分组下钻: {Array.from(m.expandedGroupKeys).join(', ')}
          </Badge>
        )}
      </div>

      <div className="flex flex-wrap items-center gap-3">
        <LabeledSwitch label="仅异常路径" checked={m.errorOnlyPaths} onChange={m.setErrorOnlyPaths} />
        <LabeledSwitch label="隐藏外部" checked={m.hideExternal} onChange={m.setHideExternal} />
        <LabeledSwitch
          label="隐藏监控噪声"
          checked={m.hideInfraNoise}
          onChange={(checked) => {
            m.setHideInfraNoise(checked)
            m.setScopeMode(checked ? 'business' : 'all')
          }}
        />
        {m.subgraph.isolatedNodes.length > 0 && (
          <CdsButton size="sm" variant="secondary" onClick={() => m.setIsolatedDrawerOpen(true)}>
            <span className="tabular-nums">孤立服务 ({m.subgraph.isolatedNodes.length})</span>
          </CdsButton>
        )}
        {m.effectiveExploreMode !== 'group' && (
          <SegmentedControl<BlastRadiusMode>
            size="sm"
            value={m.blastMode}
            onChange={m.setBlastMode}
            options={[
              { value: '1hop', label: '1-Hop 邻域' },
              { value: 'chain', label: '全链路' },
            ]}
          />
        )}
      </div>
    </div>
  )
}

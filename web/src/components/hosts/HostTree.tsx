// 终端工作台左侧主机快速连接树。来自 595661a 的 HostTerminalWorkbench.tsx 第 710-830 行「左侧主机快速连接树」块（antd Button / Flex / Tooltip / Typography 换成 shadcn）。
import { PanelLeftClose, Plus, Search } from 'lucide-react'
import type { HostAsset } from '../../api/hosts'
import { CdsButton, Dot, Mono, ReadonlyDisabled } from '../ui'
import { Input } from '../ui/input'
import { useReadonly } from '../ui/readonly-context'
import { SimpleTooltip } from '../ui/tooltip'

function HostTreeRow({ host, active, onOpen }: { host: HostAsset; active: boolean; onOpen: (host: HostAsset) => void }) {
  // 点主机会直接建立 SSH 会话：ReadonlyDisabled（perm=host.ssh.exec）下整行锁住。迁移前无此锁，R4-HST 收紧
  const locked = useReadonly()
  const dotColor =
    host.status === 'online'
      ? 'var(--cds-success)'
      : host.status === 'offline' || host.status === 'auth_failed'
        ? 'var(--cds-error)'
        : 'var(--cds-text-tertiary)'
  return (
    <div
      onClick={locked ? undefined : () => onOpen(host)}
      style={{
        display: 'flex',
        alignItems: 'center',
        justifyContent: 'space-between',
        gap: 6,
        padding: '6px 8px',
        borderRadius: 6,
        cursor: locked ? 'not-allowed' : 'pointer',
        background: active ? 'var(--cds-surface-3)' : 'transparent',
        marginBottom: 2,
      }}
    >
      <button
        type="button"
        disabled={locked}
        aria-label={`连接 ${host.name} ${host.ip}`}
        style={{
          display: 'flex',
          alignItems: 'center',
          gap: 7,
          minWidth: 0,
          flex: 1,
          background: 'transparent',
          border: 'none',
          padding: 0,
          textAlign: 'left',
          color: 'inherit',
          cursor: 'inherit',
        }}
      >
        <Dot color={dotColor} />
        <div style={{ minWidth: 0, flex: 1 }}>
          <div
            style={{
              fontSize: 12,
              fontWeight: active ? 600 : 400,
              color: 'var(--cds-text-primary)',
              whiteSpace: 'nowrap',
              overflow: 'hidden',
              textOverflow: 'ellipsis',
            }}
          >
            {host.name}
          </div>
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', display: 'block' }}>
            {host.ip}:{host.port || 22}
          </Mono>
        </div>
      </button>
      <SimpleTooltip title="新建 SSH 会话">
        <CdsButton
          aria-label="新建 SSH 会话"
          size="xs"
          variant="ghost"
          icon={<Plus size={12} aria-hidden="true" />}
          onClick={(e) => {
            e.stopPropagation()
            onOpen(host)
          }}
        />
      </SimpleTooltip>
    </div>
  )
}

export function HostTree({
  hostCount,
  groups,
  search,
  onSearchChange,
  activeHostId,
  onOpen,
  onCollapse,
}: {
  hostCount: number
  groups: [string, HostAsset[]][]
  search: string
  onSearchChange: (v: string) => void
  activeHostId?: string
  onOpen: (host: HostAsset) => void
  onCollapse: () => void
}) {
  return (
    <div
      style={{
        width: 228,
        flexShrink: 0,
        background: 'var(--cds-surface-2)',
        borderRight: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
        display: 'flex',
        flexDirection: 'column',
        minHeight: 0,
      }}
    >
      <div style={{ padding: '10px 10px 8px' }}>
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 8 }}>
          <span style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)' }}>主机资产列表 ({hostCount})</span>
          <SimpleTooltip title="收起主机栏">
            <CdsButton
              aria-label="收起主机栏"
              size="xs"
              variant="ghost"
              icon={<PanelLeftClose size={14} aria-hidden="true" />}
              onClick={onCollapse}
            />
          </SimpleTooltip>
        </div>
        <Input
          allowClear
          size="sm"
          prefix={<Search size={14} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />}
          placeholder="搜索主机或 IP…"
          aria-label="搜索主机或 IP"
          value={search}
          onChange={(e) => onSearchChange(e.target.value)}
          onClear={() => onSearchChange('')}
        />
      </div>

      <div className="cds-scroll-mask-y" style={{ flex: 1, overflowY: 'auto', padding: '4px 8px 12px' }}>
        {groups.length === 0 ? (
          <div style={{ padding: '24px 8px', textAlign: 'center', color: 'var(--cds-text-tertiary)', fontSize: 12 }}>无匹配主机</div>
        ) : (
          groups.map(([groupName, groupItems]) => (
            <div key={groupName} style={{ marginBottom: 10 }}>
              <div
                style={{
                  fontSize: 11,
                  fontWeight: 600,
                  color: 'var(--cds-text-tertiary)',
                  padding: '4px 6px',
                  letterSpacing: '0.02em',
                }}
              >
                {groupName} ({groupItems.length})
              </div>
              <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
                {groupItems.map((h) => (
                  <HostTreeRow key={h.id} host={h} active={activeHostId === h.id} onOpen={onOpen} />
                ))}
              </ReadonlyDisabled>
            </div>
          ))
        )}
      </div>
    </div>
  )
}

import { Search } from 'lucide-react'
import { Dot, EmptyState } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { Sheet, SheetBody, SheetContent, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Switch } from '../../components/ui/switch'
import { corootStatusDotKind, corootStatusLabel } from './apmStatus'
import { TechIconBadge } from './TechIconBadge'
import type { ServiceMapModel } from './useServiceMapModel'

/** 孤立服务抽屉：当前时间窗内没有入/出站调用边的服务。过滤、是否在画布显示、点选定位都是读操作。 */
export function IsolatedServicesSheet({ m }: { m: ServiceMapModel }) {
  return (
    <Sheet open={m.isolatedDrawerOpen} onOpenChange={m.setIsolatedDrawerOpen}>
      <SheetContent width={420}>
        <SheetHeader>
          <SheetTitle>孤立服务 ({m.subgraph.isolatedNodes.length})</SheetTitle>
        </SheetHeader>
        <SheetBody className="flex flex-col gap-3">
          <div className="flex items-center justify-between gap-2">
            <span className="text-footnote text-[var(--cds-text-secondary)]">当前时间窗内无活跃入/出站调用边</span>
            <div className="flex items-center gap-1.5">
              <span className="text-footnote text-[var(--cds-text-tertiary)]">画布显示</span>
              <Switch size="sm" aria-label="在画布显示孤立服务" checked={!m.hideIsolated} onCheckedChange={(checked) => m.setHideIsolated(!checked)} />
            </div>
          </div>
          <Input
            size="sm"
            allowClear
            aria-label="过滤孤立服务"
            prefix={<Search size={14} aria-hidden="true" className="text-[var(--cds-text-muted)]" />}
            placeholder="过滤孤立服务名或命名空间…"
            value={m.isolatedSearch}
            onValueChange={m.setIsolatedSearch}
            onClear={() => m.setIsolatedSearch('')}
          />
          {m.filteredIsolatedNodes.length === 0 ? (
            <EmptyState variant="search" title="无匹配的孤立服务" />
          ) : (
            <div className="flex flex-col gap-1.5">
              {m.filteredIsolatedNodes.map((node) => (
                <button
                  key={node.id}
                  type="button"
                  onClick={() => {
                    m.setIsolatedDrawerOpen(false)
                    m.selectMapNode(node.id)
                  }}
                  className="flex cursor-pointer items-center justify-between gap-2 rounded-cds border-0 bg-[var(--cds-surface-3)] px-2.5 py-[7px] text-left"
                >
                  <div className="flex min-w-0 flex-1 items-center gap-2">
                    <TechIconBadge name={node.name} icon={node.icon} techName={node.tech_name} runtimeKind={node.runtime_kind} kind={node.kind} external={node.external} size={20} />
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1">
                        <Dot kind={corootStatusDotKind(node.status)} />
                        <span className="truncate text-footnote font-medium text-[var(--cds-text-primary)]">{node.name}</span>
                      </div>
                      <div className="text-caption text-[var(--cds-text-tertiary)]">
                        {node.namespace || '集群级'} · {node.kind}
                      </div>
                    </div>
                  </div>
                  <Badge size="sm">{corootStatusLabel(node.status)}</Badge>
                </button>
              ))}
            </div>
          )}
        </SheetBody>
      </SheetContent>
    </Sheet>
  )
}

// Ingress 卡片网格（来自原 Services.tsx 的 ingCards 与 Ingress 分支的骨架）；空态由页面层判断。
// Ingress 保留卡片：它要展示多条 host/path 规则与 TLS，表格塞不下。
import { Card, Dot, Mono, SkeletonBlock } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { Text } from '../../components/ui/typography'
import { RowActions } from '../../components/list'
import type { Ingress } from '../../api/types'
import { age } from '../../lib/format'

const GRID = 'grid grid-cols-[repeat(auto-fill,minmax(280px,1fr))] gap-4 p-4'

type IngTarget = { name: string; namespace: string }

export function IngressGrid({
  items,
  isInitialLoading,
  busy,
  onOpen,
  onDelete,
}: {
  items: Ingress[]
  isInitialLoading: boolean
  busy: boolean
  onOpen: (t: IngTarget, tab: 'detail' | 'yaml') => void
  onDelete: (t: IngTarget) => void
}) {
  if (isInitialLoading) {
    return (
      <div className={GRID}>
        {[0, 1, 2].map((i) => (
          <Card key={i}>
            <SkeletonBlock rows={4} />
          </Card>
        ))}
      </div>
    )
  }
  return (
    <div className={GRID}>
      {items.map((ing) => {
        const rules = ing.spec?.rules ?? []
        const tls = ing.spec?.tls ?? []
        const t: IngTarget = { name: ing.metadata?.name ?? '', namespace: ing.metadata?.namespace ?? '' }
        return (
          <Card key={`${t.namespace}/${t.name}`} style={{ cursor: 'pointer' }} onClick={() => onOpen(t, 'detail')}>
            <div className="mb-3.5 flex items-center justify-between gap-2">
              <span className="font-semibold text-[var(--cds-interact)]">
                <Mono style={{ fontSize: 13 }}>{t.name}</Mono>
              </span>
              <div className="flex flex-none items-center gap-1.5">
                {tls.length > 0 && (
                  <SimpleTooltip title={tls.map((x) => x.secretName).filter(Boolean).join(', ') || 'TLS'}>
                    <span className="inline-flex">
                      <Tag tone="neutral">TLS</Tag>
                    </span>
                  </SimpleTooltip>
                )}
                <Tag tone="info">{ing.spec?.ingressClassName ?? 'default'}</Tag>
                <span onClick={(e) => e.stopPropagation()}>
                  <RowActions
                    items={[
                      { key: 'detail', label: '详情', onClick: () => onOpen(t, 'detail') },
                      { key: 'yaml', label: '编辑 YAML', onClick: () => onOpen(t, 'yaml') },
                      'divider',
                      { key: 'delete', label: '删除', danger: true, disabled: busy, onClick: () => onDelete(t) },
                    ]}
                  />
                </span>
              </div>
            </div>
            {rules.length === 0 ? (
              <Text type="secondary">未配置路由规则</Text>
            ) : (
              rules.map((rule, ri) => {
                const paths = rule.http?.paths ?? []
                return (
                  <div key={ri} className={ri < rules.length - 1 ? 'mb-3' : undefined}>
                    <div className="mb-1.5 flex items-center gap-2 rounded-cds-lg bg-[var(--cds-surface-3)] px-3 py-2.5">
                      <Dot color="var(--cds-interact)" />
                      <Mono className="font-medium" style={{ fontSize: 12, wordBreak: 'break-all' }}>{rule.host || '*'}</Mono>
                    </div>
                    {paths.length === 0 ? (
                      <Text type="secondary" size="footnote" className="block px-3 py-1">
                        该 host 下暂无 path
                      </Text>
                    ) : (
                      paths.map((p, pi) => {
                        const svc = p.backend?.service
                        const port = svc?.port?.number ?? svc?.port?.name
                        const target = svc ? `${svc.name}:${port ?? ''}` : '—'
                        return (
                          <div key={pi} className="mb-1 ml-3.5 flex items-center gap-2 rounded-cds-lg bg-[var(--cds-surface-3)] px-3 py-2">
                            <Dot color="var(--cds-success)" />
                            <Mono className="font-medium" style={{ fontSize: 12, wordBreak: 'break-all' }}>{p.path || '/'}</Mono>
                            {p.pathType && <Tag className="flex-none">{p.pathType}</Tag>}
                            <span className="flex-1" />
                            <Mono className="font-medium" style={{ fontSize: 12, color: 'var(--cds-text-secondary)', wordBreak: 'break-all' }}>→ {target}</Mono>
                          </div>
                        )
                      })
                    )}
                  </div>
                )
              })
            )}
            <Text type="secondary" size="caption" className="mt-3 block">
              {ing.metadata?.namespace} · {age(ing.metadata?.creationTimestamp)}
            </Text>
          </Card>
        )
      })}
    </div>
  )
}

// 资源列表页与详情抽屉共用的小件（最初由 Services / Storage 抽出）：名称单元格、详情抽屉骨架、YAML 编辑页、分页脚。
import { Suspense, lazy } from 'react'
import type { ReactNode } from 'react'
import { CdsButton, CdsMetaGrid, CopyButton, EmptyState, ErrorState, Loading, Mono, SegmentedControl, Spinner, WriteOnly } from '../ui'
import { Badge } from '../ui/badge'
import { Pagination } from '../ui/pagination'
import { SimpleTooltip } from '../ui/tooltip'
import { Text, Title } from '../ui/typography'

// monaco 体积大，编辑器按需加载（独立 chunk，不拖累首屏与其他页面）
const YamlEditor = lazy(() => import('../YamlEditor'))
// 编辑器高度：加载中的占位与编辑器本体共用，切换时不跳
const YAML_EDITOR_HEIGHT = 460

/** 名称列：等宽加粗名称（超长省略 + Tooltip）+ 悬停出现的复制钮；suffix 放在复制钮之后（如「默认」标记） */
export function NameCell({ name, color, suffix }: { name?: string; color: string; suffix?: ReactNode }) {
  return (
    <span className="cds-copy-trigger" style={{ gap: 6, maxWidth: '100%' }}>
      <SimpleTooltip title={name}>
        <span className="block min-w-0 truncate font-semibold" style={{ color }}>
          <Mono>{name}</Mono>
        </span>
      </SimpleTooltip>
      {name && <CopyButton text={name} size="xxs" iconOnly revealOnHover />}
      {suffix}
    </span>
  )
}

/** 列表卡片底部分页脚：每页 8 / 15 / 30，改每页条数后的页码由 Pagination 原语处理（停在原来那一页第一条所在的页） */
export function ListPager({
  page,
  pageSize,
  total,
  onPage,
  onPageSize,
}: {
  page: number
  pageSize: number
  total: number
  onPage: (p: number) => void
  onPageSize: (s: number) => void
}) {
  if (total <= 0) return null
  return (
    <div className="flex justify-end px-5 py-3" style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}>
      <Pagination
        current={page}
        pageSize={pageSize}
        total={total}
        showSizeChanger
        pageSizeOptions={[8, 15, 30]}
        showTotal={(t) => `共 ${t} 条`}
        // 改每页条数后的页码由 Pagination 原语算好后作为 p 传出（pageAfterSizeChange，含越界夹取），这里不再自己算
        onChange={(p, ps) => {
          if (ps !== pageSize) onPageSize(ps)
          onPage(p)
        }}
      />
    </div>
  )
}

export function DetailRows({ rows }: { rows: [string, string][] }) {
  return <CdsMetaGrid columns={1} size="sm" items={rows.map(([k, v]) => ({ key: k, label: k, value: v, mono: true }))} />
}

export function DrawerSection({ children }: { children: ReactNode }) {
  return (
    <Title level={3} className="mb-2.5">
      {children}
    </Title>
  )
}

/** 抽屉里的小标题（标签 / Selector / 注解） */
export function SubLabel({ children }: { children: ReactNode }) {
  return (
    <Text type="secondary" size="footnote" className="mb-1.5 mt-3 block">
      {children}
    </Text>
  )
}

export function YamlEditPane({
  name,
  draft,
  baseline,
  onChange,
  saving,
  onSave,
  onReset,
}: {
  name: string
  draft: string
  baseline: string
  onChange: (v: string) => void
  saving: boolean
  onSave: () => void
  onReset: () => void
}) {
  return (
    <div>
      <div className="mb-3 flex flex-wrap items-center justify-between gap-3">
        <Text strong>YAML 编辑</Text>
        <WriteOnly>
          <Badge tone="warning">保存后将直接应用到集群</Badge>
        </WriteOnly>
      </div>
      <div className="overflow-hidden rounded-cds">
        <Suspense
          fallback={
            <div className="flex items-center justify-center bg-[var(--cds-surface-3)]" style={{ height: YAML_EDITOR_HEIGHT }}>
              <Spinner size={26} />
            </div>
          }
        >
          <YamlEditor value={draft} originalValue={baseline} filename={`${name}.yaml`} onChange={onChange} height={YAML_EDITOR_HEIGHT} />
        </Suspense>
      </div>
      <WriteOnly>
        <div className="mt-3 flex gap-2">
          <CdsButton variant="primary" loading={saving} onClick={onSave}>
            保存 YAML
          </CdsButton>
          <CdsButton variant="secondary" onClick={onReset}>
            重置
          </CdsButton>
        </div>
      </WriteOnly>
    </div>
  )
}

/** 详情抽屉骨架：加载 / 出错 / 不存在三种空态 + 「详情 | YAML」切换；两个视图由调用方传入 */
export function DrawerFrame({
  loading,
  error,
  hasData,
  found,
  emptyTitle,
  tab,
  onTab,
  detailView,
  yamlView,
}: {
  loading: boolean
  error: string | null
  hasData: boolean
  found: boolean
  emptyTitle: string
  tab: 'detail' | 'yaml'
  onTab: (t: 'detail' | 'yaml') => void
  detailView: ReactNode
  yamlView: ReactNode
}) {
  if (loading && !hasData) return <Loading />
  if (error && !hasData) return <ErrorState message={error} />
  if (!found) return <EmptyState title={emptyTitle} />
  return (
    <>
      <div className="mb-3.5">
        <SegmentedControl<'detail' | 'yaml'>
          value={tab}
          onChange={onTab}
          options={[
            { value: 'detail', label: '详情' },
            { value: 'yaml', label: 'YAML' },
          ]}
        />
      </div>
      {tab === 'detail' ? <div className="flex flex-col gap-5">{detailView}</div> : yamlView}
    </>
  )
}

/** 删除确认弹窗里的目标标签：红底，名称加粗，命名空间（可选）靠右 */
export function TargetChip({ name, namespace, className }: { name: string; namespace?: string; className?: string }) {
  return (
    <div className={`flex items-center gap-2 rounded-cds bg-[var(--cds-tint-error)] px-3 py-2 ${className ?? ''}`}>
      <span className="min-w-0 flex-1 font-semibold text-[var(--cds-error)]">
        <Mono style={{ fontSize: 12, wordBreak: 'break-all' }}>{name}</Mono>
      </span>
      {namespace && (
        <span className="text-[var(--cds-text-tertiary)]">
          <Mono style={{ fontSize: 11 }}>{namespace}</Mono>
        </span>
      )}
    </div>
  )
}
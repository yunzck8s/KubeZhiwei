import type { MarketStackImageArchiveSpec, MarketStackParamSpec, MarketStackSpec, MarketStackStepSpec } from '../../api/marketStack'
import { Card, Mono } from '../../components/ui'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Text } from '../../components/ui/typography'
import { tagColorToTone } from './marketTagTone'

const sectionTitle = 'text-body font-semibold text-[var(--cds-text-primary)]'
const stepColumns: DataColumn<MarketStackStepSpec>[] = [
  { key: 'idx', title: '#', width: 52, render: (_, __, idx) => <Mono>{idx + 1}</Mono> },
  { key: 'id', title: '步骤 ID', width: 190, render: (_, r) => <Mono className="font-semibold">{r.id}</Mono> },
  { key: 'type', title: '类型', width: 100, render: (_, r) => <Tag tone={tagColorToTone(r.type === 'helm' ? 'blue' : 'purple')}>{r.type}</Tag> },
  { key: 'depends', title: '前置依赖 (depends_on)', width: 210, render: (_, r) => (r.depends_on?.length ? <Mono style={{ fontSize: 12 }}>{r.depends_on.join(', ')}</Mono> : '—') },
  { key: 'when', title: '启用条件 (enabled_when)', width: 200, render: (_, r) => (r.enabled_when ? <Mono style={{ fontSize: 11 }}>{r.enabled_when}</Mono> : '始终启用') },
  {
    key: 'wait',
    title: '就绪等待 (wait)',
    minWidth: 208,
    render: (_, r) =>
      r.wait?.conditions?.length ? (
        <Mono style={{ fontSize: 11 }}>
          {r.wait.timeout || '180s'} · {r.wait.conditions.map((c) => `${c.kind}${c.name ? `/${c.name}` : c.names?.length ? `(${c.names.length})` : ''} ${c.condition || c.status || ''}`).join('; ')}
        </Mono>
      ) : '—',
  },
]

const paramColumns: DataColumn<MarketStackParamSpec>[] = [
  { key: 'name', title: '参数名', width: 170, render: (_, r) => <Mono className="font-semibold">{r.name}</Mono> },
  { key: 'label', title: '展示名称', width: 170, render: (_, r) => r.label || r.name },
  { key: 'type', title: '类型', width: 110, render: (_, r) => <Tag>{r.type}</Tag> },
  { key: 'required', title: '必填', width: 70, render: (_, r) => (r.required ? <Tag tone={tagColorToTone('error')}>是</Tag> : '否') },
  { key: 'default', title: '默认值', width: 170, render: (_, r) => <Mono style={{ fontSize: 12 }}>{r.default !== undefined ? String(r.default) : '—'}</Mono> },
  { key: 'when', title: '条件显示 (when)', width: 180, render: (_, r) => (r.when ? <Mono style={{ fontSize: 11 }}>{r.when}</Mono> : '—') },
  { key: 'desc', title: '说明', minWidth: 160, render: (_, r) => <Text type="secondary" size="footnote">{r.description || '—'}</Text> },
]

const archiveColumns: DataColumn<MarketStackImageArchiveSpec>[] = [
  { key: 'file', title: '镜像归档文件', width: 260, render: (_, r) => <Mono className="font-semibold">{r.file}</Mono> },
  { key: 'arch', title: '架构', width: 90, render: (_, r) => <Tag>{r.arch || 'amd64'}</Tag> },
  { key: 'count', title: '镜像数', width: 85, align: 'right', render: (_, r) => <Mono>{r.image_count ?? '—'}</Mono> },
  { key: 'steps', title: '关联步骤 (steps)', width: 240, render: (_, r) => (r.steps?.length ? <Mono style={{ fontSize: 12 }}>{r.steps.join(', ')}</Mono> : '全部') },
  { key: 'note', title: '备注', minWidth: 145, render: (_, r) => <Text type="secondary" size="footnote">{r.note || '—'}</Text> },
]


export function MarketStackSpecPanels({ spec, topoLayers }: { spec: MarketStackSpec; topoLayers: MarketStackStepSpec[][] }) {
  return (
    <>
    <Card>
      <div className={`${sectionTitle} mb-2.5`}>
        Stack 编排步骤 (<Mono>{spec.steps?.length ?? 0}</Mono> 步)
      </div>
      {topoLayers.length > 0 && (
        <div className="mb-3 overflow-x-auto">
          <div className="flex min-w-max items-stretch gap-2">
            {topoLayers.map((layer, layerIdx) => (
              <div key={layerIdx} className="flex items-center gap-2">
                <div className="min-w-[190px] px-2.5 py-2" style={{ borderRadius: 'var(--cds-radius)', background: 'var(--cds-surface-3)' }}>
                  <div className="mb-1.5 text-caption font-semibold text-[var(--cds-text-tertiary)]">
                    Phase <Mono>{layerIdx + 1}</Mono> · 并行 {layer.length} 步
                  </div>
                  <div className="flex flex-col gap-1.5">
                    {layer.map((st) => (
                      <div key={st.id} className="px-2 py-1.5" style={{ borderRadius: 6, background: 'var(--cds-surface-2)' }}>
                        <div className="flex items-center justify-between gap-1.5">
                          <Mono className="font-semibold" style={{ fontSize: 12, color: 'var(--cds-text-primary)' }}>{st.id}</Mono>
                          <Tag tone={tagColorToTone(st.type === 'helm' ? 'blue' : 'purple')}>{st.type}</Tag>
                        </div>
                        {st.enabled_when && (
                          <div className="mt-1">
                            <Tag tone={tagColorToTone('cyan')}><Mono style={{ fontSize: 11 }}>{st.enabled_when}</Mono></Tag>
                          </div>
                        )}
                      </div>
                    ))}
                  </div>
                </div>
                {layerIdx < topoLayers.length - 1 && <span className="text-body text-[var(--cds-text-tertiary)]">→</span>}
              </div>
            ))}
          </div>
        </div>
      )}
      <DataTable<MarketStackStepSpec> size="small" tableLayout="fixed" rowKey={(r) => r.id} columns={stepColumns} data={spec.steps ?? []} scroll={{ x: 52 + 190 + 100 + 210 + 200 + 208 }} pagination={false} />
    </Card>
    {(spec.parameters?.length ?? 0) > 0 && (
      <Card>
        <div className={`${sectionTitle} mb-2.5`}>
          声明部署参数 (<Mono>{spec.parameters!.length}</Mono> 项)
        </div>
        <DataTable<MarketStackParamSpec> size="small" tableLayout="fixed" rowKey={(r) => r.name} columns={paramColumns} data={spec.parameters ?? []} scroll={{ x: 170 + 170 + 110 + 70 + 170 + 180 + 160 }} pagination={false} />
      </Card>
    )}
    {(spec.images?.archives?.length ?? 0) > 0 && (
      <Card>
        <div className={`${sectionTitle} mb-2.5`}>
          离线镜像归档与步骤映射 (<Mono>{spec.images!.archives!.length}</Mono> 个包)
        </div>
        <DataTable<MarketStackImageArchiveSpec> size="small" tableLayout="fixed" rowKey={(r) => r.file} columns={archiveColumns} data={spec.images!.archives ?? []} scroll={{ x: 260 + 90 + 85 + 240 + 145 }} pagination={false} />
      </Card>
    )}
    </>
  )
}

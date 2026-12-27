import { useMemo, useState } from 'react'
import { Search } from 'lucide-react'
import { flattenCrdSchemaFields, type CrdSchemaFieldRow } from '../lib/crdSchema'
import { EmptyState, Mono } from './ui'
import { Badge } from './ui/badge'
import { DataTable } from './ui/data-table'
import type { DataColumn } from './ui/data-table-model'
import { Input } from './ui/input'

export interface CrdSchemaExplorerProps {
  schema: Record<string, unknown> | null | undefined
  compact?: boolean
}

const SEARCH_PLACEHOLDER = '按字段路径 / 类型 / 描述过滤 Schema 字段（如 spec.groups / selector）'

export function CrdSchemaExplorer({ schema, compact = false }: CrdSchemaExplorerProps) {
  const [query, setQuery] = useState('')
  const rows = useMemo(() => flattenCrdSchemaFields(schema, compact ? 3 : 4), [schema, compact])

  const filtered = useMemo(() => {
    const q = query.trim().toLowerCase()
    if (!q) return rows
    return rows.filter(
      (r) =>
        r.path.toLowerCase().includes(q) ||
        r.typeLabel.toLowerCase().includes(q) ||
        r.description.toLowerCase().includes(q),
    )
  }, [rows, query])

  if (rows.length === 0) {
    return (
      <EmptyState
        title="该 CRD 未声明 OpenAPI v3 属性结构"
        hint="可能使用了 x-kubernetes-preserve-unknown-fields 或精简验证模式，可直接在右侧 YAML 中自由编写字段。"
      />
    )
  }

  const columns: DataColumn<CrdSchemaFieldRow>[] = [
    {
      key: 'path',
      title: '字段路径',
      width: compact ? 210 : 300,
      render: (_, row) => (
        <div className="flex flex-wrap items-center gap-1.5" style={{ paddingLeft: Math.min(row.depth, 3) * 12 }}>
          <Mono className="break-all text-[var(--cds-text-primary)]" style={{ fontSize: 12 }}>
            {row.path}
          </Mono>
          {row.required && <Badge tone="error">必填</Badge>}
        </div>
      ),
    },
    {
      key: 'typeLabel',
      title: '类型',
      width: compact ? 110 : 150,
      render: (_, row) => <Badge>{row.typeLabel}</Badge>,
    },
    {
      key: 'description',
      title: '说明与默认值',
      render: (_, row) => (
        <div className="text-[var(--cds-text-secondary)]" style={{ fontSize: 12, lineHeight: 1.55 }}>
          <div>{row.description || <span className="text-[var(--cds-text-muted)]">无描述</span>}</div>
          {(row.defaultVal !== undefined || (row.enumValues && row.enumValues.length > 0)) && (
            <div className="mt-1 flex flex-wrap gap-1.5 text-[var(--cds-text-tertiary)]" style={{ fontSize: 11 }}>
              {row.defaultVal !== undefined && <span>默认: {row.defaultVal}</span>}
              {row.enumValues && row.enumValues.length > 0 && <span>可选值: {row.enumValues.join(' | ')}</span>}
            </div>
          )}
        </div>
      ),
    },
  ]

  return (
    <div className="flex flex-col gap-3">
      <Input
        allowClear
        prefix={<Search size={14} aria-hidden="true" />}
        value={query}
        onValueChange={setQuery}
        onClear={() => setQuery('')}
        placeholder={SEARCH_PLACEHOLDER}
        aria-label={SEARCH_PLACEHOLDER}
      />
      <DataTable<CrdSchemaFieldRow>
        rowKey="path"
        size="small"
        columns={columns}
        data={filtered}
        pagination={filtered.length > 30 ? { pageSize: 30, showSizeChanger: false } : false}
        scroll={compact ? { y: 420 } : undefined}
      />
    </div>
  )
}

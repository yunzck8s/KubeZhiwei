// 通用 Monaco YAML 编辑器 —— 封装 @monaco-editor/react + CDS 2.0 实时 Diff 对比工具条。
// monaco 体积大：本组件只能通过动态 import（React.lazy / import()）使用，勿静态引入。
import { useMemo, useState } from 'react'
import Editor, { loader } from '@monaco-editor/react'
import { monaco, registerCrdYamlSchema } from './monacoSetup'
import { isReadonly } from '../api/auth'
import { useApp } from '../context/AppContext'
import { Spinner } from './ui'
import { useReadonly } from './ui/readonly-context'
import { CopyButton } from './cds/CopyButton'
import { SegmentedControl } from './cds/SegmentedControl'
import { StreamingDiffViewer } from './cds/StreamingDiffViewer'

loader.config({ monaco })

export interface CrdYamlSchemaConfig {
  crdName: string
  schema?: Record<string, unknown> | null
  group: string
  version: string
  kind: string
}

export interface YamlEditorProps {
  value: string
  originalValue?: string
  filename?: string
  modelPath?: string
  crdSchema?: CrdYamlSchemaConfig
  onChange?: (value: string) => void
  readOnly?: boolean
  height?: number | string
  language?: string
}

function YamlEditor({
  value,
  originalValue,
  filename = 'manifest.yaml',
  modelPath,
  crdSchema,
  onChange,
  readOnly = false,
  height = 460,
  language = 'yaml',
}: YamlEditorProps) {
  const { resolvedTheme } = useApp()
  // 只读 = 调用方传 readOnly，或只读角色（isReadonly），或所在子树被 <ReadonlyDisabled> 锁成只读（当前集群 / 命名空间无写权限，P0f-F）
  const scopedReadonly = useReadonly()
  const locked = readOnly || isReadonly() || scopedReadonly
  const [mode, setMode] = useState<'edit' | 'diff'>('edit')

  const lineCount = useMemo(() => (value ? value.split('\n').length : 0), [value])
  const hasBaseline = originalValue !== undefined
  const effectiveModelPath = useMemo(() => {
    if (modelPath) return modelPath
    if (!crdSchema) return undefined
    return registerCrdYamlSchema(crdSchema.crdName, crdSchema.schema, {
      group: crdSchema.group,
      version: crdSchema.version,
      kind: crdSchema.kind,
    })
  }, [modelPath, crdSchema])

  return (
    <div className="cds-sandbox" style={{ display: 'flex', flexDirection: 'column' }}>
      {/* 顶部工具栏：行数统计 + 编辑/Diff 对比切换 + 2.5s 复制衰减按钮 */}
      <div
        style={{
          height: 36,
          padding: '0 12px',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          gap: 8,
          background: 'var(--cds-surface-3)',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          fontSize: 12,
          color: 'var(--cds-text-tertiary)',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <span
            style={{
              fontFamily: 'var(--font-anthropic-mono)',
              color: 'var(--cds-info)',
              fontWeight: 600,
            }}
          >
            YAML
          </span>
          <span
            style={{
              fontFamily: 'var(--font-anthropic-mono)',
              color: 'var(--cds-text-secondary)',
            }}
          >
            {filename}
          </span>
          <span className="tabular-nums" style={{ color: 'var(--cds-text-muted)' }}>
            {lineCount} 行
          </span>
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          {hasBaseline && (
            <SegmentedControl<'edit' | 'diff'>
              size="sm"
              value={mode}
              onChange={setMode}
              options={[
                { value: 'edit', label: locked ? '源码视图' : '编辑' },
                { value: 'diff', label: 'Diff 对比' },
              ]}
            />
          )}
          <CopyButton text={value} size="xs" />
        </div>
      </div>

      {hasBaseline && mode === 'diff' ? (
        <StreamingDiffViewer
          filename={filename}
          language={language}
          oldText={originalValue}
          newText={value}
          maxHeight={height}
          style={{ borderRadius: 0, boxShadow: 'none' }}
        />
      ) : (
        <Editor
          height={height}
          language={language}
          path={effectiveModelPath}
          value={value}
          onChange={(v) => onChange?.(v ?? '')}
          theme={resolvedTheme === 'light' ? 'cds-light' : 'cds-dark'}
          loading={<Spinner size={28} />}
          options={{
            readOnly: locked,
            minimap: { enabled: false },
            automaticLayout: true,
            fontFamily: "'JetBrains Mono Variable', 'JetBrains Mono', monospace",
            fontSize: 12,
            tabSize: 2,
            insertSpaces: true,
            wordWrap: 'on',
            scrollBeyondLastLine: false,
            fixedOverflowWidgets: true,
            padding: { top: 10, bottom: 10 },
          }}
        />
      )}
    </div>
  )
}

export default YamlEditor

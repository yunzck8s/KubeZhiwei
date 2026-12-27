// 代码只读高亮视图：底层委托给 CDS 2.0 CodeBlock（内凹沙盒底色 + CSS Grid 行号几何锁定 + 复制状态衰减）。
import { CodeBlock } from '../cds/CodeBlock'

export function CodeView({
  code,
  lang,
  truncated,
  filename,
}: {
  code: string
  lang: string
  truncated?: boolean
  filename?: string
}) {
  return (
    <div>
      {truncated && (
        <div
          style={{
            padding: '8px 14px',
            background: 'var(--cds-tint-warning)',
            color: 'var(--cds-warning)',
            fontSize: 13,
            fontWeight: 500,
            borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          }}
        >
          文件过大，仅预览前 1 MiB，完整内容请下载
        </div>
      )}
      <CodeBlock
        code={code}
        language={lang}
        filename={filename}
        showLineNumbers
        style={{ margin: 0, borderRadius: 0 }}
      />
    </div>
  )
}

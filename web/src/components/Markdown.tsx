// Markdown 渲染（GFM + CDS 2.0 多模态产物引擎）：
// - language-mermaid 代码块自动渲染为零依赖原生 SVG 拓扑图 (MermaidDiagram)
// - 多行代码块渲染为 #0d0d0c 纯黑双列行号锁定代码块 (CodeBlock + 2.5s 复制衰减)
// - 行内图片点击唤起 MediaLightboxViewer 光标锚点仿射 Pan/Zoom 画廊
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import { resolveCodeFenceDisplay } from '../lib/codeFenceDisplay'
import { classifyMarkdownHref } from '../lib/markdownLink'
import { CodeBlock } from './cds/CodeBlock'
import { useMediaLightbox } from './cds/MediaLightboxViewer'
import { MermaidDiagram } from './cds/MermaidDiagram'

export function Markdown({
  text,
  onOpenArtifact,
  onNavigate,
  knownWorkspaceFiles,
}: {
  text: string
  streaming?: boolean
  embeddedSurface?: boolean
  onOpenArtifact?: (path: string) => void
  onNavigate?: (href: string) => void
  knownWorkspaceFiles?: readonly string[]
}) {
  const { openLightbox } = useMediaLightbox()

  return (
    <div className="md">
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        components={{
          a: ({ href, children }) => {
            const action = classifyMarkdownHref(href, {
              knownWorkspaceFiles,
              hasArtifactHandler: Boolean(onOpenArtifact),
            })
            if (action.kind === 'external') {
              return (
                <a href={action.href} target="_blank" rel="noopener noreferrer">
                  {children}
                </a>
              )
            }
            if (action.kind === 'artifact') {
              return (
                <a
                  href={`#artifact:${encodeURIComponent(action.path)}`}
                  title={`在右侧面板打开 ${action.path}`}
                  onClick={(e) => {
                    e.preventDefault()
                    onOpenArtifact?.(action.path)
                  }}
                >
                  {children}
                </a>
              )
            }
            if (action.kind === 'navigate') {
              return (
                <a
                  href={action.href}
                  onClick={(e) => {
                    if (onNavigate) {
                      e.preventDefault()
                      onNavigate(action.href)
                    }
                  }}
                >
                  {children}
                </a>
              )
            }
            if (action.kind === 'hash') {
              return <a href={action.hash}>{children}</a>
            }
            return (
              <a
                href="#invalid-link"
                onClick={(e) => e.preventDefault()}
                style={{ cursor: 'not-allowed', opacity: 0.72 }}
                title="链接不可直接跳转"
              >
                {children}
              </a>
            )
          },
          pre: ({ children }) => <>{children}</>,
          code: ({ className, children }) => {
            const raw = String(children ?? '').replace(/\n$/, '')
            const langMatch = /language-([A-Za-z0-9_+-]+)/.exec(className ?? '')
            const lang = langMatch?.[1]?.toLowerCase() ?? ''
            const isBlock = Boolean(langMatch) || raw.includes('\n')

            if (!isBlock) {
              return <code className={className}>{children}</code>
            }
            if (lang === 'mermaid' || lang === 'mmd') {
              return <MermaidDiagram code={raw} />
            }
            const fence = resolveCodeFenceDisplay(lang, raw)
            return (
              <CodeBlock
                code={raw}
                language={fence.language}
                label={fence.label}
                showLineNumbers={!fence.diagram}
                wrap={!fence.diagram}
              />
            )
          },
          img: ({ src, alt, title }) => {
            const safeSrc = src ?? ''
            return (
              <img
                src={safeSrc}
                alt={alt ?? ''}
                title={title ?? alt ?? '点击放大检视'}
                onClick={() => {
                  if (safeSrc) {
                    openLightbox({ src: safeSrc, alt, title: title ?? alt })
                  }
                }}
                style={{
                  maxWidth: '100%',
                  borderRadius: 8,
                  cursor: 'zoom-in',
                  boxShadow: 'var(--cds-panel-shadow)',
                  margin: '6px 0',
                }}
              />
            )
          },
        }}
      >
        {text}
      </ReactMarkdown>
    </div>
  )
}

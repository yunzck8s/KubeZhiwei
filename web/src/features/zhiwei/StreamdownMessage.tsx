import { useMemo } from 'react'
import type { ReactNode } from 'react'
import type { StreamdownProps } from 'streamdown'
import { resolveCodeFenceDisplay } from '../../lib/codeFenceDisplay'
import { classifyMarkdownHref } from '../../lib/markdownLink'
import { CodeBlock } from '../../components/cds/CodeBlock'
import { useMediaLightbox } from '../../components/cds/MediaLightboxViewer'
import { MermaidDiagram } from '../../components/cds/MermaidDiagram'
import { ZwStreamMarkdown } from './ui/primitives'

interface StreamdownMessageProps {
  text: string
  streaming?: boolean
  embeddedSurface?: boolean
  onOpenArtifact?: (path: string) => void
  onNavigate?: (href: string) => void
  knownWorkspaceFiles?: readonly string[]
  className?: string
}

export function StreamdownMessage({
  text,
  streaming = false,
  onOpenArtifact,
  onNavigate,
  knownWorkspaceFiles,
  className,
}: StreamdownMessageProps) {
  const { openLightbox } = useMediaLightbox()

  const components = useMemo(
    () =>
      ({
        a: ({ href, children }: { href?: string; children?: ReactNode }) => {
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
              className="cursor-not-allowed opacity-70"
              title="链接不可直接跳转"
            >
              {children}
            </a>
          )
        },
        pre: ({ children }: { children?: ReactNode }) => <>{children}</>,
        table: ({ children }: { children?: ReactNode }) => (
          <div className="zw-prose-measure overflow-x-auto my-2">
            <table>{children}</table>
          </div>
        ),
        code: ({ className: codeClass, children }: { className?: string; children?: ReactNode }) => {
          const raw = String(children ?? '').replace(/\n$/, '')
          const langMatch = /language-([A-Za-z0-9_+-]+)/.exec(codeClass ?? '')
          const lang = langMatch?.[1]?.toLowerCase() ?? ''
          const isBlock = Boolean(langMatch) || raw.includes('\n')

          if (!isBlock) {
            return <code className={codeClass}>{children}</code>
          }
          if (lang === 'mermaid' || lang === 'mmd') {
            return (
              <div className="zw-prose-breakout">
                <MermaidDiagram code={raw} />
              </div>
            )
          }
          const fence = resolveCodeFenceDisplay(lang, raw)
          return (
            <div className="zw-prose-breakout">
              <CodeBlock
                code={raw}
                language={fence.language}
                label={fence.label}
                showLineNumbers={!fence.diagram}
                wrap={!fence.diagram}
              />
            </div>
          )
        },
        img: ({ src, alt, title }: { src?: string; alt?: string; title?: string }) => {
          const safeSrc = typeof src === 'string' ? src : ''
          const altText = typeof alt === 'string' ? alt : ''
          const titleText = typeof title === 'string' ? title : undefined
          return (
            <img
              src={safeSrc}
              alt={altText}
              title={titleText ?? (altText || '点击放大检视')}
              onClick={() => {
                if (safeSrc) {
                  openLightbox({
                    src: safeSrc,
                    alt: altText || undefined,
                    title: titleText ?? (altText || undefined),
                  })
                }
              }}
              className="max-w-full rounded-[var(--cds-radius)] cursor-zoom-in shadow-[var(--cds-panel-shadow)] my-1.5"
            />
          )
        },
      }) as unknown as StreamdownProps['components'],
    [knownWorkspaceFiles, onOpenArtifact, onNavigate, openLightbox],
  )

  return (
    <ZwStreamMarkdown
      mode={streaming ? 'streaming' : 'static'}
      isAnimating={streaming}
      controls={{ code: false, table: true, mermaid: false }}
      className={className ? `zw-stream-md ${className}` : 'zw-stream-md'}
      components={components}
    >
      {text}
    </ZwStreamMarkdown>
  )
}

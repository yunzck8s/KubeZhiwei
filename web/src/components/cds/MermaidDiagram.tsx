// 5.1 零依赖原生 Mermaid SVG 拓扑渲染器 (MermaidDiagram) —— Precision Atelier (CDS 4.0)
// 支持三类高频架构语法：
// 1. graph / flowchart (TD/TB/LR/RL 节点 A[Label]、A(Label)、A{Label}、A((Label))、subgraph 与有向边 -->、-.->、==> 及边标签)
// 2. sequenceDiagram (participant、->>、-->>、生命线)
// 3. stateDiagram-v2 ([*] 与状态转移)
// 采用分层 Sugiyama DAG 布局计算节点坐标与三次贝塞尔平滑连线，完全使用 CDS 语义变量着色；
// 右上角提供「放大检视 ⤢」（接入 MediaLightboxViewer）、视图/源码切换与 CopyButton；
// 遇到不支持的冷门语法时优雅降级为带语法高亮的 CodeBlock，绝不白屏报错。
import React, { useMemo, useRef, useState } from 'react'
import { CodeBlock } from './CodeBlock'
import { CopyButton } from './CopyButton'
import { useMediaLightbox } from './MediaLightboxViewer'
import { SegmentedControl } from './SegmentedControl'
import { serializeSvgForLightbox } from '../../lib/mermaidSvgExport'

export interface MermaidDiagramProps {
  code: string
  title?: string
  onOpenLightbox?: (svgDataUrl: string, title?: string) => void
  style?: React.CSSProperties
}

type NodeShape = 'rect' | 'round' | 'diamond' | 'circle' | 'state-start' | 'state-end'

interface ParsedNode {
  id: string
  label: string
  shape: NodeShape
  group?: string
}

interface ParsedEdge {
  from: string
  to: string
  label?: string
  style: 'solid' | 'dashed' | 'thick'
}

interface FlowchartModel {
  kind: 'flowchart'
  direction: 'TB' | 'LR'
  nodes: ParsedNode[]
  edges: ParsedEdge[]
}

interface SequenceMessage {
  from: string
  to: string
  text: string
  dashed: boolean
}

interface SequenceModel {
  kind: 'sequence'
  participants: Array<{ id: string; label: string }>
  messages: SequenceMessage[]
}

type DiagramModel = FlowchartModel | SequenceModel | null

function parseNodeToken(
  rawToken: string,
  nodeMap: Map<string, ParsedNode>,
  currentGroup?: string,
): string {
  const token = rawToken.trim()
  if (token === '[*]') {
    const id = '__state_star__'
    if (!nodeMap.has(id)) {
      nodeMap.set(id, { id, label: '●', shape: 'state-start', group: currentGroup })
    }
    return id
  }

  // Match id((label)), id{label}, id(label), id[label]
  const circleMatch = /^([A-Za-z0-9_.-]+)\(\((.+)\)\)$/.exec(token)
  if (circleMatch) {
    const [, id, label] = circleMatch
    nodeMap.set(id, { id, label: cleanQuotes(label), shape: 'circle', group: currentGroup })
    return id
  }
  const diamondMatch = /^([A-Za-z0-9_.-]+)\{(.+)\}$/.exec(token)
  if (diamondMatch) {
    const [, id, label] = diamondMatch
    nodeMap.set(id, { id, label: cleanQuotes(label), shape: 'diamond', group: currentGroup })
    return id
  }
  const roundMatch = /^([A-Za-z0-9_.-]+)\((.+)\)$/.exec(token)
  if (roundMatch) {
    const [, id, label] = roundMatch
    nodeMap.set(id, { id, label: cleanQuotes(label), shape: 'round', group: currentGroup })
    return id
  }
  const rectMatch = /^([A-Za-z0-9_.-]+)\[(.+)\]$/.exec(token)
  if (rectMatch) {
    const [, id, label] = rectMatch
    nodeMap.set(id, { id, label: cleanQuotes(label), shape: 'rect', group: currentGroup })
    return id
  }

  const bareId = token.replace(/[^A-Za-z0-9_.\u4e00-\u9fa5-]/g, '') || token
  if (!nodeMap.has(bareId)) {
    nodeMap.set(bareId, {
      id: bareId,
      label: cleanQuotes(bareId),
      shape: 'round',
      group: currentGroup,
    })
  }
  return bareId
}

function cleanQuotes(s: string): string {
  return s.trim().replace(/^["']|["']$/g, '')
}

function parseMermaid(rawCode: string): DiagramModel {
  const lines = rawCode
    .replace(/\r\n/g, '\n')
    .split('\n')
    .map((l) => l.trim())
    .filter((l) => l.length > 0 && !l.startsWith('%%'))

  if (lines.length === 0) return null
  const first = lines[0]

  // 1. Sequence diagram
  if (/^sequenceDiagram\b/i.test(first)) {
    const pMap = new Map<string, string>()
    const messages: SequenceMessage[] = []

    for (let i = 1; i < lines.length; i++) {
      const line = lines[i]
      const pMatch = /^(?:participant|actor)\s+([^\s]+)(?:\s+as\s+(.+))?$/i.exec(line)
      if (pMatch) {
        const id = pMatch[1]
        const label = pMatch[2] ? cleanQuotes(pMatch[2]) : id
        pMap.set(id, label)
        continue
      }
      const msgMatch = /^([^\s-]+?)\s*(-->>|->>|-->|->)\s*([^\s:]+?)\s*:\s*(.*)$/.exec(line)
      if (msgMatch) {
        const [, from, arrow, to, text] = msgMatch
        if (!pMap.has(from)) pMap.set(from, from)
        if (!pMap.has(to)) pMap.set(to, to)
        messages.push({
          from,
          to,
          text: cleanQuotes(text),
          dashed: arrow.startsWith('--'),
        })
      }
    }
    if (pMap.size === 0 && messages.length === 0) return null
    return {
      kind: 'sequence',
      participants: Array.from(pMap.entries()).map(([id, label]) => ({ id, label })),
      messages,
    }
  }

  // 2. Flowchart / Graph / stateDiagram
  const flowHeader = /^(?:graph|flowchart)\s*(TD|TB|LR|RL|BT)?/i.exec(first)
  const stateHeader = /^stateDiagram(?:-v2)?\b/i.test(first)
  if (!flowHeader && !stateHeader) return null

  const dirToken = flowHeader?.[1]?.toUpperCase() ?? 'TB'
  const direction: 'TB' | 'LR' = dirToken === 'LR' || dirToken === 'RL' ? 'LR' : 'TB'

  const nodeMap = new Map<string, ParsedNode>()
  const edges: ParsedEdge[] = []
  let currentGroup: string | undefined

  for (let i = 1; i < lines.length; i++) {
    const line = lines[i]
    if (/^(?:classDef|class|style|linkStyle|click|direction)\b/i.test(line)) continue
    if (/^subgraph\b/i.test(line)) {
      const gName = line.replace(/^subgraph\s+/i, '').trim()
      currentGroup = cleanQuotes(gName)
      continue
    }
    if (/^end\b/i.test(line)) {
      currentGroup = undefined
      continue
    }

    // Match edge with optional |label| or stateDiagram : label (only when right side has no bracket/paren after colon)
    const edgeRegex =
      /^(.+?)\s*(==>|-\.->|-->|---|--)\s*(?:\|([^|]+)\|\s*)?([^\s:[\](){}]+(?:\s*[[({].+[\])}])?)(?:\s*:\s*(.+))?$/
    const m = edgeRegex.exec(line)
    if (m) {
      const [, leftRaw, arrow, pipeLabel, rightRaw, colonLabel] = m
      const fromId = parseNodeToken(leftRaw, nodeMap, currentGroup)
      const toId = parseNodeToken(rightRaw, nodeMap, currentGroup)
      const style: 'solid' | 'dashed' | 'thick' =
        arrow === '-.->' ? 'dashed' : arrow === '==' || arrow === '==>' ? 'thick' : 'solid'
      edges.push({
        from: fromId,
        to: toId,
        label: pipeLabel ? cleanQuotes(pipeLabel) : colonLabel ? cleanQuotes(colonLabel) : undefined,
        style,
      })
      continue
    }

    // Standalone node declaration
    if (/^[A-Za-z0-9_.-]+[([{].+[\])}]$/.test(line)) {
      parseNodeToken(line, nodeMap, currentGroup)
    }
  }

  if (nodeMap.size === 0) return null
  return {
    kind: 'flowchart',
    direction,
    nodes: Array.from(nodeMap.values()),
    edges,
  }
}

interface PositionedNode extends ParsedNode {
  x: number
  y: number
  w: number
  h: number
  layer: number
}

function layoutSugiyama(model: FlowchartModel): {
  width: number
  height: number
  nodes: Map<string, PositionedNode>
} {
  const inDegree = new Map<string, number>()
  const adj = new Map<string, string[]>()
  for (const n of model.nodes) {
    inDegree.set(n.id, 0)
    adj.set(n.id, [])
  }
  for (const e of model.edges) {
    if (e.from !== e.to && adj.has(e.from) && inDegree.has(e.to)) {
      adj.get(e.from)?.push(e.to)
      inDegree.set(e.to, (inDegree.get(e.to) ?? 0) + 1)
    }
  }

  // Longest-path layering with cycle guard
  const layerMap = new Map<string, number>()
  const queue: string[] = []
  for (const n of model.nodes) {
    if ((inDegree.get(n.id) ?? 0) === 0) {
      layerMap.set(n.id, 0)
      queue.push(n.id)
    }
  }
  if (queue.length === 0 && model.nodes.length > 0) {
    layerMap.set(model.nodes[0].id, 0)
    queue.push(model.nodes[0].id)
  }

  const visitedCount = new Map<string, number>()
  while (queue.length > 0) {
    const u = queue.shift()!
    const uLayer = layerMap.get(u) ?? 0
    for (const v of adj.get(u) ?? []) {
      const visits = (visitedCount.get(v) ?? 0) + 1
      visitedCount.set(v, visits)
      if (visits <= model.nodes.length) {
        const nextLayer = Math.max(layerMap.get(v) ?? 0, uLayer + 1)
        layerMap.set(v, nextLayer)
        queue.push(v)
      }
    }
  }

  for (const n of model.nodes) {
    if (!layerMap.has(n.id)) layerMap.set(n.id, 0)
  }

  const layers = new Map<number, ParsedNode[]>()
  let maxLayer = 0
  for (const n of model.nodes) {
    const l = layerMap.get(n.id) ?? 0
    maxLayer = Math.max(maxLayer, l)
    const bucket = layers.get(l) ?? []
    bucket.push(n)
    layers.set(l, bucket)
  }

  const isLR = model.direction === 'LR'
  const layerGap = isLR ? 185 : 96
  const siblingGap = isLR ? 72 : 175
  const padX = 48
  const padY = 42

  let maxNodesInLayer = 1
  layers.forEach((arr) => {
    maxNodesInLayer = Math.max(maxNodesInLayer, arr.length)
  })

  const totalPrimary = maxLayer * layerGap
  const totalSecondary = (maxNodesInLayer - 1) * siblingGap

  const width = Math.max(380, (isLR ? totalPrimary : totalSecondary) + padX * 2 + 150)
  const height = Math.max(180, (isLR ? totalSecondary : totalPrimary) + padY * 2 + 64)

  const positioned = new Map<string, PositionedNode>()
  layers.forEach((arr, l) => {
    const span = (arr.length - 1) * siblingGap
    arr.forEach((n, idx) => {
      const charCount = Array.from(n.label).length
      const w = n.shape === 'state-start' ? 28 : Math.max(96, Math.min(200, charCount * 11 + 34))
      const h = n.shape === 'state-start' ? 28 : n.shape === 'diamond' ? 52 : 40
      const primaryPos = padX + 75 + l * layerGap
      const secondaryCenter = (isLR ? height : width) / 2
      const secondaryPos = secondaryCenter - span / 2 + idx * siblingGap

      positioned.set(n.id, {
        ...n,
        x: isLR ? primaryPos : secondaryPos,
        y: isLR ? secondaryPos : padY + 24 + l * layerGap,
        w,
        h,
        layer: l,
      })
    })
  })

  return { width, height, nodes: positioned }
}

export function MermaidDiagram({
  code,
  title = '架构拓扑图',
  onOpenLightbox,
  style,
}: MermaidDiagramProps): React.JSX.Element {
  const [tab, setTab] = useState<'diagram' | 'source'>('diagram')
  const svgRef = useRef<SVGSVGElement | null>(null)
  const { openLightbox } = useMediaLightbox()

  const parsed = useMemo(() => parseMermaid(code), [code])

  if (!parsed) {
    return <CodeBlock code={code} language="mermaid" filename={title} style={style} />
  }

  const handleZoomOpen = () => {
    if (!svgRef.current) return
    const dataUrl = serializeSvgForLightbox(svgRef.current)
    if (onOpenLightbox) {
      onOpenLightbox(dataUrl, title)
    } else {
      openLightbox({ src: dataUrl, title })
    }
  }

  return (
    <div
      data-cds="MermaidDiagram"
      style={{
        borderRadius: 'var(--radius-xl, 12px)',
        background: 'var(--cds-surface-2)',
        boxShadow: 'var(--cds-panel-shadow)',
        overflow: 'hidden',
        margin: '10px 0',
        ...style,
      }}
    >
      {/* 顶部工具栏 */}
      <div
        style={{
          height: 38,
          padding: '0 12px',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          background: 'var(--cds-surface-3)',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          fontSize: 12,
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <span style={{ color: 'var(--cds-clay)', fontWeight: 600 }}>❖</span>
          <span
            style={{
              fontWeight: 'var(--cds-wght-semibold, 580)',
              color: 'var(--cds-text-primary)',
            }}
          >
            {title}
          </span>
        </div>

        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <SegmentedControl<'diagram' | 'source'>
            size="sm"
            value={tab}
            onChange={setTab}
            options={[
              { value: 'diagram', label: '视图' },
              { value: 'source', label: '源码' },
            ]}
          />
          {tab === 'diagram' && (
            <button
              type="button"
              onClick={handleZoomOpen}
              className="cds-btn-squish cds-hover-ghost"
              title="全屏光标缩放检视"
              style={{
                height: 24,
                padding: '0 8px',
                borderRadius: 6,
                border: 'none',
                background: 'transparent',
                color: 'var(--cds-text-secondary)',
                fontSize: 12,
                cursor: 'pointer',
              }}
            >
              放大检视 ⤢
            </button>
          )}
          <CopyButton text={code} size="xs" />
        </div>
      </div>

      {tab === 'source' ? (
        <CodeBlock
          code={code}
          language="mermaid"
          style={{ margin: 0, borderRadius: 0 }}
        />
      ) : (
        <div
          style={{
            padding: '18px 16px',
            overflowX: 'auto',
            display: 'flex',
            justifyContent: 'center',
            background: 'var(--cds-surface-1)',
          }}
        >
          {parsed.kind === 'flowchart' ? (
            <FlowchartSvg model={parsed} svgRef={svgRef} onClick={handleZoomOpen} />
          ) : (
            <SequenceSvg model={parsed} svgRef={svgRef} onClick={handleZoomOpen} />
          )}
        </div>
      )}
    </div>
  )
}

function FlowchartSvg({
  model,
  svgRef,
  onClick,
}: {
  model: FlowchartModel
  svgRef: React.RefObject<SVGSVGElement | null>
  onClick: () => void
}): React.JSX.Element {
  const layout = useMemo(() => layoutSugiyama(model), [model])
  const isLR = model.direction === 'LR'

  return (
    <svg
      ref={svgRef}
      xmlns="http://www.w3.org/2000/svg"
      viewBox={`0 0 ${layout.width} ${layout.height}`}
      onClick={onClick}
      style={{
        width: '100%',
        maxWidth: layout.width,
        height: 'auto',
        cursor: 'zoom-in',
        fontFamily: 'var(--font-anthropic-sans)',
      }}
    >
      <defs>
        <marker
          id="cds-arrow"
          viewBox="0 0 10 10"
          refX="8"
          refY="5"
          markerWidth="6"
          markerHeight="6"
          orient="auto-start-reverse"
        >
          <path d="M 0 1.5 L 8.5 5 L 0 8.5 z" fill="var(--cds-text-tertiary)" />
        </marker>
      </defs>

      {/* 有向边 (三次贝塞尔平滑连线) */}
      {model.edges.map((e, idx) => {
        const u = layout.nodes.get(e.from)
        const v = layout.nodes.get(e.to)
        if (!u || !v) return null

        const x1 = isLR ? u.x + u.w / 2 : u.x
        const y1 = isLR ? u.y : u.y + u.h / 2
        const x2 = isLR ? v.x - v.w / 2 : v.x
        const y2 = isLR ? v.y : v.y - v.h / 2

        const cx1 = isLR ? (x1 + x2) / 2 : x1
        const cy1 = isLR ? y1 : (y1 + y2) / 2
        const cx2 = isLR ? (x1 + x2) / 2 : x2
        const cy2 = isLR ? y2 : (y1 + y2) / 2

        const d = `M ${x1} ${y1} C ${cx1} ${cy1}, ${cx2} ${cy2}, ${x2} ${y2}`
        const mx = (x1 + x2) / 2
        const my = (y1 + y2) / 2

        return (
          <g key={idx}>
            <path
              d={d}
              fill="none"
              stroke="var(--cds-text-tertiary)"
              strokeWidth={e.style === 'thick' ? 2.2 : 1.5}
              strokeDasharray={e.style === 'dashed' ? '4 4' : undefined}
              markerEnd="url(#cds-arrow)"
            />
            {e.label && (
              <g transform={`translate(${mx}, ${my})`}>
                <rect
                  x={-Math.max(24, e.label.length * 4.5)}
                  y={-10}
                  width={Math.max(48, e.label.length * 9)}
                  height={20}
                  rx={5}
                  fill="var(--cds-surface-3)"
                  stroke="var(--cds-border)"
                  strokeWidth="1"
                />
                <text
                  textAnchor="middle"
                  dominantBaseline="central"
                  fill="var(--cds-text-secondary)"
                  fontSize="11"
                >
                  {e.label}
                </text>
              </g>
            )}
          </g>
        )
      })}

      {/* 节点 */}
      {Array.from(layout.nodes.values()).map((n) => {
        const halfW = n.w / 2
        const halfH = n.h / 2
        return (
          <g key={n.id} transform={`translate(${n.x}, ${n.y})`}>
            {n.shape === 'diamond' ? (
              <polygon
                points={`0,${-halfH} ${halfW},0 0,${halfH} ${-halfW},0`}
                fill="var(--cds-surface-2)"
                stroke="var(--cds-clay)"
                strokeWidth="1.4"
              />
            ) : n.shape === 'circle' || n.shape === 'state-start' ? (
              <circle
                r={n.shape === 'state-start' ? 10 : Math.max(halfH, 22)}
                fill={n.shape === 'state-start' ? 'var(--cds-clay)' : 'var(--cds-surface-2)'}
                stroke="var(--cds-clay)"
                strokeWidth="1.4"
              />
            ) : (
              <rect
                x={-halfW}
                y={-halfH}
                width={n.w}
                height={n.h}
                rx={n.shape === 'round' ? 10 : 6}
                fill="var(--cds-surface-2)"
                stroke="var(--cds-border-strong)"
                strokeWidth="1.2"
              />
            )}
            {n.shape !== 'state-start' && (
              <text
                textAnchor="middle"
                dominantBaseline="central"
                fill="var(--cds-text-primary)"
                fontSize="12"
                fontWeight="500"
              >
                {n.label}
              </text>
            )}
          </g>
        )
      })}
    </svg>
  )
}

function SequenceSvg({
  model,
  svgRef,
  onClick,
}: {
  model: SequenceModel
  svgRef: React.RefObject<SVGSVGElement | null>
  onClick: () => void
}): React.JSX.Element {
  const colGap = 165
  const rowGap = 46
  const padX = 90
  const padY = 36
  const width = Math.max(380, (model.participants.length - 1) * colGap + padX * 2)
  const height = Math.max(180, model.messages.length * rowGap + padY * 2 + 60)

  const xMap = new Map<string, number>()
  model.participants.forEach((p, idx) => {
    xMap.set(p.id, padX + idx * colGap)
  })

  return (
    <svg
      ref={svgRef}
      xmlns="http://www.w3.org/2000/svg"
      viewBox={`0 0 ${width} ${height}`}
      onClick={onClick}
      style={{
        width: '100%',
        maxWidth: width,
        height: 'auto',
        cursor: 'zoom-in',
        fontFamily: 'var(--font-anthropic-sans)',
      }}
    >
      <defs>
        <marker
          id="cds-seq-arrow"
          viewBox="0 0 10 10"
          refX="8"
          refY="5"
          markerWidth="6"
          markerHeight="6"
          orient="auto-start-reverse"
        >
          <path d="M 0 1.5 L 8.5 5 L 0 8.5 z" fill="var(--cds-clay)" />
        </marker>
      </defs>

      {/* 参与者与生命线 */}
      {model.participants.map((p) => {
        const cx = xMap.get(p.id) ?? padX
        return (
          <g key={p.id}>
            <line
              x1={cx}
              y1={padY + 18}
              x2={cx}
              y2={height - 24}
              stroke="var(--cds-border-strong)"
              strokeDasharray="4 4"
              strokeWidth="1.2"
            />
            <rect
              x={cx - 56}
              y={padY - 14}
              width={112}
              height={32}
              rx={8}
              fill="var(--cds-surface-2)"
              stroke="var(--cds-border-strong)"
              strokeWidth="1.2"
            />
            <text
              x={cx}
              y={padY + 2}
              textAnchor="middle"
              dominantBaseline="central"
              fill="var(--cds-text-primary)"
              fontSize="12"
              fontWeight="580"
            >
              {p.label}
            </text>
          </g>
        )
      })}

      {/* 消息连线 */}
      {model.messages.map((m, idx) => {
        const x1 = xMap.get(m.from) ?? padX
        const x2 = xMap.get(m.to) ?? padX
        const y = padY + 52 + idx * rowGap
        const midX = (x1 + x2) / 2
        return (
          <g key={idx}>
            <line
              x1={x1}
              y1={y}
              x2={x2}
              y2={y}
              stroke="var(--cds-clay)"
              strokeWidth="1.5"
              strokeDasharray={m.dashed ? '4 4' : undefined}
              markerEnd="url(#cds-seq-arrow)"
            />
            {m.text && (
              <text
                x={midX}
                y={y - 8}
                textAnchor="middle"
                fill="var(--cds-text-secondary)"
                fontSize="12"
              >
                {m.text}
              </text>
            )}
          </g>
        )
      })}
    </svg>
  )
}

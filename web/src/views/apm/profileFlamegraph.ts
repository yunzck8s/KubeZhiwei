import type { CorootProfileFrame } from '../../api/corootProfiling.ts'

export interface ProfileCell {
  frame: CorootProfileFrame
  path: string[]
  left: number
  width: number
}

const PACKAGE_ACCENT_VARS = [
  'var(--cds-interact)',
  'var(--cds-series-cyan)',
  'var(--cds-series-purple)',
  'var(--cds-info)',
] as const

function hashString(text: string): number {
  let h = 2166136261
  for (let i = 0; i < text.length; i++) {
    h ^= text.charCodeAt(i)
    h = Math.imul(h, 16777619)
  }
  return h >>> 0
}

export function resolveProfileFocus(root: CorootProfileFrame, path: string[]) {
  let frame = root
  let depth = 0
  for (const name of path) {
    const next = frame.children?.find((child) => child.name === name)
    if (!next) break
    frame = next
    depth++
  }
  return { frame, path: path.slice(0, depth) }
}

export function buildProfileFlameRows(root: CorootProfileFrame): ProfileCell[][] {
  if (root.total <= 0) return []
  const rows: ProfileCell[][] = [[{ frame: root, path: [], left: 0, width: 100 }]]
  for (const row of rows) {
    const next: ProfileCell[] = []
    for (const { frame, path, left, width } of row) {
      const end = left + width
      let offset = left
      for (const child of frame.children ?? []) {
        if (child.total <= 0) continue
        const childWidth = Math.min((width * child.total) / frame.total, end - offset)
        // Preserve the space for small frames and self weight without rendering sub-pixel controls.
        if (childWidth >= 0.2) {
          next.push({ frame: child, path: [...path, child.name], left: offset, width: childWidth })
        }
        offset += childWidth
      }
    }
    if (next.length > 0) rows.push(next)
  }
  return rows
}

export interface FrameDiffSummary {
  basePct: number
  compPct: number
  deltaPct: number
}

export function computeFrameDiffPercent(
  frame: CorootProfileFrame,
  baseRootTotal: number,
  compRootTotal: number,
): FrameDiffSummary {
  const basePct = baseRootTotal > 0 ? ((frame.base ?? 0) / baseRootTotal) * 100 : 0
  const compPct = compRootTotal > 0 ? ((frame.comp ?? 0) / compRootTotal) * 100 : 0
  return {
    basePct,
    compPct,
    deltaPct: compPct - basePct,
  }
}

export function resolveFlameFrameBackground(
  frame: CorootProfileFrame,
  options: {
    diffMode: boolean
    baseRootTotal: number
    compRootTotal: number
    matched?: boolean
    isRoot?: boolean
  },
): string {
  if (options.matched) {
    return 'color-mix(in srgb, var(--cds-interact) 62%, var(--cds-surface-3))'
  }
  if (options.isRoot) {
    return 'color-mix(in srgb, var(--cds-interact) 22%, var(--cds-surface-3))'
  }
  if (options.diffMode) {
    const { deltaPct } = computeFrameDiffPercent(
      frame,
      options.baseRootTotal,
      options.compRootTotal,
    )
    if (Math.abs(deltaPct) < 0.2) {
      return 'var(--cds-surface-3)'
    }
    const alpha = Math.round(Math.min(46, 16 + Math.abs(deltaPct) * 2.2))
    const token = deltaPct > 0 ? 'var(--cds-error)' : 'var(--cds-success)'
    return `color-mix(in srgb, ${token} ${alpha}%, var(--cds-surface-3))`
  }

  const key = (frame.colorBy || frame.name || 'root').trim()
  const hash = hashString(key)
  const accent = PACKAGE_ACCENT_VARS[hash % PACKAGE_ACCENT_VARS.length]
  const alpha = 24 + (hash % 18)
  return `color-mix(in srgb, ${accent} ${alpha}%, var(--cds-surface-3))`
}

export function isFlameFrameMatch(frame: CorootProfileFrame, query: string): boolean {
  const q = query.trim().toLowerCase()
  if (!q) return false
  return (
    frame.name.toLowerCase().includes(q) ||
    Boolean(frame.colorBy && frame.colorBy.toLowerCase().includes(q))
  )
}

export function summarizeFlameSearch(
  focusRoot: CorootProfileFrame,
  query: string,
): { matchedWeight: number; matchedPct: number; matchedCount: number } {
  const q = query.trim().toLowerCase()
  if (!q || focusRoot.total <= 0) {
    return { matchedWeight: 0, matchedPct: 0, matchedCount: 0 }
  }

  let matchedCount = 0

  function walk(node: CorootProfileFrame, ancestorMatched: boolean): number {
    const selfMatched = isFlameFrameMatch(node, q)
    if (selfMatched) matchedCount++

    if (selfMatched && !ancestorMatched) {
      // Count subtree inclusive weight once; still traverse children for matchedCount
      for (const child of node.children ?? []) {
        walk(child, true)
      }
      return node.total
    }

    let sum = 0
    for (const child of node.children ?? []) {
      sum += walk(child, ancestorMatched)
    }
    return ancestorMatched ? 0 : sum
  }

  const matchedWeight = walk(focusRoot, false)
  const matchedPct = Math.min(100, (matchedWeight / focusRoot.total) * 100)
  return { matchedWeight, matchedPct, matchedCount }
}

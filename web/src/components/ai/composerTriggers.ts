// Extracted trigger parsing & cluster mention helpers for ChatComposer / ComposerTriggerPopover.
// Supports /, @ (files/namespaces), # (clusters), and ! (terminal).

export type TriggerKind = '/' | '@' | '#' | '!'

export interface TriggerMatch {
  kind: TriggerKind
  query: string
  start: number
  end: number
}

export interface ClusterMentionOption {
  id: string
  label: string
  insertText: string
  meta?: string
}

/**
 * Detects an active mention trigger token directly preceding the cursor.
 */
export function detectComposerTrigger(value: string, cursorPos: number): TriggerMatch | null {
  const safeCursor = Math.max(0, Math.min(cursorPos, value.length))
  const before = value.slice(0, safeCursor)

  if (before.startsWith('!')) {
    return {
      kind: '!',
      query: before.slice(1),
      start: 0,
      end: safeCursor,
    }
  }

  const slashMatch = /^\/([^\s/]*)$/.exec(before)
  if (slashMatch) {
    return {
      kind: '/',
      query: slashMatch[1] ?? '',
      start: 0,
      end: safeCursor,
    }
  }

  const tokenMatch = /(^|[\s([{"'])([@#])([^\s@#]*)$/.exec(before)
  if (tokenMatch) {
    const kind = tokenMatch[2] as '@' | '#'
    const query = tokenMatch[3] ?? ''
    const start = safeCursor - query.length - 1
    return {
      kind,
      query,
      start,
      end: safeCursor,
    }
  }

  return null
}

/**
 * Builds filterable `#cluster` mention options from AppContext clusters.
 */
export function buildClusterMentionOptions(
  clusters: ReadonlyArray<{ name: string; label?: string; env?: string } | string>,
  query: string,
): ClusterMentionOption[] {
  const needle = query.trim().toLowerCase()
  const out: ClusterMentionOption[] = []
  for (const item of clusters) {
    const name = typeof item === 'string' ? item : item.name
    if (!name) continue
    const label = typeof item === 'string' ? name : item.label || name
    const meta = typeof item === 'string' ? undefined : item.env
    if (
      needle &&
      !name.toLowerCase().includes(needle) &&
      !label.toLowerCase().includes(needle)
    ) {
      continue
    }
    out.push({
      id: `cluster:${name}`,
      label,
      insertText: `#${name} `,
      meta,
    })
  }
  return out
}

export function applyComposerTriggerReplacement(
  value: string,
  match: TriggerMatch,
  replacement: string,
): { nextValue: string; nextCursor: number } {
  const prefix = value.slice(0, match.start)
  const suffix = value.slice(match.end)
  const nextValue = `${prefix}${replacement}${suffix}`
  return {
    nextValue,
    nextCursor: prefix.length + replacement.length,
  }
}

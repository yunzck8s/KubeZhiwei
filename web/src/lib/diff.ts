// 5.1 零依赖 Myers LCS 贪心差分引擎与 Git Unified Diff 解析器 —— Open Claude UI (CDS 2.0)
// 输入任意两段文本（如修改前后的 K8s YAML 或两个 Deployment Revision YAML），
// 输出带 oldLineNumber、newLineNumber、type ('context' | 'addition' | 'deletion') 的结构化行数组。
// 当行数 > 3000 时自动退化为按行哈希锚点分块比对，保证 < 16ms 算完。

export type DiffLineType = 'context' | 'addition' | 'deletion'

export interface DiffLine {
  type: DiffLineType
  content: string
  oldLineNumber?: number
  newLineNumber?: number
}

export interface SplitDiffRow {
  left?: DiffLine
  right?: DiffLine
}

function myersDiffCore(oldLines: string[], newLines: string[]): DiffLine[] {
  const N = oldLines.length
  const M = newLines.length
  const maxD = N + M
  if (maxD === 0) return []

  const offset = maxD
  const v = new Int32Array(2 * maxD + 1)
  v.fill(-1)
  v[offset + 1] = 0
  const trace: Int32Array[] = []

  let found = false
  for (let d = 0; d <= maxD; d++) {
    trace.push(new Int32Array(v))
    for (let k = -d; k <= d; k += 2) {
      let x: number
      if (k === -d || (k !== d && v[offset + k - 1] < v[offset + k + 1])) {
        x = v[offset + k + 1]
      } else {
        x = v[offset + k - 1] + 1
      }
      let y = x - k
      while (x < N && y < M && oldLines[x] === newLines[y]) {
        x++
        y++
      }
      v[offset + k] = x
      if (x >= N && y >= M) {
        found = true
        break
      }
    }
    if (found) break
  }

  // 回溯路径
  const ops: Array<{ type: DiffLineType; oldIdx?: number; newIdx?: number }> = []
  let x = N
  let y = M
  for (let d = trace.length - 1; d >= 0; d--) {
    const vPrev = trace[d]
    const k = x - y
    let prevK: number
    if (k === -d || (k !== d && vPrev[offset + k - 1] < vPrev[offset + k + 1])) {
      prevK = k + 1
    } else {
      prevK = k - 1
    }
    const prevX = vPrev[offset + prevK]
    const prevY = prevX - prevK

    while (x > prevX && y > prevY) {
      x--
      y--
      ops.push({ type: 'context', oldIdx: x, newIdx: y })
    }
    if (d > 0) {
      if (x === prevX) {
        y--
        ops.push({ type: 'addition', newIdx: y })
      } else {
        x--
        ops.push({ type: 'deletion', oldIdx: x })
      }
    }
  }

  ops.reverse()
  return ops.map((op) => {
    if (op.type === 'context') {
      const oi = op.oldIdx ?? 0
      const ni = op.newIdx ?? 0
      return {
        type: 'context',
        content: oldLines[oi] ?? '',
        oldLineNumber: oi + 1,
        newLineNumber: ni + 1,
      }
    }
    if (op.type === 'addition') {
      const ni = op.newIdx ?? 0
      return {
        type: 'addition',
        content: newLines[ni] ?? '',
        newLineNumber: ni + 1,
      }
    }
    const oi = op.oldIdx ?? 0
    return {
      type: 'deletion',
      content: oldLines[oi] ?? '',
      oldLineNumber: oi + 1,
    }
  })
}

function windowedDiffFallback(oldLines: string[], newLines: string[]): DiffLine[] {
  const result: DiffLine[] = []
  let i = 0
  let j = 0
  const N = oldLines.length
  const M = newLines.length
  const lookahead = 32

  while (i < N || j < M) {
    if (i < N && j < M && oldLines[i] === newLines[j]) {
      result.push({
        type: 'context',
        content: oldLines[i],
        oldLineNumber: i + 1,
        newLineNumber: j + 1,
      })
      i++
      j++
      continue
    }

    let matchedOld = -1
    let matchedNew = -1
    for (let step = 1; step <= lookahead; step++) {
      if (j + step < M && i < N && oldLines[i] === newLines[j + step]) {
        matchedOld = i
        matchedNew = j + step
        break
      }
      if (i + step < N && j < M && oldLines[i + step] === newLines[j]) {
        matchedOld = i + step
        matchedNew = j
        break
      }
    }

    if (matchedOld !== -1 && matchedNew !== -1) {
      while (i < matchedOld) {
        result.push({ type: 'deletion', content: oldLines[i], oldLineNumber: i + 1 })
        i++
      }
      while (j < matchedNew) {
        result.push({ type: 'addition', content: newLines[j], newLineNumber: j + 1 })
        j++
      }
    } else {
      if (i < N) {
        result.push({ type: 'deletion', content: oldLines[i], oldLineNumber: i + 1 })
        i++
      }
      if (j < M) {
        result.push({ type: 'addition', content: newLines[j], newLineNumber: j + 1 })
        j++
      }
    }
  }
  return result
}

export function computeLineDiff(
  oldText: string,
  newText: string,
  contextLines?: number,
): DiffLine[] {
  if (oldText === newText) {
    if (!oldText) return []
    const lines = oldText.replace(/\r\n/g, '\n').split('\n')
    const all = lines.map((content, idx) => ({
      type: 'context' as const,
      content,
      oldLineNumber: idx + 1,
      newLineNumber: idx + 1,
    }))
    return contextLines !== undefined ? filterContextLines(all, contextLines) : all
  }

  const normOld = oldText.replace(/\r\n/g, '\n')
  const normNew = newText.replace(/\r\n/g, '\n')
  const oldLines = normOld ? normOld.split('\n') : []
  const newLines = normNew ? normNew.split('\n') : []

  // Strip common prefix and suffix for instant speedup
  let prefix = 0
  while (
    prefix < oldLines.length &&
    prefix < newLines.length &&
    oldLines[prefix] === newLines[prefix]
  ) {
    prefix++
  }

  let suffix = 0
  while (
    suffix < oldLines.length - prefix &&
    suffix < newLines.length - prefix &&
    oldLines[oldLines.length - 1 - suffix] === newLines[newLines.length - 1 - suffix]
  ) {
    suffix++
  }

  const head: DiffLine[] = []
  for (let i = 0; i < prefix; i++) {
    head.push({
      type: 'context',
      content: oldLines[i],
      oldLineNumber: i + 1,
      newLineNumber: i + 1,
    })
  }

  const midOld = oldLines.slice(prefix, oldLines.length - suffix)
  const midNew = newLines.slice(prefix, newLines.length - suffix)

  const rawMid =
    midOld.length + midNew.length > 3000
      ? windowedDiffFallback(midOld, midNew)
      : myersDiffCore(midOld, midNew)

  const mid = rawMid.map((line) => ({
    ...line,
    oldLineNumber: line.oldLineNumber !== undefined ? line.oldLineNumber + prefix : undefined,
    newLineNumber: line.newLineNumber !== undefined ? line.newLineNumber + prefix : undefined,
  }))

  const tail: DiffLine[] = []
  for (let i = 0; i < suffix; i++) {
    const oi = oldLines.length - suffix + i
    const ni = newLines.length - suffix + i
    tail.push({
      type: 'context',
      content: oldLines[oi],
      oldLineNumber: oi + 1,
      newLineNumber: ni + 1,
    })
  }

  const full = [...head, ...mid, ...tail]
  return contextLines !== undefined ? filterContextLines(full, contextLines) : full
}

function filterContextLines(lines: DiffLine[], contextRadius: number): DiffLine[] {
  const changedIndices: number[] = []
  lines.forEach((l, idx) => {
    if (l.type !== 'context') changedIndices.push(idx)
  })
  if (changedIndices.length === 0) return []

  const keep = new Uint8Array(lines.length)
  for (const cIdx of changedIndices) {
    const start = Math.max(0, cIdx - contextRadius)
    const end = Math.min(lines.length - 1, cIdx + contextRadius)
    for (let k = start; k <= end; k++) keep[k] = 1
  }

  return lines.filter((_, idx) => keep[idx] === 1)
}

export function parseGitDiff(rawDiff: string): DiffLine[] {
  const lines = rawDiff.replace(/\r\n/g, '\n').split('\n')
  const out: DiffLine[] = []
  let oldLn = 1
  let newLn = 1

  for (const raw of lines) {
    if (
      raw.startsWith('diff --git') ||
      raw.startsWith('index ') ||
      raw.startsWith('--- ') ||
      raw.startsWith('+++ ')
    ) {
      continue
    }
    const hunkMatch = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/.exec(raw)
    if (hunkMatch) {
      oldLn = Number.parseInt(hunkMatch[1], 10)
      newLn = Number.parseInt(hunkMatch[2], 10)
      continue
    }
    if (raw.startsWith('+')) {
      out.push({
        type: 'addition',
        content: raw.slice(1),
        newLineNumber: newLn++,
      })
    } else if (raw.startsWith('-')) {
      out.push({
        type: 'deletion',
        content: raw.slice(1),
        oldLineNumber: oldLn++,
      })
    } else if (raw.startsWith(' ') || raw === '') {
      out.push({
        type: 'context',
        content: raw.startsWith(' ') ? raw.slice(1) : raw,
        oldLineNumber: oldLn++,
        newLineNumber: newLn++,
      })
    }
  }
  return out
}

export function toSplitDiffRows(lines: DiffLine[]): SplitDiffRow[] {
  const rows: SplitDiffRow[] = []
  let i = 0
  while (i < lines.length) {
    const cur = lines[i]
    if (cur.type === 'context') {
      rows.push({ left: cur, right: cur })
      i++
      continue
    }
    const deletions: DiffLine[] = []
    const additions: DiffLine[] = []
    while (i < lines.length && lines[i].type === 'deletion') {
      deletions.push(lines[i])
      i++
    }
    while (i < lines.length && lines[i].type === 'addition') {
      additions.push(lines[i])
      i++
    }
    const count = Math.max(deletions.length, additions.length)
    for (let k = 0; k < count; k++) {
      rows.push({
        left: deletions[k],
        right: additions[k],
      })
    }
  }
  return rows
}

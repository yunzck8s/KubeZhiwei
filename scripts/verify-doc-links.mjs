#!/usr/bin/env node
/**
 * Verifies relative Markdown links across governed agent instructions, notes,
 * skills, and core docs, plus line/char budgets for AGENTS.md, tasks/lessons.md, and tasks/todo.md.
 */
import { existsSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { dirname, isAbsolute, join, relative, resolve } from 'node:path'
import { pathToFileURL } from 'node:url'
import { countLines, normalizeLf, stripFencedCodeBlocks } from './agent-note-tree.mjs'

const MAX_BUDGET_LINES = 120
const BUDGET_SPECS = [
  { relPath: 'AGENTS.md', maxLines: MAX_BUDGET_LINES, maxChars: 9000, required: true },
  { relPath: 'DESIGN.md', maxLines: 240, maxChars: 24000, required: true },
  { relPath: 'tasks/lessons.md', maxLines: MAX_BUDGET_LINES, maxChars: 5000, required: true },
  { relPath: 'tasks/todo.md', maxLines: 250, maxChars: 20000, warnChars: 18000, required: false },
]
const ROOT_GOVERNED_FILES = ['AGENTS.md', 'CODING_STANDARDS.md', 'CONTEXT.md', 'DESIGN.md']
const OPTIONAL_GOVERNED_FILES = [
  'deploy/helm/kubea/AGENTS.md',
  'docs/ai-agent-design.md',
  'tasks/todo.md',
]
const NOTES_GOVERNED_FILES = [
  '.agents/notes/README.md',
  '.agents/notes/AGENTS.md',
  '.agents/notes/implemented/AGENTS.md',
  '.agents/notes/archived/AGENTS.md',
]
const ACTIVE_NOTE_LIFECYCLE_DIRS = [
  '.agents/notes/proposed',
  '.agents/notes/implemented',
  '.agents/notes/rejected',
]
const SKIP_LINK_SCHEME_RE = /^(?:https?:|mailto:|file:|data:|tel:)/i

function findClosingBackticks(line, openStart, tickLen) {
  let pos = openStart + tickLen
  while (pos < line.length) {
    if (line[pos] !== '`') {
      pos++
      continue
    }
    let runLen = 0
    while (pos + runLen < line.length && line[pos + runLen] === '`') {
      runLen++
    }
    if (runLen === tickLen) {
      return pos
    }
    pos += runLen
  }
  return -1
}

function countBacktickRun(line, start) {
  let len = 0
  while (start + len < line.length && line[start + len] === '`') {
    len++
  }
  return len
}

function parseLinkDestination(line, destStart) {
  let p = destStart
  while (p < line.length && (line[p] === ' ' || line[p] === '\t')) {
    p++
  }
  if (p >= line.length) return null

  let rawTarget = ''
  if (line[p] === '<') {
    p++
    const targetStart = p
    while (p < line.length && line[p] !== '>') {
      if (line[p] === '\\' && p + 1 < line.length) {
        p += 2
        continue
      }
      p++
    }
    if (p >= line.length) return null
    rawTarget = line.slice(targetStart, p).trim()
    p++ // consume '>'
  } else {
    const targetStart = p
    let parenDepth = 0
    while (p < line.length) {
      const ch = line[p]
      if (ch === '\\' && p + 1 < line.length) {
        p += 2
        continue
      }
      if (ch === ' ' || ch === '\t') break
      if (ch === '(') {
        parenDepth++
      } else if (ch === ')') {
        if (parenDepth === 0) break
        parenDepth--
      }
      p++
    }
    rawTarget = line.slice(targetStart, p).trim()
  }

  while (p < line.length && (line[p] === ' ' || line[p] === '\t')) {
    p++
  }
  if (p < line.length && (line[p] === '"' || line[p] === "'")) {
    const quote = line[p]
    p++
    while (p < line.length && line[p] !== quote) {
      if (line[p] === '\\' && p + 1 < line.length) {
        p += 2
        continue
      }
      p++
    }
    if (p >= line.length) return null
    p++ // consume closing quote
    while (p < line.length && (line[p] === ' ' || line[p] === '\t')) {
      p++
    }
  }

  if (line[p] !== ')') return null
  return { rawTarget, endIdx: p + 1 }
}

function parseInlineLinkAt(line, startIdx) {
  let k = startIdx + 1
  let bracketDepth = 1
  let closeBracket = -1

  while (k < line.length) {
    const ch = line[k]
    if (ch === '\\' && k + 1 < line.length) {
      k += 2
      continue
    }
    if (ch === '`') {
      const tickLen = countBacktickRun(line, k)
      const closeTick = findClosingBackticks(line, k, tickLen)
      k = closeTick !== -1 ? closeTick + tickLen : k + tickLen
      continue
    }
    if (ch === '[') {
      bracketDepth++
    } else if (ch === ']') {
      bracketDepth--
      if (bracketDepth === 0) {
        closeBracket = k
        break
      }
    }
    k++
  }

  if (closeBracket === -1 || line[closeBracket + 1] !== '(') return null
  const dest = parseLinkDestination(line, closeBracket + 2)
  if (!dest) return null

  return {
    label: line.slice(startIdx + 1, closeBracket),
    rawTarget: dest.rawTarget,
    endIdx: dest.endIdx,
  }
}

function stripLeadingFrontmatter(markdown) {
  const lines = normalizeLf(markdown.replace(/^\uFEFF/, '')).split('\n')
  if (!/^---[ \t]*$/.test(lines[0] ?? '')) {
    return markdown
  }
  let endIdx = -1
  for (let i = 1; i < lines.length; i++) {
    if (/^(?:---|\.\.\.)[ \t]*$/.test(lines[i])) {
      endIdx = i
      break
    }
  }
  if (endIdx === -1) return markdown
  for (let i = 0; i <= endIdx; i++) {
    lines[i] = ''
  }
  return lines.join('\n')
}

/**
 * Extracts relative Markdown link targets outside leading YAML frontmatter,
 * fenced code blocks, and inline code spans, while still checking links
 * whose labels contain inline code.
 */
export function extractRelativeLinks(markdown) {
  const proseLines = stripFencedCodeBlocks(stripLeadingFrontmatter(markdown)).split('\n')
  const links = []

  for (let lineIdx = 0; lineIdx < proseLines.length; lineIdx++) {
    const line = proseLines[lineIdx]
    const lineNum = lineIdx + 1
    let i = 0

    while (i < line.length) {
      const ch = line[i]
      if (ch === '\\' && i + 1 < line.length) {
        i += 2
        continue
      }
      if (ch === '`') {
        const tickLen = countBacktickRun(line, i)
        const closeTick = findClosingBackticks(line, i, tickLen)
        i = closeTick !== -1 ? closeTick + tickLen : i + tickLen
        continue
      }
      if (ch === '!' && line[i + 1] === '[') {
        i += 2
        continue
      }
      if (ch === '[') {
        const parsed = parseInlineLinkAt(line, i)
        if (parsed) {
          i = parsed.endIdx
          const rawTarget = parsed.rawTarget
          if (
            rawTarget &&
            !SKIP_LINK_SCHEME_RE.test(rawTarget) &&
            !rawTarget.startsWith('#')
          ) {
            const target = rawTarget.replace(/[?#].*$/, '')
            if (target) {
              links.push({
                label: parsed.label,
                target,
                rawTarget,
                line: lineNum,
              })
            }
          }
          continue
        }
      }
      i++
    }
  }

  return links
}

function collectMarkdownFilesRecursive(dirAbs, outSet) {
  if (!existsSync(dirAbs) || !statSync(dirAbs).isDirectory()) return
  const entries = readdirSync(dirAbs, { withFileTypes: true }).sort((a, b) =>
    a.name < b.name ? -1 : a.name > b.name ? 1 : 0,
  )
  for (const entry of entries) {
    const childAbs = join(dirAbs, entry.name)
    if (entry.isDirectory()) {
      collectMarkdownFilesRecursive(childAbs, outSet)
    } else if (entry.isFile() && entry.name.endsWith('.md')) {
      outSet.add(childAbs)
    }
  }
}

function collectGovernedMarkdownFiles(repoRoot) {
  const files = new Set()

  for (const rel of [...ROOT_GOVERNED_FILES, ...OPTIONAL_GOVERNED_FILES, ...NOTES_GOVERNED_FILES]) {
    const abs = join(repoRoot, rel)
    if (existsSync(abs) && statSync(abs).isFile()) {
      files.add(abs)
    }
  }

  const docsAgentsDir = join(repoRoot, 'docs', 'agents')
  if (existsSync(docsAgentsDir) && statSync(docsAgentsDir).isDirectory()) {
    for (const entry of readdirSync(docsAgentsDir, { withFileTypes: true })) {
      if (entry.isFile() && entry.name.endsWith('.md')) {
        files.add(join(docsAgentsDir, entry.name))
      }
    }
  }

  const docsDesignDir = join(repoRoot, 'docs', 'design')
  if (existsSync(docsDesignDir) && statSync(docsDesignDir).isDirectory()) {
    for (const entry of readdirSync(docsDesignDir, { withFileTypes: true })) {
      if (entry.isFile() && entry.name.endsWith('.md')) {
        files.add(join(docsDesignDir, entry.name))
      }
    }
  }

  for (const relDir of ACTIVE_NOTE_LIFECYCLE_DIRS) {
    collectMarkdownFilesRecursive(join(repoRoot, relDir), files)
  }

  collectMarkdownFilesRecursive(join(repoRoot, '.agents', 'skills'), files)
  collectMarkdownFilesRecursive(join(repoRoot, '.claude', 'agents'), files)

  const archivedPrefix = `${join(repoRoot, '.agents', 'notes', 'archived').replace(/\\/g, '/')}/`
  const archivedAgents = join(repoRoot, '.agents', 'notes', 'archived', 'AGENTS.md').replace(
    /\\/g,
    '/',
  )

  return [...files]
    .filter((abs) => {
      const norm = abs.replace(/\\/g, '/')
      // Never inspect frozen archived note files under .agents/notes/archived/<class>/*.md.
      if (norm.startsWith(archivedPrefix) && norm !== archivedAgents) {
        return false
      }
      return true
    })
    .sort((a, b) => (a < b ? -1 : a > b ? 1 : 0))
}

export function verifyDocLinks(repoRoot) {
  const errors = []

  for (const { relPath, maxLines, maxChars, warnChars, required } of BUDGET_SPECS) {
    const absPath = join(repoRoot, relPath)
    if (!existsSync(absPath) || !statSync(absPath).isFile()) {
      if (required) {
        errors.push(`Missing required line-budgeted file: ${relPath}`)
      }
      continue
    }
    const raw = readFileSync(absPath, 'utf8')
    const lineCount = countLines(raw)
    if (lineCount > maxLines) {
      errors.push(`${relPath} exceeds ${maxLines}-line budget: ${lineCount} lines > ${maxLines}`)
    }
    if (maxChars && raw.length > maxChars) {
      errors.push(
        `${relPath} exceeds ${maxChars}-char density budget: ${raw.length} chars > ${maxChars}`,
      )
    } else if (warnChars && raw.length > warnChars) {
      console.warn(
        `[verify-doc-links] WARN ${relPath} approaching char budget: ${raw.length}/${maxChars} chars (warn > ${warnChars})`,
      )
    }
  }

  const governedFiles = collectGovernedMarkdownFiles(repoRoot)
  let checkedLinks = 0

  for (const absFile of governedFiles) {
    const relFile = relative(repoRoot, absFile).replace(/\\/g, '/')
    const text = readFileSync(absFile, 'utf8')
    const links = extractRelativeLinks(text)
    checkedLinks += links.length

    for (const link of links) {
      const targetAbs = resolve(dirname(absFile), link.target)
      const relTarget = relative(repoRoot, targetAbs).replace(/\\/g, '/')
      if (relTarget === '..' || relTarget.startsWith('../') || isAbsolute(relTarget)) {
        errors.push(
          `${relFile}:${link.line}: relative link "${link.rawTarget}" escapes repository root`,
        )
        continue
      }
      if (!existsSync(targetAbs)) {
        errors.push(
          `${relFile}:${link.line}: broken relative link "${link.rawTarget}" (resolved "${relTarget}" does not exist)`,
        )
      }
    }
  }

  return {
    ok: errors.length === 0,
    errors,
    checkedFiles: governedFiles.length,
    checkedLinks,
  }
}

function main() {
  if (process.argv.slice(2).length > 0) {
    console.error(`[verify-doc-links] Unexpected arguments: ${process.argv.slice(2).join(' ')}`)
    process.exit(1)
  }

  const repoRoot = resolve(import.meta.dirname, '..')
  const result = verifyDocLinks(repoRoot)

  if (!result.ok) {
    console.error(
      `[verify-doc-links] FAILED (${result.errors.length} error(s)):\n` +
        result.errors.map((e) => `  - ${e}`).join('\n'),
    )
    process.exit(1)
  }

  console.log(
    `[verify-doc-links] PASSED (${result.checkedFiles} governed files, ${result.checkedLinks} relative links, line budgets <=${MAX_BUDGET_LINES}).`,
  )
}

const isMain =
  Boolean(process.argv[1]) && pathToFileURL(resolve(process.argv[1])).href === import.meta.url
if (isMain) {
  main()
}

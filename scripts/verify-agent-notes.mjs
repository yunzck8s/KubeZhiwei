#!/usr/bin/env node
/**
 * Verifies `.agents/notes/` structure, format contracts, banned legacy ADR/RFC
 * directories, and immutable LF-normalized SHA-256 seals in `archived/manifest.json`.
 */
import { createHash } from 'node:crypto'
import { existsSync, readFileSync, statSync, writeFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { pathToFileURL } from 'node:url'
import {
  AGENT_NOTE_ARCHIVE,
  FORBIDDEN_LEGACY_DIRS,
  isValidCalendarDate,
  normalizeLf,
  stripFencedCodeBlocks,
  walkAgentNoteTree,
  walkArchivedNotes,
} from './agent-note-tree.mjs'

const TITLE_RE = /^# Agent Note: \S/
const STATUS_PATTERNS = {
  proposed: /^Status: proposed$/,
  implemented: /^Status: implemented$/,
  rejected: /^Status: rejected — \S.*$/,
}
const REQUIRED_H2 = {
  proposed: ['## 问题背景', '## 方案提案', '## 备选方案', '## 验收标准', '## 风险与代价'],
  implemented: ['## 问题背景', '## 最终决策', '## 备选方案', '## 影响与后果'],
  rejected: ['## 问题背景', '## 方案提案', '## 备选方案'],
}
const IMPLEMENTED_BANNED_H2_RE =
  /^## (?:方案提案|实施计划|迁移计划|验收标准|Proposal\b|Plan\b|Migration plan\b|Acceptance criteria\b)/i
const ARCHIVED_DATE_RE = /^Archived: (\d{4}-\d{2}-\d{2})$/
const SHA256_HEX_RE = /^[a-f0-9]{64}$/

function sha256NormalizedLf(raw) {
  return createHash('sha256').update(normalizeLf(raw), 'utf8').digest('hex')
}

function compareLex(a, b) {
  return a < b ? -1 : a > b ? 1 : 0
}

function validateActiveNote(note, errors) {
  const norm = normalizeLf(readFileSync(note.absPath, 'utf8'))
  const lines = norm.split('\n')

  if (!TITLE_RE.test(lines[0] ?? '')) {
    errors.push(`${note.rel}: line 1 must match "# Agent Note: <title>"`)
  }
  if (lines.length < 2 || lines[1] !== '') {
    errors.push(`${note.rel}: line 2 must be blank`)
  }
  const statusPattern = STATUS_PATTERNS[note.lifecycle]
  if (!statusPattern.test(lines[2] ?? '')) {
    errors.push(`${note.rel}: line 3 does not match ${note.lifecycle} Status header`)
  }
  if (lines.length < 4 || lines[3] !== '') {
    errors.push(`${note.rel}: line 4 must be blank`)
  }

  const proseLines = stripFencedCodeBlocks(norm).split('\n')
  const statusLines = proseLines.filter((line) => /^Status:/.test(line))
  if (statusLines.length > 1) {
    errors.push(`${note.rel}: duplicate Status: line in prose (${statusLines.length} found)`)
  }

  const h2Headings = proseLines
    .filter((line) => /^## /.test(line))
    .map((line) => line.trimEnd())

  if (h2Headings.length === 0 || h2Headings[0] !== '## 问题背景') {
    errors.push(`${note.rel}: first H2 heading must be "## 问题背景"`)
  }

  for (const required of REQUIRED_H2[note.lifecycle]) {
    if (!h2Headings.includes(required)) {
      errors.push(`${note.rel}: missing required H2 heading "${required}"`)
    }
  }

  if (note.lifecycle === 'implemented') {
    for (const heading of h2Headings) {
      if (IMPLEMENTED_BANNED_H2_RE.test(heading)) {
        errors.push(`${note.rel}: banned H2 heading in implemented note: "${heading}"`)
      }
    }
  }
}

function validateArchivedNote(item, errors) {
  const raw = readFileSync(item.absPath, 'utf8')
  const norm = normalizeLf(raw)
  const lines = norm.split('\n')

  if (!TITLE_RE.test(lines[0] ?? '')) {
    errors.push(`archived/${item.rel}: line 1 must match "# Agent Note: <title>"`)
  }
  if (lines.length < 2 || lines[1] !== '') {
    errors.push(`archived/${item.rel}: line 2 must be blank`)
  }
  if (!STATUS_PATTERNS.implemented.test(lines[2] ?? '')) {
    errors.push(`archived/${item.rel}: line 3 must be "Status: implemented"`)
  }

  const dateMatch = (lines[3] ?? '').match(ARCHIVED_DATE_RE)
  if (!dateMatch) {
    errors.push(`archived/${item.rel}: line 4 must match "Archived: YYYY-MM-DD"`)
  } else {
    const archivedDate = dateMatch[1]
    if (!isValidCalendarDate(archivedDate)) {
      errors.push(`archived/${item.rel}: invalid Archived calendar date "${archivedDate}"`)
    } else if (archivedDate < item.date) {
      errors.push(
        `archived/${item.rel}: Archived date "${archivedDate}" precedes filename date "${item.date}"`,
      )
    }
  }

  if (lines.length < 5 || lines[4] !== '') {
    errors.push(`archived/${item.rel}: line 5 must be blank`)
  }

  return sha256NormalizedLf(raw)
}

function loadManifest(manifestPath, errors) {
  let parsed
  try {
    parsed = JSON.parse(readFileSync(manifestPath, 'utf8'))
  } catch (err) {
    errors.push(`Invalid JSON in archived/manifest.json: ${err.message}`)
    return null
  }

  if (
    !parsed ||
    typeof parsed !== 'object' ||
    Array.isArray(parsed) ||
    parsed.version !== 1 ||
    !parsed.files ||
    typeof parsed.files !== 'object' ||
    Array.isArray(parsed.files)
  ) {
    errors.push('Invalid archived/manifest.json schema (expected { version: 1, files: { ... } })')
    return null
  }

  return parsed.files
}

function verifyManifestEntries(existingFiles, actualHashes, errors) {
  for (const [rel, expectedSha] of Object.entries(existingFiles)) {
    if (typeof expectedSha !== 'string' || !SHA256_HEX_RE.test(expectedSha)) {
      errors.push(`Invalid SHA-256 digest in archived/manifest.json for "${rel}"`)
      continue
    }
    const actualSha = actualHashes.get(rel)
    if (!actualSha) {
      errors.push(`Sealed archived note missing on disk: archived/${rel}`)
    } else if (actualSha !== expectedSha) {
      errors.push(
        `Sealed archived note checksum mismatch (tampered): archived/${rel}`,
      )
    }
  }
}

export function verifyAgentNotes(repoRoot, { seal = false } = {}) {
  const errors = []
  const sealedAdded = []

  for (const legacyDir of FORBIDDEN_LEGACY_DIRS) {
    if (existsSync(join(repoRoot, legacyDir))) {
      errors.push(
        `Forbidden legacy decision directory exists: ${legacyDir} (use .agents/notes/ instead)`,
      )
    }
  }

  const notesRoot = join(repoRoot, '.agents', 'notes')
  const { notes, errors: treeErrors } = walkAgentNoteTree(notesRoot)
  errors.push(...treeErrors)

  const notesRootExists = existsSync(notesRoot) && statSync(notesRoot).isDirectory()
  const { archived, errors: archiveErrors } = notesRootExists
    ? walkArchivedNotes(notesRoot)
    : { archived: [], errors: [] }
  errors.push(...archiveErrors)

  for (const note of notes) {
    validateActiveNote(note, errors)
  }

  const actualHashes = new Map()
  for (const item of archived) {
    actualHashes.set(item.rel, validateArchivedNote(item, errors))
  }

  const archivedDir = join(notesRoot, AGENT_NOTE_ARCHIVE)
  const manifestPath = join(archivedDir, 'manifest.json')
  const manifestExists = existsSync(manifestPath)

  let existingFiles = {}
  if (manifestExists) {
    const loaded = loadManifest(manifestPath, errors)
    if (loaded) {
      existingFiles = loaded
      verifyManifestEntries(existingFiles, actualHashes, errors)
    }
  } else if (archived.length > 0 && !seal) {
    errors.push(
      'Missing archived/manifest.json while archived notes exist (run "node scripts/verify-agent-notes.mjs --seal")',
    )
  }

  const pendingSeal = []
  for (const item of archived) {
    if (!Object.prototype.hasOwnProperty.call(existingFiles, item.rel)) {
      if (seal) {
        pendingSeal.push({ rel: item.rel, sha: actualHashes.get(item.rel) })
      } else {
        errors.push(
          `Unsealed archived note: archived/${item.rel} (run "node scripts/verify-agent-notes.mjs --seal" to seal)`,
        )
      }
    }
  }

  if (seal && errors.length === 0) {
    const archivedDirExists = existsSync(archivedDir) && statSync(archivedDir).isDirectory()
    if (pendingSeal.length > 0 || (archivedDirExists && !manifestExists)) {
      const merged = { ...existingFiles }
      for (const entry of pendingSeal) {
        merged[entry.rel] = entry.sha
        sealedAdded.push(entry.rel)
      }
      sealedAdded.sort(compareLex)

      const sortedFiles = {}
      for (const key of Object.keys(merged).sort(compareLex)) {
        sortedFiles[key] = merged[key]
      }
      writeFileSync(
        manifestPath,
        JSON.stringify({ version: 1, files: sortedFiles }, null, 2) + '\n',
        'utf8',
      )
    }
  }

  return {
    ok: errors.length === 0,
    errors,
    sealedAdded,
    activeCount: notes.length,
    archivedCount: archived.length,
  }
}

function main() {
  const args = process.argv.slice(2)
  let seal = false
  for (const arg of args) {
    if (arg === '--seal') {
      seal = true
    } else {
      console.error(`[verify-agent-notes] Unknown argument: ${arg}`)
      process.exit(1)
    }
  }

  const repoRoot = resolve(import.meta.dirname, '..')
  const result = verifyAgentNotes(repoRoot, { seal })

  if (!result.ok) {
    console.error(
      `[verify-agent-notes] FAILED (${result.errors.length} error(s)):\n` +
        result.errors.map((e) => `  - ${e}`).join('\n'),
    )
    process.exit(1)
  }

  const sealNote =
    result.sealedAdded.length > 0
      ? `; sealed ${result.sealedAdded.length}: ${result.sealedAdded.join(', ')}`
      : ''
  console.log(
    `[verify-agent-notes] PASSED (${result.activeCount} active, ${result.archivedCount} archived${sealNote}).`,
  )
}

const isMain =
  Boolean(process.argv[1]) && pathToFileURL(resolve(process.argv[1])).href === import.meta.url
if (isMain) {
  main()
}

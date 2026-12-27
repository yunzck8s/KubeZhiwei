/**
 * Shared structural traversal, date validation, and Markdown fence helpers for
 * `.agents/notes/`.
 */
import { existsSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'

export const AGENT_NOTE_LIFECYCLES = ['proposed', 'implemented', 'rejected']
export const AGENT_NOTE_CLASSES = [
  'feature',
  'bug-fix',
  'simplification',
  'architecture',
  'process',
  'testing',
]
export const AGENT_NOTE_ARCHIVE = 'archived'
export const FORBIDDEN_LEGACY_DIRS = ['docs/adr', 'docs/rfc', 'docs/rfcs']
export const ROOT_ALLOWLIST = new Set(['AGENTS.md', 'CLAUDE.md', '.gitkeep'])

const LIFECYCLE_SET = new Set(AGENT_NOTE_LIFECYCLES)
const CLASS_SET = new Set(AGENT_NOTE_CLASSES)
const NOTE_FILENAME_RE = /^(\d{4}-\d{2}-\d{2})-[a-z0-9][a-z0-9-]*\.md$/
const ARCHIVE_ROOT_ALLOWLIST = new Set(['AGENTS.md', 'manifest.json'])

export function normalizeLf(text) {
  return text.replace(/\r\n/g, '\n')
}

export function countLines(text) {
  const norm = normalizeLf(text)
  if (!norm) return 0
  return norm.endsWith('\n') ? norm.slice(0, -1).split('\n').length : norm.split('\n').length
}

/**
 * Replaces fenced code block lines (``` / ```` / ~~~) with empty lines so
 * 1-based prose line numbers stay aligned while ignoring code examples.
 */
export function stripFencedCodeBlocks(text) {
  const lines = normalizeLf(text).split('\n')
  const out = []
  let activeFence = null

  for (const line of lines) {
    if (activeFence === null) {
      const openMatch = line.match(/^[ \t]*(`{3,}|~{3,})(.*)$/)
      if (openMatch) {
        const fence = openMatch[1]
        const rest = openMatch[2]
        // CommonMark forbids backticks in backtick fence info strings, preventing inline ```foo``` false positives.
        if (!(fence[0] === '`' && rest.includes('`'))) {
          activeFence = { char: fence[0], length: fence.length }
          out.push('')
          continue
        }
      }
      out.push(line)
      continue
    }

    out.push('')
    const closeMatch = line.match(/^[ \t]*(`{3,}|~{3,})[ \t]*$/)
    if (
      closeMatch &&
      closeMatch[1][0] === activeFence.char &&
      closeMatch[1].length >= activeFence.length
    ) {
      activeFence = null
    }
  }
  return out.join('\n')
}

export function isValidCalendarDate(dateStr) {
  if (typeof dateStr !== 'string') return false
  const match = dateStr.match(/^(\d{4})-(\d{2})-(\d{2})$/)
  if (!match) return false
  const year = Number(match[1])
  const month = Number(match[2])
  const day = Number(match[3])
  if (year < 1000 || month < 1 || month > 12 || day < 1 || day > 31) return false
  const dt = new Date(Date.UTC(year, month - 1, day))
  return (
    dt.getUTCFullYear() === year &&
    dt.getUTCMonth() === month - 1 &&
    dt.getUTCDate() === day
  )
}

function readSortedEntries(dirPath) {
  return readdirSync(dirPath, { withFileTypes: true }).sort((a, b) =>
    a.name < b.name ? -1 : a.name > b.name ? 1 : 0,
  )
}

function validateNoteFileEntry(entryName, relDir, errors) {
  if (entryName === 'INDEX.md') {
    errors.push(`Forbidden centralized index file: ${relDir}/INDEX.md`)
    return null
  }
  const match = entryName.match(NOTE_FILENAME_RE)
  if (!match) {
    errors.push(
      `Invalid agent note filename "${relDir}/${entryName}" (expected YYYY-MM-DD-kebab-slug.md)`,
    )
    return null
  }
  const date = match[1]
  if (!isValidCalendarDate(date)) {
    errors.push(`Invalid calendar date "${date}" in filename "${relDir}/${entryName}"`)
    return null
  }
  return date
}

export function walkAgentNoteTree(notesRoot) {
  const notes = []
  const errors = []

  if (!existsSync(notesRoot) || !statSync(notesRoot).isDirectory()) {
    errors.push(`Agent notes root directory does not exist: ${notesRoot}`)
    return { notes, errors }
  }

  for (const topEntry of readSortedEntries(notesRoot)) {
    const name = topEntry.name
    if (!topEntry.isDirectory()) {
      if (name === 'INDEX.md') {
        errors.push('Forbidden centralized index file: INDEX.md')
      } else if (name !== 'README.md' && !ROOT_ALLOWLIST.has(name)) {
        errors.push(`Unexpected file at agent notes root (bad depth !== 3): ${name}`)
      }
      continue
    }

    if (name === AGENT_NOTE_ARCHIVE) continue
    if (!LIFECYCLE_SET.has(name)) {
      errors.push(`Unknown agent note lifecycle folder: ${name}`)
      continue
    }

    const lifecycle = name
    const lifecycleDir = join(notesRoot, lifecycle)
    for (const classEntry of readSortedEntries(lifecycleDir)) {
      if (!classEntry.isDirectory()) {
        if (classEntry.name === 'INDEX.md') {
          errors.push(`Forbidden centralized index file: ${lifecycle}/INDEX.md`)
        } else if (classEntry.name !== '.gitkeep' && !ROOT_ALLOWLIST.has(classEntry.name)) {
          errors.push(
            `Unexpected file at lifecycle root (bad depth !== 3): ${lifecycle}/${classEntry.name}`,
          )
        }
        continue
      }

      const cls = classEntry.name
      if (!CLASS_SET.has(cls)) {
        errors.push(`Unknown agent note class folder: ${lifecycle}/${cls}`)
        continue
      }

      const classDir = join(lifecycleDir, cls)
      for (const noteEntry of readSortedEntries(classDir)) {
        if (noteEntry.isDirectory()) {
          errors.push(
            `Unexpected nested directory in active notes (bad depth !== 3): ${lifecycle}/${cls}/${noteEntry.name}`,
          )
          continue
        }
        const date = validateNoteFileEntry(noteEntry.name, `${lifecycle}/${cls}`, errors)
        if (date) {
          notes.push({
            lifecycle,
            cls,
            rel: `${lifecycle}/${cls}/${noteEntry.name}`,
            date,
            absPath: join(classDir, noteEntry.name),
          })
        }
      }
    }
  }

  return { notes, errors }
}

export function walkArchivedNotes(notesRoot) {
  const archived = []
  const errors = []

  if (!existsSync(notesRoot) || !statSync(notesRoot).isDirectory()) {
    errors.push(`Agent notes root directory does not exist: ${notesRoot}`)
    return { archived, errors }
  }

  const archivedRoot = join(notesRoot, AGENT_NOTE_ARCHIVE)
  if (!existsSync(archivedRoot)) {
    return { archived, errors }
  }
  if (!statSync(archivedRoot).isDirectory()) {
    errors.push(`Expected directory at archived root: ${AGENT_NOTE_ARCHIVE}`)
    return { archived, errors }
  }

  for (const classEntry of readSortedEntries(archivedRoot)) {
    if (!classEntry.isDirectory()) {
      if (classEntry.name === 'INDEX.md') {
        errors.push('Forbidden centralized index file: archived/INDEX.md')
      } else if (!ARCHIVE_ROOT_ALLOWLIST.has(classEntry.name)) {
        errors.push(
          `Unexpected file directly inside archived/ (bad depth !== 2): archived/${classEntry.name}`,
        )
      }
      continue
    }

    const cls = classEntry.name
    if (!CLASS_SET.has(cls)) {
      errors.push(`Unknown archived note class folder: archived/${cls}`)
      continue
    }

    const classDir = join(archivedRoot, cls)
    for (const noteEntry of readSortedEntries(classDir)) {
      if (noteEntry.isDirectory()) {
        errors.push(
          `Unexpected nested directory inside archived/ (bad depth !== 2): archived/${cls}/${noteEntry.name}`,
        )
        continue
      }
      const date = validateNoteFileEntry(noteEntry.name, `archived/${cls}`, errors)
      if (date) {
        archived.push({
          cls,
          rel: `${cls}/${noteEntry.name}`,
          date,
          absPath: join(classDir, noteEntry.name),
        })
      }
    }
  }

  return { archived, errors }
}

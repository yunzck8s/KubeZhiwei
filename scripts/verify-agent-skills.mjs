#!/usr/bin/env node
/**
 * Validates canonical `.agents/skills/<name>/SKILL.md` definitions and keeps
 * thin `.claude/skills/<name>/SKILL.md` stubs synchronized (or verifies parity).
 */
import {
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs'
import { join, resolve } from 'node:path'
import { pathToFileURL } from 'node:url'
import { normalizeLf } from './agent-note-tree.mjs'

const ALLOWED_SKILLS_ROOT_FILES = new Set(['.gitignore', '.gitkeep'])
const BLOCK_HEADER_RE = /^([>|])(?:([1-9])([+-]?)|([+-]?)([1-9]?))(?:[ \t]+#.*)?$/
const PLAIN_UNSAFE_START_RE = /^[-?:,\[\]{}#&*!|>'"%@`]/
const YAML_KEYWORD_RE = /^(?:true|false|null|~|yes|no|on|off)$/i

function decodeDoubleQuotedYaml(raw) {
  let out = ''
  let i = 1
  while (i < raw.length) {
    const ch = raw[i]
    if (ch === '"') {
      const rest = raw.slice(i + 1).trim()
      if (rest !== '' && !rest.startsWith('#')) return null
      return out
    }
    if (ch !== '\\') {
      out += ch
      i++
      continue
    }
    i++
    if (i >= raw.length) return null
    const esc = raw[i]
    i++
    switch (esc) {
      case '\\':
        out += '\\'
        break
      case '"':
        out += '"'
        break
      case '/':
        out += '/'
        break
      case 'n':
        out += '\n'
        break
      case 'r':
        out += '\r'
        break
      case 't':
        out += '\t'
        break
      case 'b':
        out += '\b'
        break
      case 'f':
        out += '\f'
        break
      case '0':
        out += '\0'
        break
      case 'a':
        out += '\x07'
        break
      case 'v':
        out += '\v'
        break
      case 'e':
        out += '\x1b'
        break
      case ' ':
        out += ' '
        break
      case 'x': {
        const hex = raw.slice(i, i + 2)
        if (!/^[0-9a-fA-F]{2}$/.test(hex)) return null
        out += String.fromCharCode(Number.parseInt(hex, 16))
        i += 2
        break
      }
      case 'u': {
        const hex = raw.slice(i, i + 4)
        if (!/^[0-9a-fA-F]{4}$/.test(hex)) return null
        out += String.fromCharCode(Number.parseInt(hex, 16))
        i += 4
        break
      }
      case 'U': {
        const hex = raw.slice(i, i + 8)
        if (!/^[0-9a-fA-F]{8}$/.test(hex)) return null
        const cp = Number.parseInt(hex, 16)
        if (cp > 0x10ffff) return null
        out += String.fromCodePoint(cp)
        i += 8
        break
      }
      default:
        return null
    }
  }
  return null
}

function decodeSingleQuotedYaml(raw) {
  let out = ''
  let i = 1
  while (i < raw.length) {
    const ch = raw[i]
    if (ch === "'") {
      if (raw[i + 1] === "'") {
        out += "'"
        i += 2
        continue
      }
      const rest = raw.slice(i + 1).trim()
      if (rest !== '' && !rest.startsWith('#')) return null
      return out
    }
    out += ch
    i++
  }
  return null
}

function foldBlockLines(bodyLines) {
  const parts = []
  let pendingEmpty = 0
  let prevNonEmpty = null

  for (const line of bodyLines) {
    if (line === '') {
      pendingEmpty++
      continue
    }
    const curIndented = /^[ \t]/.test(line)
    if (prevNonEmpty !== null) {
      if (pendingEmpty > 0) {
        parts.push('\n'.repeat(pendingEmpty))
      } else if (curIndented || /^[ \t]/.test(prevNonEmpty)) {
        parts.push('\n')
      } else {
        parts.push(' ')
      }
    }
    parts.push(line)
    prevNonEmpty = line
    pendingEmpty = 0
  }
  return parts.join('')
}

function parseBlockScalar(fmLines, startIdx, headerMatch) {
  const style = headerMatch[1]
  const explicitIndent = headerMatch[2] || headerMatch[5] || ''
  const chomp = headerMatch[3] || headerMatch[4] || ''

  let blockIndent = explicitIndent ? Number(explicitIndent) : 0
  const rawBlockLines = []
  let idx = startIdx

  while (idx < fmLines.length) {
    const line = fmLines[idx]
    const isBlank = /^[ \t]*$/.test(line)
    if (!isBlank) {
      const leadSpaces = line.match(/^( *)/)?.[1].length ?? 0
      if (leadSpaces === 0) break
      if (blockIndent === 0) {
        blockIndent = leadSpaces
      } else if (leadSpaces < blockIndent) {
        break
      }
    }
    rawBlockLines.push(line)
    idx++
  }

  let trailingCount = 0
  while (rawBlockLines.length > 0 && /^[ \t]*$/.test(rawBlockLines[rawBlockLines.length - 1])) {
    rawBlockLines.pop()
    trailingCount++
  }

  if (rawBlockLines.length === 0) {
    const value = chomp === '+' && trailingCount > 0 ? '\n'.repeat(trailingCount) : ''
    return { value, nextIdx: idx }
  }

  const stripped = rawBlockLines.map((line) => {
    if (/^[ \t]*$/.test(line)) return ''
    return line.slice(blockIndent)
  })

  const body = style === '|' ? stripped.join('\n') : foldBlockLines(stripped)
  let value = body
  if (chomp === '') {
    value = `${body}\n`
  } else if (chomp === '+') {
    value = `${body}${'\n'.repeat(1 + trailingCount)}`
  }

  return { value, nextIdx: idx }
}

/**
 * Parses YAML frontmatter from a SKILL.md string.
 * Supports plain single-line scalars, single/double-quoted YAML strings,
 * and folded/literal block scalars (`>`, `>-`, `|`, `|-`).
 */
export function parseSkillFrontmatter(text) {
  if (typeof text !== 'string') return null
  const norm = normalizeLf(text.replace(/^\uFEFF/, ''))
  const lines = norm.split('\n')
  if (!/^---[ \t]*$/.test(lines[0] ?? '')) return null

  let endIdx = -1
  for (let i = 1; i < lines.length; i++) {
    if (/^(?:---|\.\.\.)[ \t]*$/.test(lines[i])) {
      endIdx = i
      break
    }
  }
  if (endIdx === -1) return null

  const fmLines = lines.slice(1, endIdx)
  const fields = {}

  for (let i = 0; i < fmLines.length; i++) {
    const line = fmLines[i]
    if (/^[ \t]*$/.test(line) || /^[ \t]*#/.test(line)) continue

    const keyMatch = line.match(/^([A-Za-z0-9_-]+):[ \t]*(.*)$/)
    if (!keyMatch) return null

    const key = keyMatch[1]
    const rawVal = keyMatch[2]
    const blockMatch = rawVal.match(BLOCK_HEADER_RE)

    if (blockMatch) {
      const parsed = parseBlockScalar(fmLines, i + 1, blockMatch)
      fields[key] = parsed.value
      i = parsed.nextIdx - 1
      continue
    }

    if (rawVal.startsWith('"')) {
      const decoded = decodeDoubleQuotedYaml(rawVal)
      if (decoded === null) return null
      fields[key] = decoded
      continue
    }

    if (rawVal.startsWith("'")) {
      const decoded = decodeSingleQuotedYaml(rawVal)
      if (decoded === null) return null
      fields[key] = decoded
      continue
    }

    fields[key] = rawVal.replace(/[ \t]+#.*$/, '').replace(/[ \t]+$/, '')
  }

  return fields
}

function formatYamlScalar(value) {
  if (
    value.length > 0 &&
    value === value.trim() &&
    !/[\x00-\x1f\x7f\r\n]/.test(value) &&
    !PLAIN_UNSAFE_START_RE.test(value) &&
    !/:(?:\s|$)/.test(value) &&
    !/\s#/.test(value) &&
    !YAML_KEYWORD_RE.test(value)
  ) {
    return value
  }
  return JSON.stringify(value)
}

export function renderClaudeStub(name, description, { disableModelInvocation = false } = {}) {
  const lines = [
    '---',
    `name: ${formatYamlScalar(name)}`,
    `description: ${formatYamlScalar(description)}`,
  ]
  if (disableModelInvocation) {
    lines.push('disable-model-invocation: true')
  }
  lines.push(
    '---',
    '',
    '<!-- AUTO-GENERATED by scripts/verify-agent-skills.mjs --sync. Do not edit directly. -->',
    `Read and follow [\`.agents/skills/${name}/SKILL.md\`](../../../.agents/skills/${name}/SKILL.md).`,
    '',
  )
  return lines.join('\n')
}

function readSortedEntries(dirPath) {
  return readdirSync(dirPath, { withFileTypes: true }).sort((a, b) =>
    a.name < b.name ? -1 : a.name > b.name ? 1 : 0,
  )
}

function collectValidSkills(agentsSkillsDir, errors) {
  const skills = []
  if (!existsSync(agentsSkillsDir) || !statSync(agentsSkillsDir).isDirectory()) {
    errors.push(`Missing canonical skills directory: ${agentsSkillsDir}`)
    return skills
  }

  for (const entry of readSortedEntries(agentsSkillsDir)) {
    if (!entry.isDirectory()) {
      if (!ALLOWED_SKILLS_ROOT_FILES.has(entry.name)) {
        errors.push(`Unexpected stray entry under .agents/skills/: ${entry.name}`)
      }
      continue
    }

    const dirName = entry.name
    const skillMdPath = join(agentsSkillsDir, dirName, 'SKILL.md')
    if (!existsSync(skillMdPath) || !statSync(skillMdPath).isFile()) {
      errors.push(`Missing SKILL.md in .agents/skills/${dirName}/`)
      continue
    }

    const fm = parseSkillFrontmatter(readFileSync(skillMdPath, 'utf8'))
    if (!fm) {
      errors.push(`Invalid or missing YAML frontmatter in .agents/skills/${dirName}/SKILL.md`)
      continue
    }
    if (fm.name !== dirName) {
      errors.push(
        `Skill name mismatch in .agents/skills/${dirName}/SKILL.md: expected "${dirName}", got "${fm.name ?? ''}"`,
      )
      continue
    }
    if (typeof fm.description !== 'string' || fm.description.trim().length === 0) {
      errors.push(`Empty or missing description in .agents/skills/${dirName}/SKILL.md`)
      continue
    }

    const disableRaw = typeof fm['disable-model-invocation'] === 'string'
      ? fm['disable-model-invocation'].trim().toLowerCase()
      : ''
    const disableModelInvocation = disableRaw === 'true'
    skills.push({ name: dirName, description: fm.description, disableModelInvocation })
  }

  return skills
}

function syncClaudeStubs(claudeSkillsDir, skills) {
  const synced = []
  const removed = []
  const validNames = new Set(skills.map((s) => s.name))

  try {
    const st = lstatSync(claudeSkillsDir)
    if (!st.isDirectory()) {
      rmSync(claudeSkillsDir, { recursive: true, force: true })
      removed.push('.claude/skills')
    }
  } catch (err) {
    if (err?.code !== 'ENOENT') throw err
  }

  mkdirSync(claudeSkillsDir, { recursive: true })

  for (const entry of readSortedEntries(claudeSkillsDir)) {
    if (!validNames.has(entry.name) || !entry.isDirectory()) {
      rmSync(join(claudeSkillsDir, entry.name), { recursive: true, force: true })
      removed.push(entry.name)
    }
  }

  for (const skill of skills) {
    const skillDir = join(claudeSkillsDir, skill.name)
    mkdirSync(skillDir, { recursive: true })
    for (const sub of readSortedEntries(skillDir)) {
      if (sub.name !== 'SKILL.md' || !sub.isFile()) {
        rmSync(join(skillDir, sub.name), { recursive: true, force: true })
        removed.push(`${skill.name}/${sub.name}`)
      }
    }
    const stubPath = join(skillDir, 'SKILL.md')
    const expected = renderClaudeStub(skill.name, skill.description, {
      disableModelInvocation: skill.disableModelInvocation,
    })
    const current = existsSync(stubPath) ? normalizeLf(readFileSync(stubPath, 'utf8')) : null
    if (current !== expected) {
      writeFileSync(stubPath, expected, 'utf8')
      synced.push(skill.name)
    }
  }

  return { synced, removed }
}

function verifyClaudeStubs(claudeSkillsDir, skills, errors) {
  try {
    if (!lstatSync(claudeSkillsDir).isDirectory()) {
      errors.push(
        '.claude/skills must be a real directory, not a file or symlink (run "node scripts/verify-agent-skills.mjs --sync")',
      )
      return
    }
  } catch (err) {
    if (err?.code === 'ENOENT') {
      errors.push(
        'Missing .claude/skills directory (run "node scripts/verify-agent-skills.mjs --sync")',
      )
      return
    }
    throw err
  }

  const validNames = new Set(skills.map((s) => s.name))
  for (const entry of readSortedEntries(claudeSkillsDir)) {
    if (!validNames.has(entry.name)) {
      errors.push(
        `Orphan entry in .claude/skills/: ${entry.name} (run "node scripts/verify-agent-skills.mjs --sync")`,
      )
    } else if (!entry.isDirectory()) {
      errors.push(`Expected directory at .claude/skills/${entry.name}`)
    }
  }

  for (const skill of skills) {
    const skillDir = join(claudeSkillsDir, skill.name)
    if (!existsSync(skillDir) || !statSync(skillDir).isDirectory()) {
      errors.push(
        `Missing Claude skill stub directory: .claude/skills/${skill.name}/ (run "--sync")`,
      )
      continue
    }

    for (const sub of readSortedEntries(skillDir)) {
      if (sub.name !== 'SKILL.md' || !sub.isFile()) {
        errors.push(`Unexpected extra entry inside .claude/skills/${skill.name}/: ${sub.name}`)
      }
    }

    const stubPath = join(skillDir, 'SKILL.md')
    if (!existsSync(stubPath) || !statSync(stubPath).isFile()) {
      errors.push(`Missing Claude skill stub: .claude/skills/${skill.name}/SKILL.md (run "--sync")`)
      continue
    }

    const actual = normalizeLf(readFileSync(stubPath, 'utf8'))
    const expected = renderClaudeStub(skill.name, skill.description, {
      disableModelInvocation: skill.disableModelInvocation,
    })
    if (actual !== expected) {
      errors.push(
        `Out-of-sync Claude skill stub: .claude/skills/${skill.name}/SKILL.md (run "node scripts/verify-agent-skills.mjs --sync")`,
      )
    }
  }
}

export function verifyAgentSkills(repoRoot, { sync = false } = {}) {
  const errors = []
  const agentsSkillsDir = join(repoRoot, '.agents', 'skills')
  const claudeSkillsDir = join(repoRoot, '.claude', 'skills')

  const skills = collectValidSkills(agentsSkillsDir, errors)
  if (errors.length > 0) {
    return {
      ok: false,
      errors,
      skills: skills.map((s) => s.name),
      synced: [],
      removed: [],
    }
  }

  if (sync) {
    const { synced, removed } = syncClaudeStubs(claudeSkillsDir, skills)
    return {
      ok: true,
      errors: [],
      skills: skills.map((s) => s.name),
      synced,
      removed,
    }
  }

  verifyClaudeStubs(claudeSkillsDir, skills, errors)
  return {
    ok: errors.length === 0,
    errors,
    skills: skills.map((s) => s.name),
    synced: [],
    removed: [],
  }
}

function main() {
  const args = process.argv.slice(2)
  let sync = false
  for (const arg of args) {
    if (arg === '--sync') {
      sync = true
    } else {
      console.error(`[verify-agent-skills] Unknown argument: ${arg}`)
      process.exit(1)
    }
  }

  const repoRoot = resolve(import.meta.dirname, '..')
  const result = verifyAgentSkills(repoRoot, { sync })

  if (!result.ok) {
    console.error(
      `[verify-agent-skills] FAILED (${result.errors.length} error(s)):\n` +
        result.errors.map((e) => `  - ${e}`).join('\n'),
    )
    process.exit(1)
  }

  const syncInfo = sync
    ? `; synced ${result.synced.length}, removed ${result.removed.length}`
    : ''
  console.log(`[verify-agent-skills] PASSED (${result.skills.length} skill(s)${syncInfo}).`)
}

const isMain =
  Boolean(process.argv[1]) && pathToFileURL(resolve(process.argv[1])).href === import.meta.url
if (isMain) {
  main()
}

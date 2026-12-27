import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'

import {
  isValidCalendarDate,
  walkAgentNoteTree,
  walkArchivedNotes,
} from '../agent-note-tree.mjs'
import { verifyAgentNotes } from '../verify-agent-notes.mjs'

function makeTempRepo() {
  return mkdtempSync(join(tmpdir(), 'kubea-notes-test-'))
}

function writeRel(root, relPath, content) {
  const abs = join(root, relPath)
  mkdirSync(dirname(abs), { recursive: true })
  writeFileSync(abs, content, 'utf8')
  return abs
}

function validProposedNote() {
  return [
    '# Agent Note: 测试提案',
    '',
    'Status: proposed',
    '',
    '## 问题背景',
    '背景说明。',
    '',
    '## 方案提案',
    '提案内容。',
    '',
    '## 备选方案',
    '备选对比。',
    '',
    '## 验收标准',
    '验收条目。',
    '',
    '## 风险与代价',
    '风险评估。',
    '',
  ].join('\n')
}

function validImplementedNote() {
  return [
    '# Agent Note: 测试决策',
    '',
    'Status: implemented',
    '',
    '## 问题背景',
    '背景说明。',
    '',
    '## 最终决策',
    '现行架构边界。',
    '',
    '## 备选方案',
    '已淘汰方案与理由。',
    '',
    '## 影响与后果',
    '长期影响。',
    '',
  ].join('\n')
}

function validRejectedNote() {
  return [
    '# Agent Note: 否定方案',
    '',
    'Status: rejected — 不符合离线环境约束',
    '',
    '## 问题背景',
    '背景说明。',
    '',
    '## 方案提案',
    '原提案内容。',
    '',
    '## 备选方案',
    '替代方向。',
    '',
  ].join('\n')
}

function validArchivedNote(archivedDate = '2026-11-20') {
  return [
    '# Agent Note: 已归档决策',
    '',
    'Status: implemented',
    `Archived: ${archivedDate}`,
    '',
    '## 问题背景',
    '背景说明。',
    '',
    '## 最终决策',
    '历史决策快照。',
    '',
  ].join('\n')
}

describe('agent-note-tree', () => {
  it('validates calendar dates including leap years and month boundaries', () => {
    assert.equal(isValidCalendarDate('2026-11-20'), true)
    assert.equal(isValidCalendarDate('2024-02-29'), true)
    assert.equal(isValidCalendarDate('2026-02-29'), false)
    assert.equal(isValidCalendarDate('2026-13-01'), false)
    assert.equal(isValidCalendarDate('2026-04-31'), false)
    assert.equal(isValidCalendarDate('2026-00-10'), false)
    assert.equal(isValidCalendarDate('26-01-01'), false)
    assert.equal(isValidCalendarDate('not-a-date'), false)
  })

  it('handles missing notesRoot gracefully with an error entry', () => {
    const root = makeTempRepo()
    try {
      const missing = join(root, '.agents', 'notes')
      const active = walkAgentNoteTree(missing)
      assert.equal(active.notes.length, 0)
      assert.equal(active.errors.length, 1)

      const archived = walkArchivedNotes(missing)
      assert.equal(archived.archived.length, 0)
      assert.equal(archived.errors.length, 1)
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('rejects INDEX.md, unknown folders, bad depth, bad filenames, and bad dates', () => {
    const root = makeTempRepo()
    try {
      const notesRoot = join(root, '.agents', 'notes')
      writeRel(notesRoot, 'README.md', '# Notes\n')
      writeRel(notesRoot, 'AGENTS.md', '# Agents\n')
      writeRel(notesRoot, 'INDEX.md', '# Bad\n')
      writeRel(notesRoot, 'stray.md', '# Bad depth 1\n')
      writeRel(notesRoot, 'proposed/.gitkeep', '')
      writeRel(notesRoot, 'implemented/AGENTS.md', '# Implemented\n')
      writeRel(notesRoot, 'implemented/stray-at-lifecycle.md', '# Bad depth 2\n')
      writeRel(notesRoot, 'drafts/feature/2026-11-20-x.md', '# Bad lifecycle\n')
      writeRel(notesRoot, 'proposed/refactor/2026-11-20-x.md', '# Bad class refactor\n')
      writeRel(notesRoot, 'proposed/feature/nested/2026-11-20-x.md', '# Bad depth 4\n')
      writeRel(notesRoot, 'proposed/feature/BadSlug.md', '# Bad filename\n')
      writeRel(notesRoot, 'proposed/feature/2026-02-29-bad-date.md', '# Bad calendar date\n')
      writeRel(notesRoot, 'proposed/feature/2026-11-20-valid-slug.md', validProposedNote())

      writeRel(notesRoot, 'archived/AGENTS.md', '# Archived\n')
      writeRel(notesRoot, 'archived/manifest.json', '{"version":1,"files":{}}\n')
      writeRel(notesRoot, 'archived/stray.md', '# Bad archive depth 1\n')
      writeRel(notesRoot, 'archived/unknown/2026-11-20-a.md', '# Bad archive class\n')
      writeRel(notesRoot, 'archived/process/sub/2026-11-20-a.md', '# Bad archive depth 3\n')
      writeRel(notesRoot, 'archived/process/bad.md', '# Bad archive filename\n')
      writeRel(notesRoot, 'archived/process/2026-11-20-good.md', validArchivedNote())

      const active = walkAgentNoteTree(notesRoot)
      assert.equal(active.notes.length, 1)
      assert.equal(active.notes[0].rel, 'proposed/feature/2026-11-20-valid-slug.md')
      assert.ok(active.errors.some((e) => e.includes('INDEX.md')))
      assert.ok(active.errors.some((e) => e.includes('stray.md')))
      assert.ok(active.errors.some((e) => e.includes('stray-at-lifecycle.md')))
      assert.ok(active.errors.some((e) => e.includes('drafts')))
      assert.ok(active.errors.some((e) => e.includes('proposed/refactor')))
      assert.ok(active.errors.some((e) => e.includes('nested')))
      assert.ok(active.errors.some((e) => e.includes('BadSlug.md')))
      assert.ok(active.errors.some((e) => e.includes('2026-02-29')))

      const arch = walkArchivedNotes(notesRoot)
      assert.equal(arch.archived.length, 1)
      assert.equal(arch.archived[0].rel, 'process/2026-11-20-good.md')
      assert.ok(arch.errors.some((e) => e.includes('archived/stray.md')))
      assert.ok(arch.errors.some((e) => e.includes('archived/unknown')))
      assert.ok(arch.errors.some((e) => e.includes('archived/process/sub')))
      assert.ok(arch.errors.some((e) => e.includes('bad.md')))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })
})

describe('verifyAgentNotes', () => {
  it('passes for valid proposed, implemented (incl. CRLF and fenced examples), and rejected notes', () => {
    const root = makeTempRepo()
    try {
      const implementedWithFences = [
        validImplementedNote(),
        '````markdown',
        '```markdown',
        'Status: proposed',
        '## 方案提案',
        '```',
        '````',
        '',
      ].join('\n')

      writeRel(
        root,
        '.agents/notes/proposed/feature/2026-11-20-prop.md',
        validProposedNote().replace(/\n/g, '\r\n'),
      )
      writeRel(
        root,
        '.agents/notes/implemented/architecture/2026-11-20-impl.md',
        implementedWithFences,
      )
      writeRel(
        root,
        '.agents/notes/rejected/process/2026-11-20-rej.md',
        validRejectedNote(),
      )
      writeRel(root, '.agents/notes/archived/manifest.json', '{"version":1,"files":{}}\n')

      const res = verifyAgentNotes(root)
      assert.equal(res.ok, true, res.errors.join('\n'))
      assert.equal(res.activeCount, 3)
      assert.equal(res.archivedCount, 0)
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('rejects legacy ADR/RFC directories and invalid note headers/headings', () => {
    const root = makeTempRepo()
    try {
      mkdirSync(join(root, 'docs', 'adr'), { recursive: true })
      writeRel(
        root,
        '.agents/notes/implemented/architecture/2026-11-20-bad.md',
        [
          '# Wrong Prefix: Foo',
          'not blank',
          'Status: proposed',
          'not blank 4',
          'Status: implemented',
          '## 最终决策',
          '## 问题背景',
          '## 方案提案',
          '## 备选方案',
          '## 影响与后果',
          '',
        ].join('\n'),
      )
      writeRel(
        root,
        '.agents/notes/rejected/process/2026-11-20-bad-rej.md',
        [
          '# Agent Note: Bad Rejected',
          '',
          'Status: rejected - ascii hyphen instead of em dash',
          '',
          '## 问题背景',
          'x',
          '## 方案提案',
          'x',
          '',
        ].join('\n'),
      )

      const res = verifyAgentNotes(root)
      assert.equal(res.ok, false)
      assert.ok(res.errors.some((e) => e.includes('docs/adr')))
      assert.ok(res.errors.some((e) => e.includes('line 1')))
      assert.ok(res.errors.some((e) => e.includes('line 2')))
      assert.ok(res.errors.some((e) => e.includes('implemented Status header')))
      assert.ok(res.errors.some((e) => e.includes('line 4')))
      assert.ok(res.errors.some((e) => e.includes('duplicate Status:')))
      assert.ok(res.errors.some((e) => e.includes('first H2 heading must be "## 问题背景"')))
      assert.ok(res.errors.some((e) => e.includes('banned H2 heading')))
      assert.ok(res.errors.some((e) => e.includes('rejected Status header')))
      assert.ok(res.errors.some((e) => e.includes('missing required H2 heading "## 备选方案"')))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('rejects missing rejected reason and accepts a 1-char rejected reason', () => {
    const root = makeTempRepo()
    try {
      const mkRej = (statusLine) =>
        [
          '# Agent Note: 拒绝原因校验',
          '',
          statusLine,
          '',
          '## 问题背景',
          'x',
          '## 方案提案',
          'x',
          '## 备选方案',
          'x',
          '',
        ].join('\n')

      writeRel(root, '.agents/notes/rejected/process/2026-11-20-no-dash.md', mkRej('Status: rejected'))
      writeRel(
        root,
        '.agents/notes/rejected/process/2026-11-20-empty-reason.md',
        mkRej('Status: rejected — '),
      )
      const failRes = verifyAgentNotes(root)
      assert.equal(failRes.ok, false)
      assert.equal(
        failRes.errors.filter((e) => e.includes('rejected Status header')).length,
        2,
      )

      rmSync(join(root, '.agents/notes/rejected/process/2026-11-20-no-dash.md'))
      rmSync(join(root, '.agents/notes/rejected/process/2026-11-20-empty-reason.md'))
      writeRel(root, '.agents/notes/rejected/process/2026-11-20-short-reason.md', mkRej('Status: rejected — 否'))
      const okRes = verifyAgentNotes(root)
      assert.equal(okRes.ok, true, okRes.errors.join('\n'))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('enforces archived note headers, SHA-256 LF seals, and refuses sealing tampered manifests', () => {
    const root = makeTempRepo()
    try {
      const noteB = validArchivedNote('2026-11-20')
      const noteA = validArchivedNote('2026-11-21')
      writeRel(root, '.agents/notes/archived/manifest.json', '{"version":1,"files":{}}\n')
      writeRel(
        root,
        '.agents/notes/archived/process/2026-11-20-zeta.md',
        noteB.replace(/\n/g, '\r\n'),
      )
      writeRel(root, '.agents/notes/archived/architecture/2026-11-19-alpha.md', noteA)

      // Unsealed note must fail normal verification and tell user to run --seal
      const unsealed = verifyAgentNotes(root)
      assert.equal(unsealed.ok, false)
      assert.ok(unsealed.errors.some((e) => e.includes('--seal')))

      // --seal appends hashes sorted lexicographically and normalizes CRLF -> LF
      const sealed = verifyAgentNotes(root, { seal: true })
      assert.equal(sealed.ok, true, sealed.errors.join('\n'))
      assert.deepEqual(sealed.sealedAdded, [
        'architecture/2026-11-19-alpha.md',
        'process/2026-11-20-zeta.md',
      ])

      const manifestRaw = readFileSync(
        join(root, '.agents', 'notes', 'archived', 'manifest.json'),
        'utf8',
      )
      assert.equal(manifestRaw.includes('\r\n'), false)
      assert.equal(manifestRaw.endsWith('\n'), true)
      const manifest = JSON.parse(manifestRaw)
      assert.deepEqual(Object.keys(manifest.files), [
        'architecture/2026-11-19-alpha.md',
        'process/2026-11-20-zeta.md',
      ])
      const expectedZetaSha = createHash('sha256').update(noteB, 'utf8').digest('hex')
      assert.equal(manifest.files['process/2026-11-20-zeta.md'], expectedZetaSha)

      // Normal verification passes even when disk file uses CRLF (normalized before hashing)
      const okAfterSeal = verifyAgentNotes(root)
      assert.equal(okAfterSeal.ok, true, okAfterSeal.errors.join('\n'))

      // Tampering a sealed archived note fails normal verification AND causes --seal to refuse
      writeRel(
        root,
        '.agents/notes/archived/process/2026-11-20-zeta.md',
        `${noteB}\nTampered line.\n`,
      )
      writeRel(root, '.agents/notes/archived/feature/2026-11-20-new.md', validArchivedNote())

      const tamperedNormal = verifyAgentNotes(root)
      assert.equal(tamperedNormal.ok, false)
      assert.ok(tamperedNormal.errors.some((e) => e.includes('checksum mismatch')))

      const tamperedSeal = verifyAgentNotes(root, { seal: true })
      assert.equal(tamperedSeal.ok, false)
      assert.equal(tamperedSeal.sealedAdded.length, 0)
      const manifestAfterRefusal = JSON.parse(
        readFileSync(join(root, '.agents', 'notes', 'archived', 'manifest.json'), 'utf8'),
      )
      assert.equal(manifestAfterRefusal.files['feature/2026-11-20-new.md'], undefined)
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('rejects archived note when Archived date is invalid or earlier than filename date', () => {
    const root = makeTempRepo()
    try {
      writeRel(root, '.agents/notes/archived/manifest.json', '{"version":1,"files":{}}\n')
      writeRel(
        root,
        '.agents/notes/archived/process/2026-11-20-early.md',
        validArchivedNote('2026-11-19'),
      )
      const res = verifyAgentNotes(root, { seal: true })
      assert.equal(res.ok, false)
      assert.ok(res.errors.some((e) => e.includes('precedes filename date')))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('fails normal verification and refuses --seal when a sealed archived file is deleted on disk', () => {
    const root = makeTempRepo()
    try {
      writeRel(root, '.agents/notes/archived/manifest.json', '{"version":1,"files":{}}\n')
      const sealedPath = writeRel(
        root,
        '.agents/notes/archived/process/2026-11-20-sealed.md',
        validArchivedNote('2026-11-20'),
      )
      const initialSeal = verifyAgentNotes(root, { seal: true })
      assert.equal(initialSeal.ok, true, initialSeal.errors.join('\n'))

      rmSync(sealedPath)
      writeRel(
        root,
        '.agents/notes/archived/process/2026-11-20-second.md',
        validArchivedNote('2026-11-20'),
      )

      const normalAfterDelete = verifyAgentNotes(root)
      assert.equal(normalAfterDelete.ok, false)
      assert.ok(normalAfterDelete.errors.some((e) => e.includes('Sealed archived note missing on disk')))

      const sealAfterDelete = verifyAgentNotes(root, { seal: true })
      assert.equal(sealAfterDelete.ok, false)
      assert.equal(sealAfterDelete.sealedAdded.length, 0)
      const manifest = JSON.parse(
        readFileSync(join(root, '.agents', 'notes', 'archived', 'manifest.json'), 'utf8'),
      )
      assert.equal(manifest.files['process/2026-11-20-second.md'], undefined)
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })
})

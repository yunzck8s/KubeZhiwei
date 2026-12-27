import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'

import {
  parseSkillFrontmatter,
  renderClaudeStub,
  verifyAgentSkills,
} from '../verify-agent-skills.mjs'

function makeTempRepo() {
  return mkdtempSync(join(tmpdir(), 'kubea-skills-test-'))
}

function writeRel(root, relPath, content) {
  const abs = join(root, relPath)
  mkdirSync(dirname(abs), { recursive: true })
  writeFileSync(abs, content, 'utf8')
  return abs
}

describe('parseSkillFrontmatter & renderClaudeStub', () => {
  it('parses plain, single-quoted, double-quoted, and folded/literal block scalars', () => {
    const plain = parseSkillFrontmatter("---\nname: deploy\ndescription: Deploy kubea's app\n---\n# Body\n")
    assert.deepEqual(plain, { name: 'deploy', description: "Deploy kubea's app" })

    const quoted = parseSkillFrontmatter(
      [
        '---',
        'name: "quoted-skill"',
        'description: "Contains: colons # and \\"quotes\\"\\nsecond line" # trailing comment',
        "alias: 'don''t break'",
        '---',
      ].join('\n'),
    )
    assert.deepEqual(quoted, {
      name: 'quoted-skill',
      description: 'Contains: colons # and "quotes"\nsecond line',
      alias: "don't break",
    })

    const foldedClip = parseSkillFrontmatter(
      ['---', 'name: folded', 'description: >', '  Line one', '  line two', '---'].join('\n'),
    )
    assert.equal(foldedClip?.description, 'Line one line two\n')

    const foldedStrip = parseSkillFrontmatter(
      ['---', 'name: folded-strip', 'description: >-', '  Para 1', '', '  Para 2', '---'].join('\n'),
    )
    assert.equal(foldedStrip?.description, 'Para 1\nPara 2')

    const literalClip = parseSkillFrontmatter(
      ['---', 'name: lit', 'description: |', '  A', '  B', '---'].join('\n'),
    )
    assert.equal(literalClip?.description, 'A\nB\n')

    const literalStrip = parseSkillFrontmatter(
      ['---', 'name: lit-strip', 'description: |-', '  A', '  B', '---'].join('\n'),
    )
    assert.equal(literalStrip?.description, 'A\nB')
  })

  it('returns null on missing or malformed frontmatter', () => {
    assert.equal(parseSkillFrontmatter('# No frontmatter'), null)
    assert.equal(parseSkillFrontmatter('---\nname: unclosed\n'), null)
    assert.equal(parseSkillFrontmatter('---\nname: "unterminated\n---\n'), null)
    assert.equal(parseSkillFrontmatter('---\nnot valid yaml line\n---\n'), null)
  })

  it('round-trips renderClaudeStub descriptions through parseSkillFrontmatter', () => {
    const samples = [
      'Simple one line description',
      "Includes kubea's apostrophe and /paths",
      'Use when: debugging #6 or "quoted" flags',
      'Multiline folded description\nwith newline',
    ]
    for (const desc of samples) {
      const stub = renderClaudeStub('sample-skill', desc)
      assert.equal(stub.includes('\r\n'), false)
      assert.equal(stub.endsWith('\n'), true)
      assert.ok(
        stub.includes(
          'Read and follow [`.agents/skills/sample-skill/SKILL.md`](../../../.agents/skills/sample-skill/SKILL.md).',
        ),
      )
      const parsed = parseSkillFrontmatter(stub)
      assert.equal(parsed?.name, 'sample-skill')
      assert.equal(parsed?.description, desc)
    }

    const userOnlyStub = renderClaudeStub('manual-skill', 'Manual skill', {
      disableModelInvocation: true,
    })
    const parsedManual = parseSkillFrontmatter(userOnlyStub)
    assert.equal(parsedManual?.name, 'manual-skill')
    assert.equal(parsedManual?.['disable-model-invocation'], 'true')
  })
})

describe('verifyAgentSkills', () => {
  it('syncs canonical skills, removes orphan Claude entries, and passes verification', () => {
    const root = makeTempRepo()
    try {
      writeRel(root, '.agents/skills/.gitignore', '')
      writeRel(root, '.agents/skills/.gitkeep', '')
      writeRel(
        root,
        '.agents/skills/alpha/SKILL.md',
        '---\nname: alpha\ndescription: Alpha skill: checks things\n---\n# Alpha\n',
      )
      writeRel(
        root,
        '.agents/skills/beta/SKILL.md',
        '---\nname: beta\ndescription: >-\n  Beta skill\n  description\ndisable-model-invocation: true\n---\n# Beta\n',
      )
      writeRel(root, '.claude/skills/orphan-skill/SKILL.md', 'stale')
      writeRel(root, '.claude/skills/stray-file.md', 'stale')
      writeRel(root, '.claude/skills/alpha/extra.txt', 'extra')

      // Normal verify fails before sync
      const before = verifyAgentSkills(root)
      assert.equal(before.ok, false)
      assert.ok(before.errors.some((e) => e.includes('orphan-skill')))
      assert.ok(before.errors.some((e) => e.includes('stray-file.md')))
      assert.ok(before.errors.some((e) => e.includes('extra.txt')))
      assert.ok(before.errors.some((e) => e.includes('beta')))

      // --sync writes stubs and cleans orphans/extras
      const synced = verifyAgentSkills(root, { sync: true })
      assert.equal(synced.ok, true, synced.errors.join('\n'))
      assert.deepEqual(synced.skills, ['alpha', 'beta'])
      assert.deepEqual(synced.synced, ['alpha', 'beta'])
      assert.equal(existsSync(join(root, '.claude/skills/orphan-skill')), false)
      assert.equal(existsSync(join(root, '.claude/skills/stray-file.md')), false)
      assert.equal(existsSync(join(root, '.claude/skills/alpha/extra.txt')), false)

      // Normal verify passes after sync (even with CRLF line endings normalized)
      const alphaStubPath = join(root, '.claude/skills/alpha/SKILL.md')
      const alphaStub = readFileSync(alphaStubPath, 'utf8')
      writeFileSync(alphaStubPath, alphaStub.replace(/\n/g, '\r\n'), 'utf8')

      const after = verifyAgentSkills(root)
      assert.equal(after.ok, true, after.errors.join('\n'))

      // --sync is idempotent on repeated invocations
      writeFileSync(alphaStubPath, alphaStub, 'utf8')
      const secondSync = verifyAgentSkills(root, { sync: true })
      assert.equal(secondSync.ok, true, secondSync.errors.join('\n'))
      assert.deepEqual(secondSync.synced, [])
      assert.deepEqual(secondSync.removed, [])
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('replaces a leftover non-directory .claude/skills file cleanly under --sync', () => {
    const root = makeTempRepo()
    try {
      writeRel(
        root,
        '.agents/skills/alpha/SKILL.md',
        '---\nname: alpha\ndescription: Alpha skill\n---\n',
      )
      writeRel(root, '.claude/skills', '../.agents/skills\n')

      const verifyBefore = verifyAgentSkills(root)
      assert.equal(verifyBefore.ok, false)

      const synced = verifyAgentSkills(root, { sync: true })
      assert.equal(synced.ok, true, synced.errors.join('\n'))
      assert.deepEqual(synced.synced, ['alpha'])

      const verifyAfter = verifyAgentSkills(root)
      assert.equal(verifyAfter.ok, true, verifyAfter.errors.join('\n'))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('detects out-of-sync stubs, missing stubs, and extra files in normal mode', () => {
    const root = makeTempRepo()
    try {
      writeRel(
        root,
        '.agents/skills/alpha/SKILL.md',
        '---\nname: alpha\ndescription: Alpha skill\n---\n',
      )
      verifyAgentSkills(root, { sync: true })

      writeRel(root, '.claude/skills/alpha/SKILL.md', '---\nname: alpha\ndescription: Edited\n---\n')
      writeRel(root, '.claude/skills/alpha/notes.md', 'extra')

      const res = verifyAgentSkills(root)
      assert.equal(res.ok, false)
      assert.ok(res.errors.some((e) => e.includes('Out-of-sync')))
      assert.ok(res.errors.some((e) => e.includes('Unexpected extra entry')))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('refuses to write or delete .claude/skills when .agents/skills validation fails under --sync', () => {
    const root = makeTempRepo()
    try {
      writeRel(root, '.agents/skills/stray.md', 'bad stray file')
      writeRel(
        root,
        '.agents/skills/wrong-name/SKILL.md',
        '---\nname: other-name\ndescription: Mismatched\n---\n',
      )
      writeRel(
        root,
        '.agents/skills/empty-desc/SKILL.md',
        '---\nname: empty-desc\ndescription: ""\n---\n',
      )
      writeRel(root, '.claude/skills/existing/SKILL.md', 'preserve me')

      const res = verifyAgentSkills(root, { sync: true })
      assert.equal(res.ok, false)
      assert.ok(res.errors.some((e) => e.includes('stray.md')))
      assert.ok(res.errors.some((e) => e.includes('name mismatch')))
      assert.ok(res.errors.some((e) => e.includes('Empty or missing description')))
      assert.equal(
        readFileSync(join(root, '.claude/skills/existing/SKILL.md'), 'utf8'),
        'preserve me',
      )
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })
})

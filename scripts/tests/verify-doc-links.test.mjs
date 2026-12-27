import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'

import { extractRelativeLinks, verifyDocLinks } from '../verify-doc-links.mjs'

function makeTempRepo() {
  return mkdtempSync(join(tmpdir(), 'kubea-doclinks-test-'))
}

function writeRel(root, relPath, content) {
  const abs = join(root, relPath)
  mkdirSync(dirname(abs), { recursive: true })
  writeFileSync(abs, content, 'utf8')
  return abs
}

describe('extractRelativeLinks', () => {
  it('extracts relative links while ignoring fenced code, inline code wrappers, images, and external URLs', () => {
    const md = [
      '# Title',
      '',
      'Check [`DESIGN.md`](DESIGN.md#section?tab=1) and [norm](docs/guide.md "title").',
      'Ignore `[wrapped](missing-inline.md)` and ``[double](missing-double.md)``.',
      'Check [code `arr[0]` inside](nested/file(1).md) and `unclosed tick before [real](after.md).',
      'Ignore ![diagram](missing-image.png), [web](https://example.com), [http](http://a.b), [mail](mailto:a@b.c), [file](file:///D:/a), [sec](#anchor).',
      '',
      '````markdown',
      '```markdown',
      '[fenced](missing-fenced.md)',
      '```',
      '````',
      '',
      'Final [end](end.md).',
    ].join('\n')

    const links = extractRelativeLinks(md)
    assert.deepEqual(
      links.map((l) => ({ target: l.target, rawTarget: l.rawTarget, line: l.line })),
      [
        { target: 'DESIGN.md', rawTarget: 'DESIGN.md#section?tab=1', line: 3 },
        { target: 'docs/guide.md', rawTarget: 'docs/guide.md', line: 3 },
        { target: 'nested/file(1).md', rawTarget: 'nested/file(1).md', line: 5 },
        { target: 'after.md', rawTarget: 'after.md', line: 5 },
        { target: 'end.md', rawTarget: 'end.md', line: 14 },
      ],
    )
  })

  it('ignores links inside leading YAML frontmatter while preserving body line numbers', () => {
    const md = [
      '---',
      'name: demo',
      'description: See [ignored](missing-in-frontmatter.md) for details.',
      '---',
      '',
      'Body [real](real.md).',
    ].join('\n')

    const links = extractRelativeLinks(md)
    assert.deepEqual(
      links.map((l) => ({ target: l.target, line: l.line })),
      [{ target: 'real.md', line: 6 }],
    )
  })
})

describe('verifyDocLinks', () => {
  it('keeps local setup and gate troubleshooting reachable from the project instructions', () => {
    const links = (path) => extractRelativeLinks(
      readFileSync(new URL('../../' + path, import.meta.url), 'utf8'),
    ).map(({ target }) => target)
    const guide = 'docs/agents/local-development.md'
    assert.ok(links('AGENTS.md').includes(guide))
    const references = links(guide)
    assert.ok(references.includes('../../tasks/lessons.md'))
    assert.ok(references.includes('../../.githooks/pre-commit'))
  })

  it('passes valid governed docs, skips archived note sources, and verifies links into archived notes', () => {
    const root = makeTempRepo()
    try {
      writeRel(root, 'AGENTS.md', 'See [`CONTEXT.md`](CONTEXT.md) and [arch](.agents/notes/archived/process/2026-01-01-old.md).\n')
      writeRel(root, 'CONTEXT.md', '# Context\n')
      writeRel(root, 'CODING_STANDARDS.md', 'See [AGENTS](AGENTS.md).\n')
      writeRel(root, 'DESIGN.md', 'See [AGENTS](AGENTS.md).\n')
      writeRel(root, 'tasks/lessons.md', '# Lessons\n')
      writeRel(root, 'docs/agents/domain.md', 'See [root](../../AGENTS.md).\n')
      writeRel(root, '.agents/notes/README.md', 'See [impl](implemented/process/2026-11-20-ok.md).\n')
      writeRel(root, '.agents/notes/AGENTS.md', 'See [readme](README.md).\n')
      writeRel(root, '.agents/notes/implemented/AGENTS.md', 'See [readme](../README.md).\n')
      writeRel(root, '.agents/notes/archived/AGENTS.md', 'See [readme](../README.md).\n')
      writeRel(
        root,
        '.agents/notes/implemented/process/2026-11-20-ok.md',
        '# Agent Note: OK\n\nSee [ctx](../../../../CONTEXT.md).\n',
      )
      writeRel(
        root,
        '.agents/skills/demo/SKILL.md',
        'See [doc](../../../CODING_STANDARDS.md).\n',
      )
      // Frozen archived note intentionally has a dead outbound link; must be ignored as link source
      writeRel(
        root,
        '.agents/notes/archived/process/2026-01-01-old.md',
        '# Agent Note: Old\n\n[stale-moved](../../../../deleted-file.md)\n',
      )

      const res = verifyDocLinks(root)
      assert.equal(res.ok, true, res.errors.join('\n'))
      assert.equal(res.checkedFiles, 11)
      assert.equal(res.checkedLinks, 11)
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('fails on broken relative links, escaped links, and broken links pointing into archived/', () => {
    const root = makeTempRepo()
    try {
      writeRel(
        root,
        'AGENTS.md',
        [
          'See [missing](docs/nope.md).',
          'See [arch](.agents/notes/archived/process/2026-01-01-missing.md).',
          'See [escape](../outside.md).',
          '',
        ].join('\n'),
      )
      writeRel(root, 'tasks/lessons.md', '# Lessons\n')
      writeRel(
        root,
        '.agents/skills/demo/SKILL.md',
        'See [`bad`](../../../does-not-exist.md).\n',
      )

      const res = verifyDocLinks(root)
      assert.equal(res.ok, false)
      assert.ok(res.errors.some((e) => e.includes('docs/nope.md')))
      assert.ok(res.errors.some((e) => e.includes('2026-01-01-missing.md')))
      assert.ok(res.errors.some((e) => e.includes('escapes repository root')))
      assert.ok(res.errors.some((e) => e.includes('does-not-exist.md')))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('allows filenames starting with double dots inside repo root while rejecting ../ escapes', () => {
    const root = makeTempRepo()
    try {
      writeRel(root, '..notes.md', '# Dot-dot filename\n')
      writeRel(root, 'AGENTS.md', 'See [dotdot](..notes.md).\n')
      writeRel(root, 'DESIGN.md', '# Design\n')
      writeRel(root, 'tasks/lessons.md', '# Lessons\n')

      const okRes = verifyDocLinks(root)
      assert.equal(okRes.ok, true, okRes.errors.join('\n'))

      writeRel(root, 'AGENTS.md', 'See [escape](..).\n')
      const escapeRes = verifyDocLinks(root)
      assert.equal(escapeRes.ok, false)
      assert.ok(escapeRes.errors.some((e) => e.includes('escapes repository root')))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('enforces <= 120 line budgets on AGENTS.md and tasks/lessons.md (normalizing CRLF)', () => {
    const root = makeTempRepo()
    try {
      const exact120 = Array.from({ length: 120 }, (_, i) => `line ${i + 1}`).join('\r\n') + '\r\n'
      writeRel(root, 'AGENTS.md', exact120)
      writeRel(root, 'DESIGN.md', '# Design\n')
      writeRel(root, 'tasks/lessons.md', exact120)

      const okRes = verifyDocLinks(root)
      assert.equal(okRes.ok, true, okRes.errors.join('\n'))

      const over121 = Array.from({ length: 121 }, (_, i) => `line ${i + 1}`).join('\n') + '\n'
      writeRel(root, 'AGENTS.md', over121)
      writeRel(root, 'tasks/lessons.md', over121)

      const failRes = verifyDocLinks(root)
      assert.equal(failRes.ok, false)
      assert.ok(failRes.errors.some((e) => e.includes('AGENTS.md exceeds 120-line budget')))
      assert.ok(failRes.errors.some((e) => e.includes('tasks/lessons.md exceeds 120-line budget')))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('enforces char density budgets and checks deploy/helm/kubea/AGENTS.md links when present', () => {
    const root = makeTempRepo()
    try {
      writeRel(root, 'AGENTS.md', `${'a'.repeat(9001)}\n`)
      writeRel(root, 'DESIGN.md', `${'d'.repeat(24001)}\n`)
      writeRel(root, 'tasks/lessons.md', `${'b'.repeat(5001)}\n`)
      writeRel(root, 'deploy/helm/kubea/AGENTS.md', 'See [missing](missing-helm-doc.md).\n')
      writeRel(root, 'docs/design/sample.md', 'See [missing](missing-design-doc.md).\n')

      const res = verifyDocLinks(root)
      assert.equal(res.ok, false)
      assert.ok(res.errors.some((e) => e.includes('AGENTS.md exceeds 9000-char density budget')))
      assert.ok(res.errors.some((e) => e.includes('DESIGN.md exceeds 24000-char density budget')))
      assert.ok(res.errors.some((e) => e.includes('tasks/lessons.md exceeds 5000-char density budget')))
      assert.ok(res.errors.some((e) => e.includes('missing-helm-doc.md')))
      assert.ok(res.errors.some((e) => e.includes('missing-design-doc.md')))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('checks .claude/agents/*.md and docs/ai-agent-design.md when present', () => {
    const root = makeTempRepo()
    try {
      writeRel(root, 'AGENTS.md', '# Agents\n')
      writeRel(root, 'DESIGN.md', '# Design\n')
      writeRel(root, 'tasks/lessons.md', '# Lessons\n')
      writeRel(root, '.claude/agents/test-reviewer.md', 'See [missing](../../missing-reviewer-ref.md).\n')
      writeRel(root, 'docs/ai-agent-design.md', 'See [missing](missing-ai-doc.md).\n')

      const res = verifyDocLinks(root)
      assert.equal(res.ok, false)
      assert.ok(res.errors.some((e) => e.includes('missing-reviewer-ref.md')))
      assert.ok(res.errors.some((e) => e.includes('missing-ai-doc.md')))
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })

  it('enforces <= 250 lines, <= 20000 chars, and relative links on optional tasks/todo.md when present', () => {
    const root = makeTempRepo()
    try {
      writeRel(root, 'AGENTS.md', '# Agents\n')
      writeRel(root, 'DESIGN.md', '# Design\n')
      writeRel(root, 'tasks/lessons.md', '# Lessons\n')

      const validLines = [
        'See [agents](../AGENTS.md).',
        ...Array.from({ length: 249 }, (_, i) => `- item ${i + 1}`),
      ]
      writeRel(root, 'tasks/todo.md', `${validLines.join('\n')}\n`)
      const okRes = verifyDocLinks(root)
      assert.equal(okRes.ok, true, okRes.errors.join('\n'))
      assert.equal(okRes.checkedFiles, 3)
      assert.equal(okRes.checkedLinks, 1)

      const overLines = Array.from({ length: 251 }, (_, i) => `line ${i + 1}`).join('\n') + '\n'
      writeRel(root, 'tasks/todo.md', overLines)
      const lineFailRes = verifyDocLinks(root)
      assert.equal(lineFailRes.ok, false)
      assert.ok(lineFailRes.errors.some((e) => e.includes('tasks/todo.md exceeds 250-line budget')))

      writeRel(root, 'tasks/todo.md', `${'c'.repeat(20001)}\n`)
      const charFailRes = verifyDocLinks(root)
      assert.equal(charFailRes.ok, false)
      assert.ok(
        charFailRes.errors.some((e) => e.includes('tasks/todo.md exceeds 20000-char density budget')),
      )

      writeRel(root, 'tasks/todo.md', 'See [missing](plan/2026-01-01-missing.md).\n')
      const linkFailRes = verifyDocLinks(root)
      assert.equal(linkFailRes.ok, false)
      assert.ok(
        linkFailRes.errors.some(
          (e) => e.includes('tasks/todo.md:1:') && e.includes('plan/2026-01-01-missing.md'),
        ),
      )
    } finally {
      rmSync(root, { recursive: true, force: true })
    }
  })
})

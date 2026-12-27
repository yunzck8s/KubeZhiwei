import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { classifyMarkdownHref } from '../src/lib/markdownLink.ts'

describe('classifyMarkdownHref', () => {
  const known = [
    'TST-1_只读排查报告_20261127_1428.pdf',
    'TST-1_只读排查报告_20261127_1426.md',
    'reports/inspection-20261127.a2ui.json',
  ]

  it('opens workspace relative links and URL-encoded CJK filenames in ArtifactPanel instead of routing home', () => {
    assert.deepEqual(
      classifyMarkdownHref('TST-1_%E5%8F%AA%E8%AF%BB%E6%8E%92%E6%9F%A5%E6%8A%A5%E5%91%8A_20261127_1428.pdf', {
        knownWorkspaceFiles: known,
        hasArtifactHandler: true,
      }),
      { kind: 'artifact', path: 'TST-1_只读排查报告_20261127_1428.pdf' },
    )

    assert.deepEqual(
      classifyMarkdownHref('./reports/inspection-20261127.a2ui.json', {
        knownWorkspaceFiles: known,
        hasArtifactHandler: true,
      }),
      { kind: 'artifact', path: 'reports/inspection-20261127.a2ui.json' },
    )

    assert.deepEqual(
      classifyMarkdownHref('sandbox:/app/data/workspaces/ws-123/TST-1_只读排查报告_20261127_1426.md', {
        knownWorkspaceFiles: known,
        hasArtifactHandler: true,
      }),
      { kind: 'artifact', path: 'TST-1_只读排查报告_20261127_1426.md' },
    )

    assert.deepEqual(
      classifyMarkdownHref('file:///workspaces/ws-123/new-output.pdf', {
        knownWorkspaceFiles: known,
        hasArtifactHandler: true,
      }),
      { kind: 'artifact', path: 'new-output.pdf' },
    )

    assert.deepEqual(
      classifyMarkdownHref('/new-report.md', {
        knownWorkspaceFiles: known,
        hasArtifactHandler: true,
      }),
      { kind: 'artifact', path: 'new-report.md' },
    )
  })

  it('routes allowlisted KubeZhiwei paths via SPA navigate and opens external URLs in new tab', () => {
    assert.deepEqual(
      classifyMarkdownHref('/hosts', { knownWorkspaceFiles: known, hasArtifactHandler: true }),
      { kind: 'navigate', href: '/hosts' },
    )
    assert.deepEqual(
      classifyMarkdownHref('/workloads/pod/prod/api-0?tab=logs', {
        knownWorkspaceFiles: known,
        hasArtifactHandler: true,
      }),
      { kind: 'navigate', href: '/workloads/pod/prod/api-0?tab=logs' },
    )
    assert.deepEqual(
      classifyMarkdownHref('https://kubernetes.io/docs/home/'),
      { kind: 'external', href: 'https://kubernetes.io/docs/home/' },
    )
    assert.deepEqual(
      classifyMarkdownHref('#conclusion'),
      { kind: 'hash', hash: '#conclusion' },
    )
  })

  it('blocks dangerous schemes and swallows unresolvable relative paths without falling back to /overview', () => {
    assert.deepEqual(classifyMarkdownHref('javascript:alert(1)'), { kind: 'blocked' })
    assert.deepEqual(classifyMarkdownHref('sandbox:javascript:alert(1)', { hasArtifactHandler: true }), {
      kind: 'blocked',
    })
    assert.deepEqual(classifyMarkdownHref('data:text/html,<script>alert(1)</script>'), { kind: 'blocked' })
    assert.deepEqual(
      classifyMarkdownHref('/hosts/report.md', {
        knownWorkspaceFiles: [...known, 'hosts/report.md'],
        hasArtifactHandler: true,
      }),
      { kind: 'artifact', path: 'hosts/report.md' },
    )
    assert.deepEqual(classifyMarkdownHref('/unknown/route-without-ext', { hasArtifactHandler: true }), {
      kind: 'noop',
    })
    assert.deepEqual(classifyMarkdownHref('relative-file.md', { hasArtifactHandler: false }), {
      kind: 'noop',
    })
  })
})

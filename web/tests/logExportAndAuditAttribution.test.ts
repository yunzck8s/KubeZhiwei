import test from 'node:test'
import assert from 'node:assert/strict'
import {
  buildAgentLogExportDownloadPath,
  extractLogExportsFromTools,
  formatBytes,
  parseLogExportToolResult,
} from '../src/lib/logExportModel.ts'
import {
  buildAuditCrossNavUrl,
  formatHostAuditActorLabel,
  formatPlatformAuditActor,
  isAiHostAuditRecord,
  matchesAuditSourceFilter,
} from '../src/lib/auditAttribution.ts'

test('buildAgentLogExportDownloadPath encodes session and ref IDs safely', () => {
  assert.equal(
    buildAgentLogExportDownloadPath('s/1', 'ref 2'),
    '/api/agent/sessions/s%2F1/log-exports/ref%202/download',
  )
})

test('formatBytes formats byte sizes cleanly', () => {
  assert.equal(formatBytes(0), '0 B')
  assert.equal(formatBytes(512), '512 B')
  assert.equal(formatBytes(2048), '2.0 KiB')
  assert.equal(formatBytes(5 * 1024 * 1024), '5.0 MiB')
})

test('parseLogExportToolResult parses artifact and live_export payloads and rejects invalid ones', () => {
  const artifact = parseLogExportToolResult(
    JSON.stringify({
      source: 'k8s_pod',
      download_mode: 'artifact',
      ref_id: 'logexp_abc123',
      filename: 'web-0.log',
      format: 'log',
      rows: 10000,
      bytes: 2048576,
      truncated: true,
      truncate_reason: 'byte_limit',
      sha256: 'deadbeef0123456789',
      expires_at: '2026-12-31T00:00:00Z',
      warnings: ['capped at 32 MiB'],
    }),
  )
  assert.ok(artifact)
  assert.equal(artifact.download_mode, 'artifact')
  assert.equal(artifact.source, 'k8s_pod')
  assert.equal(artifact.ref_id, 'logexp_abc123')
  assert.equal(artifact.rows, 10000)
  assert.equal(artifact.truncated, true)
  assert.equal(artifact.truncate_reason, 'byte_limit')
  assert.deepEqual(artifact.warnings, ['capped at 32 MiB'])

  const live = parseLogExportToolResult({
    source: 'unified',
    download_mode: 'live_export',
    live_export_params: { cluster: 'c1', q: 'namespace:prod', format: 'jsonl', limit: 5000 },
    filename: 'prod.jsonl',
    format: 'jsonl',
    rows: 5000,
    bytes: 0,
    truncated: false,
    warnings: [],
  })
  assert.ok(live)
  assert.equal(live.download_mode, 'live_export')
  assert.equal(live.live_export_params?.cluster, 'c1')
  assert.equal(live.live_export_params?.q, 'namespace:prod')

  assert.equal(parseLogExportToolResult('plain text error'), null)
  assert.equal(parseLogExportToolResult({ download_mode: 'artifact' }), null)
  assert.equal(parseLogExportToolResult({ download_mode: 'live_export' }), null)
})

test('live download cards preserve the entire opaque query and distinguish same-name downloads', () => {
  const refs = ['@kubea-live-v1:art_aabbccdd', '@kubea-live-v1:art_11223344']
  const cards = extractLogExportsFromTools(refs.map((q) => ({
    name: 'mcp__kubea__export_logs', status: 'done', preview: JSON.stringify({
      source: 'unified', filename: 'same.csv', format: 'csv', download_mode: 'live_export',
      live_export_params: { cluster: 'c1', format: 'csv', q },
    }),
  })))
  assert.deepEqual(cards.map(({ item }) => item.live_export_params?.q), refs)
})

test('extractLogExportsFromTools deduplicates and ignores failed/running export_logs calls', () => {
  const list = extractLogExportsFromTools([
    { id: 't1', name: 'mcp__kubea__export_logs', status: 'running', preview: '{"download_mode":"artifact","ref_id":"r1"}' },
    { id: 't2', name: 'mcp__kubea__export_logs', status: 'error', preview: '{"download_mode":"artifact","ref_id":"r2"}' },
    { id: 't3', name: 'mcp__kubea__export_logs', status: 'done', preview: '{"download_mode":"artifact","ref_id":"r3","filename":"a.log","rows":10,"bytes":100}' },
    { id: 't4', name: 'mcp__kubea__export_logs', status: 'done', preview: '{"download_mode":"artifact","ref_id":"r3","filename":"a.log","rows":10,"bytes":100}' },
    { id: 't5', name: 'mcp__kubea__query_logs', status: 'done', preview: '{"download_mode":"artifact","ref_id":"r5"}' },
  ])
  assert.equal(list.length, 1)
  assert.equal(list[0].item.ref_id, 'r3')
})

test('auditAttribution accurately detects AI, legacy AI, system, human and legacy anonymous rows', () => {
  assert.equal(isAiHostAuditRecord({ actor: 'alice', via_agent: true, action: 'exec' }), true)
  assert.equal(isAiHostAuditRecord({ actor: 'alice', via_agent: false, action: 'ai_probe' }), true)
  assert.equal(isAiHostAuditRecord({ actor: 'ai-agent', via_agent: false, action: 'exec' }), true)
  assert.equal(isAiHostAuditRecord({ actor: 'alice', via_agent: false, action: 'webssh' }), false)

  const humanViaAi = formatHostAuditActorLabel({ actor: 'alice', via_agent: true, action: 'ai_exec' })
  assert.equal(humanViaAi.text, 'alice (via AI)')
  assert.equal(humanViaAi.isAi, true)
  assert.equal(humanViaAi.isLegacyAi, false)

  const legacyAi = formatHostAuditActorLabel({ actor: 'ai-agent', action: 'exec' })
  assert.equal(legacyAi.text, 'AI 诊断助手 (历史)')
  assert.equal(legacyAi.isLegacyAi, true)

  const platAnon = formatPlatformAuditActor({ actor: 'anonymous' })
  assert.equal(platAnon.kind, 'legacy_unattributed')
  assert.equal(platAnon.badge, '历史未归因')
  assert.equal(platAnon.tooltip, '旧版本未归因的内部回调')

  const platAi = formatPlatformAuditActor({ actor: 'bob', via_agent: true })
  assert.equal(platAi.kind, 'ai')
  assert.equal(platAi.badge, 'via AI')

  const platSys = formatPlatformAuditActor({ actor: 'system:investigate' })
  assert.equal(platSys.kind, 'system')

  const platSvc = formatPlatformAuditActor({ actor: 'scheduler', actor_type: 'service' })
  assert.equal(platSvc.kind, 'system')
  assert.equal(matchesAuditSourceFilter({ actor: 'scheduler', actor_type: 'service' }, 'system'), true)

  assert.equal(matchesAuditSourceFilter({ actor: 'alice', via_agent: true }, 'ai'), true)
  assert.equal(matchesAuditSourceFilter({ actor: 'alice', via_agent: false }, 'human'), true)
  assert.equal(matchesAuditSourceFilter({ actor: 'system:schedule' }, 'system'), true)
  assert.equal(matchesAuditSourceFilter({ actor: 'anonymous' }, 'system'), true)
  assert.equal(matchesAuditSourceFilter({ actor: 'alice', via_agent: true }, 'human'), false)

  assert.equal(buildAuditCrossNavUrl('ai', 's-1'), '/audit-log?tab=ai&session_id=s-1')
  assert.equal(buildAuditCrossNavUrl('platform', 's-1'), '/audit-log?tab=platform&session_id=s-1')
  assert.equal(buildAuditCrossNavUrl('host', 's-1'), '/hosts?tab=audit&session_id=s-1')
})

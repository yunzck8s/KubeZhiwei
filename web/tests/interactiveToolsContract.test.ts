import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'

import { describeTool, toolFamilyLabel } from '../src/lib/toolLabel.ts'
import { isDeniedToolPreview, isTimeoutToolPreview } from '../src/lib/aiInspectorModel.ts'

const REPO_ROOT = resolve(import.meta.dirname, '..', '..')

function parseSetLiterals(source: string, constName: string): string[] {
  const re = new RegExp(`export const ${constName} = new Set\\(\\[([\\s\\S]*?)\\]\\)`)
  const block = source.match(re)?.[1] ?? ''
  return [...block.matchAll(/'([A-Za-z0-9_]+)'/g)].map((m) => m[1])
}

describe('agent-sidecar interactiveTools.ts ↔ web toolLabel & denial preview contract', () => {
  it('covers all INTERACTIVE_USER_TOOLS and SAFE_AUTO_TOOLS in describeTool and toolFamilyLabel', () => {
    const src = readFileSync(resolve(REPO_ROOT, 'agent-sidecar/src/interactiveTools.ts'), 'utf8')
    const interactive = parseSetLiterals(src, 'INTERACTIVE_USER_TOOLS')
    const safeAuto = parseSetLiterals(src, 'SAFE_AUTO_TOOLS')

    assert.ok(interactive.includes('AskUserQuestion'))
    assert.ok(interactive.includes('ExitPlanMode'))
    assert.ok(interactive.includes('mcp__kubea__k8s_prepare_secret_update'))
    assert.ok(safeAuto.includes('EnterPlanMode'))
    assert.ok(safeAuto.includes('ListMcpResourcesTool'))
    assert.ok(safeAuto.includes('ReadMcpResourceTool'))
    assert.ok(safeAuto.includes('ReadMcpResourceDirTool'))

    for (const toolName of [...interactive, ...safeAuto]) {
      const desc = describeTool(toolName, {})
      assert.equal(desc.known, true, `describeTool(${toolName}) must be known`)
      assert.ok(desc.text && desc.text !== toolName, `describeTool(${toolName}) should produce localized label`)

      const fam = toolFamilyLabel(toolName)
      assert.ok(fam && fam !== toolName, `toolFamilyLabel(${toolName}) should produce localized family label`)
    }
  })

  it('recognizes sidecar denial and timeout preview strings in aiInspectorModel.ts', () => {
    const piGateSrc =
      readFileSync(resolve(REPO_ROOT, 'agent-sidecar/src/harness/pi/permissionGate.ts'), 'utf8') +
      '\n' +
      readFileSync(resolve(REPO_ROOT, 'agent-sidecar/src/harness/pi/permissionGateShell.ts'), 'utf8')
    assert.ok(piGateSrc.includes('用户跳过了该提问'))
    assert.ok(piGateSrc.includes('用户拒绝了该操作'))
    assert.ok(piGateSrc.includes('当前处于免打扰模式'))
    assert.ok(piGateSrc.includes('操作已自动取消'))

    const samples = [
      '用户跳过了该提问',
      '用户拒绝了该操作：换个方案',
      '当前处于免打扰模式（dontAsk），无法发起交互式提问或方案确认',
      '用户未在 5 分钟内确认，操作已自动取消',
      '禁止写入工作区以外的路径 /tmp/a.txt',
    ]
    for (const s of samples) {
      assert.equal(isDeniedToolPreview(s), true, `isDeniedToolPreview should match: ${s}`)
    }
    assert.equal(isTimeoutToolPreview('用户未在 5 分钟内确认，操作已自动取消'), true)
  })

  it('localizes export_logs and Phase 4 tools in toolLabel.ts', () => {
    const desc = describeTool('mcp__kubea__export_logs', { source: 'k8s_pod', pod: 'web-0', format: 'jsonl' })
    assert.equal(desc.known, true)
    assert.match(desc.text, /导出日志/)
    assert.match(desc.text, /Pod 日志/)
    assert.match(desc.text, /JSONL/)

    for (const [tool, args] of [
      ['mcp__kubea__list_namespaces', { keyword: 'prod' }],
      ['mcp__kubea__query_namespace_metrics', { namespace: 'prod', metric: 'cpu' }],
      ['mcp__kubea__k8s_helm_list', { namespace: 'prod' }],
      ['mcp__kubea__k8s_velero_list', { resource: 'backups' }],
      ['mcp__kubea__k8s_delete_resource', { kind: 'service', name: 'api', namespace: 'prod' }],
      ['mcp__kubea__k8s_node_operate', { node: 'worker-1', operation: 'cordon' }],
      ['mcp__kubea__k8s_helm_rollback', { namespace: 'prod', release_name: 'demo', revision: 1 }],
      ['mcp__kubea__k8s_velero_backup', { included_namespaces: ['prod'] }],
    ] as const) {
      const d = describeTool(tool, args)
      assert.equal(d.known, true, `describeTool(${tool}) must be known`)
      assert.ok(d.text && d.text !== tool, `describeTool(${tool}) must produce localized text`)
    }
  })
})

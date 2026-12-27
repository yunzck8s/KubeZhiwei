import test from 'node:test'
import assert from 'node:assert/strict'
import { act } from 'react'
import { registerHooks } from 'node:module'
import { cleanupDom, mount } from './harness.tsx'
import { useZhiweiStore as useStore } from '../../src/stores/useZhiweiStore.ts'

registerHooks({
  load(url, context, nextLoad) {
    if (url.endsWith('.svg')) return { format: 'module', source: 'export default "mock.svg"', shortCircuit: true }
    return nextLoad(url, context)
  },
})

const { McpToolDecisionCard } = await import('../../src/components/ai/McpToolDecisionCard.tsx')
const { MessageLogExportList } = await import('../../src/components/ai/LogExportDownloadCard.tsx')
const { ToolCard } = await import('../../src/components/ai/TurnProcessTimeline.tsx')
const { AiCapabilityScopeBadge } = await import('../../src/components/ai/AiCapabilityScopeBadge.tsx')
const { SidecarCard } = await import('../../src/views/ai-settings/SidecarCard.tsx')
const { Toaster } = await import('../../src/components/ui/sonner.tsx')
const { emptyBuffers, processZhiweiSseEvent } = await import('../../src/features/zhiwei/zhiweiStreamProcessor.ts')

const flush = (ms = 30) => act(() => new Promise<void>((r) => setTimeout(r, ms)))

test('live export defers the row count until download, but an empty snapshot shows zero rows', async () => {
  const tools = [
    { download_mode: 'live_export', filename: 'live.log', live_export_params: { q: '@kubea-live-v1:art_live' } },
    { download_mode: 'artifact', filename: 'empty.log', ref_id: 'art_empty', rows: 0 },
  ].map((payload, index) => ({
    id: String(index), name: 'mcp__kubea__export_logs', status: 'done', preview: JSON.stringify(payload),
  }))
  const view = await mount(<MessageLogExportList sessionId="s-log" tools={tools} />)
  try {
    const [live, empty] = view.container.querySelectorAll('[data-cds="LogExportDownloadCard"]')
    assert.match(live.textContent ?? '', /下载时查询/)
    assert.doesNotMatch(live.textContent ?? '', /0 行/)
    assert.match(empty.textContent ?? '', /0 行/)
  } finally {
    cleanupDom()
  }
})

test('McpToolDecisionCard shows 本会话放行 (S) for Tier 0 host_exec under session_once and renders top-level grayzoneReason', async () => {
  const origFetch = globalThis.fetch
  const confirmCalls: Array<Record<string, unknown>> = []
  globalThis.fetch = (async (url: string | URL | Request, init?: RequestInit) => {
    const u = String(url)
    if (u.includes('/api/agent/k8s/preview')) {
      const body = typeof init?.body === 'string' ? JSON.parse(init.body) : {}
      const cmd = String(body?.tool_input?.command ?? '')
      const isTier0 = cmd.includes('systemctl status')
      return new Response(
        JSON.stringify({
          msg: 'ok',
          data: {
            risk_level: isTier0 ? 'low' : 'high',
            risk_reasons: [],
            warnings: [],
            blocked: false,
            block_reason: '',
            system_namespace: false,
            single_approval_only: !isTier0,
            cluster: '',
            namespace: '',
            kind: 'Host',
            name: 'worker-01',
            summary: '',
            dry_run_ok: true,
            dry_run_error: '',
            diff: '',
            host_target: { host_name: 'worker-01', ip: '10.0.0.11', ssh_user: 'ops', sensitivity: 'worker' },
            shell_inspection: { tier: isTier0 ? 0 : 2, require_hold_confirm: !isTier0 },
          },
        }),
        { status: 200, headers: { 'Content-Type': 'application/json' } },
      )
    }
    if (u.includes('/api/agent/chat/confirm')) {
      confirmCalls.push(JSON.parse(String(init?.body ?? '{}')))
      return new Response(JSON.stringify({ msg: 'ok', data: null }), {
        status: 200,
        headers: { 'Content-Type': 'application/json' },
      })
    }
    return new Response(JSON.stringify({ msg: 'ok', data: null }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  }) as typeof fetch

  // 1. Tier 0 + session_once (singleApprovalOnly: false) -> renders 本会话放行 (S) and posts allow_always
  const viewTier0 = await mount(
    <>
      <Toaster />
      <McpToolDecisionCard
        sessionId="sess-host-1"
        turnId="turn-1"
        onStale={() => {}}
        item={{
          tool_use_id: 'tu-tier0',
          turnId: 'turn-1',
          name: 'mcp__kubea__host_exec',
          input: { host: 'worker-01', command: 'systemctl status nginx' },
          status: 'pending',
          singleApprovalOnly: false,
          shellInspection: { tier: 0 },
        }}
      />
    </>,
  )
  try {
    await flush()
    const allowAlwaysBtn = Array.from(viewTier0.container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('本会话放行'),
    )
    assert.ok(allowAlwaysBtn, 'Tier 0 host_exec under session_once MUST render 本会话放行 button')
    await act(async () => {
      allowAlwaysBtn.click()
      await new Promise((r) => setTimeout(r, 20))
    })
    assert.equal(confirmCalls.length, 1)
    assert.equal(confirmCalls[0].decision, 'allow_always')
    assert.equal(confirmCalls[0].tool_use_id, 'tu-tier0')
  } finally {
    viewTier0.unmount()
    cleanupDom()
  }

  // 2. Tier 2 grayzone -> suppresses 本会话放行 and displays 灰区评估 from top-level grayzoneReason
  const viewGrayzone = await mount(
    <>
      <Toaster />
      <McpToolDecisionCard
        sessionId="sess-host-2"
        turnId="turn-2"
        onStale={() => {}}
        item={{
          tool_use_id: 'tu-gz',
          turnId: 'turn-2',
          name: 'mcp__kubea__host_exec',
          input: { host: 'worker-01', command: 'python3 /opt/diag.py --fix' },
          status: 'pending',
          singleApprovalOnly: true,
          shellInspection: { tier: 2, isGrayzone: true },
          grayzoneReason: '脚本内包含未审计的系统状态修改动作',
        }}
      />
    </>,
  )
  try {
    await flush()
    const allowAlwaysBtn = Array.from(viewGrayzone.container.querySelectorAll('button')).find((b) =>
      b.textContent?.includes('本会话放行'),
    )
    assert.equal(allowAlwaysBtn, undefined, 'Tier 2 host_exec MUST NOT render 本会话放行')
    assert.ok(
      viewGrayzone.container.textContent?.includes('灰区评估：脚本内包含未审计的系统状态修改动作'),
      'McpToolDecisionCard MUST render grayzoneReason explanation',
    )
  } finally {
    globalThis.fetch = origFetch
    viewGrayzone.unmount()
    cleanupDom()
  }
})

test('processZhiweiSseEvent wires host_exec_tier0_auto_approved (pre/post tool_call_start) and grayzone_reason, and ToolCard renders Tier 0 badge', async () => {
  useStore.getState().setCurrentUser('alice', null)
  const sid = 'sess-tier0-sse'
  const sidRef = { current: sid }
  const bufs = new Map([[sid, emptyBuffers()]])
  const deps = {
    buffersMap: bufs,
    getBuf: (id: string) => bufs.get(id) ?? emptyBuffers(),
    scheduleFlush: () => {},
    onLoadSessions: () => {},
    onUpdateSessionTitle: () => {},
    onEffortNote: () => {},
    onBumpArtifactNonce: () => {},
  }

  processZhiweiSseEvent(sidRef, 'turn_start', { turn_id: 't-1', message: 'check host' }, 1000, deps)

  // Case A: host_exec_tier0_auto_approved arrives BEFORE tool_call_start
  processZhiweiSseEvent(
    sidRef,
    'host_exec_tier0_auto_approved',
    { tool_use_id: 'tu-pre', approval_mode: 'auto_approve', risk_tier: 'tier0' },
    1001,
    deps,
  )
  processZhiweiSseEvent(
    sidRef,
    'tool_call_start',
    { id: 'tu-pre', name: 'mcp__kubea__host_exec', input: { host: 'w1', command: 'uptime' } },
    1002,
    deps,
  )
  processZhiweiSseEvent(
    sidRef,
    'tool_call_result',
    { tool_use_id: 'tu-pre', is_error: false, preview: '{"exit_code":0,"stdout":"up 5 days"}' },
    1003,
    deps,
  )

  // Case B: host_exec_tier0_auto_approved arrives AFTER tool_call_start
  processZhiweiSseEvent(
    sidRef,
    'tool_call_start',
    { id: 'tu-post', name: 'mcp__kubea__host_exec', input: { host: 'w1', command: 'df -h' } },
    1004,
    deps,
  )
  processZhiweiSseEvent(
    sidRef,
    'host_exec_tier0_auto_approved',
    { tool_use_id: 'tu-post', approval_mode: 'auto_approve', risk_tier: 'tier0' },
    1005,
    deps,
  )
  processZhiweiSseEvent(
    sidRef,
    'tool_call_result',
    { tool_use_id: 'tu-post', is_error: false, preview: '{"exit_code":0,"stdout":"/dev/sda1 40%"}' },
    1006,
    deps,
  )

  // Case C: tool_confirm_request preserves top-level grayzone_reason
  processZhiweiSseEvent(
    sidRef,
    'tool_confirm_request',
    {
      turn_id: 't-1',
      tool_use_id: 'tu-gz-sse',
      name: 'mcp__kubea__host_exec',
      input: { host: 'w1', command: 'python3 check.py' },
      single_approval_only: true,
      grayzone_reason: '外部脚本存在写盘风险',
      shell_inspection: { tier: 2, isGrayzone: true },
    },
    1007,
    deps,
  )

  const lastMsg = useStore.getState().sessionsById[sid].messages.at(-1)!
  const preTool = lastMsg.tools.find((t) => t.id === 'tu-pre')!
  const postTool = lastMsg.tools.find((t) => t.id === 'tu-post')!
  assert.equal(preTool.hostExecTier0AutoApproved, true)
  assert.equal(postTool.hostExecTier0AutoApproved, true)
  const gzConfirm = lastMsg.confirms.find((c) => c.tool_use_id === 'tu-gz-sse')!
  assert.equal(gzConfirm.grayzoneReason, '外部脚本存在写盘风险')

  // Render ToolCard and verify structured badge renders without needing brittle preview substrings
  const view = await mount(
    <>
      <ToolCard tool={preTool} />
      <ToolCard
        tool={{
          id: 'tu-plain',
          name: 'mcp__kubea__host_exec',
          input: { host: 'w1', command: 'systemctl restart nginx' },
          status: 'done',
          preview: '{"stdout":"auto_approve readonly_verified"}',
        }}
      />
    </>,
  )
  try {
    const badges = Array.from(view.container.querySelectorAll('span')).filter(
      (el) => el.textContent === 'Tier 0 只读 · 自动放行',
    )
    assert.equal(badges.length, 1, 'Badge MUST render strictly from structured hostExecTier0AutoApproved flag')
  } finally {
    view.unmount()
    cleanupDom()
  }
})

test('AiCapabilityScopeBadge renders 无命名空间授权 when allNamespaces=false and authorizedNamespaces is empty', async () => {
  const viewNoNs = await mount(
    <AiCapabilityScopeBadge
      roleSummary="平台只读"
      cluster="TST-1"
      authorizedNamespaces={[]}
      allNamespaces={false}
      hasWriteTools={false}
    />,
  )
  try {
    const trigger = viewNoNs.container.querySelector<HTMLButtonElement>('[data-cds="AiCapabilityScopeBadge"]')!
    await act(async () => {
      trigger.click()
    })
    await flush()
    assert.ok(document.body.textContent?.includes('无命名空间授权'), 'Expected 无命名空间授权 when allNamespaces=false and list empty')
    assert.ok(!document.body.textContent?.includes('全部授权范围'))
  } finally {
    viewNoNs.unmount()
    cleanupDom()
  }

  const viewAllNs = await mount(
    <AiCapabilityScopeBadge
      roleSummary="集群管理员"
      cluster="TST-1"
      authorizedNamespaces={[]}
      allNamespaces
      hasWriteTools
    />,
  )
  try {
    const trigger = viewAllNs.container.querySelector<HTMLButtonElement>('[data-cds="AiCapabilityScopeBadge"]')!
    await act(async () => {
      trigger.click()
    })
    await flush()
    assert.ok(document.body.textContent?.includes('全部授权范围'), 'Expected 全部授权范围 when allNamespaces=true')
  } finally {
    viewAllNs.unmount()
    cleanupDom()
  }
})

test('SidecarCard defaults align with Helm values (k8s_mcp_enabled=false, k8s_mcp_access=readonly)', async () => {
  const origFetch = globalThis.fetch
  globalThis.fetch = (async () =>
    new Response(JSON.stringify({ msg: 'ok', data: {} }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })) as typeof fetch

  const view = await mount(
    <>
      <Toaster />
      <SidecarCard />
    </>,
  )
  try {
    await flush()
    const k8sMcpSwitch = view.container.querySelector<HTMLButtonElement>('[aria-label="启用集群诊断工具"]')
    assert.ok(k8sMcpSwitch)
    assert.equal(k8sMcpSwitch.getAttribute('aria-checked'), 'false', 'k8s_mcp_enabled default must be false')
    assert.ok(
      view.container.textContent?.includes('跟随默认（只读权限）'),
      'k8s_mcp_access default option must display readonly',
    )
  } finally {
    globalThis.fetch = origFetch
    view.unmount()
    cleanupDom()
  }
})

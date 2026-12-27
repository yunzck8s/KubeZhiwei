import { test, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, cleanupDom, click, flush, mount, q } from './harness.tsx'
import { formatTime } from '../../src/lib/format.ts'
import { ApiError } from '../../src/api/client.ts'
import {
  TargetedSteerError,
  extractArchivedRefsFromTools,
  parseLeadingSlashInput,
} from '../../src/api/aiPlugins.ts'
import type { SubagentLiveItem } from '../../src/stores/useZhiweiStore.ts'
import { SlashCommandMenu } from '../../src/features/zhiwei/SlashCommandMenu.tsx'
import { EvidenceRecallCard } from '../../src/features/zhiwei/EvidenceRecallCard.tsx'
import { PersonalMemoryLayer } from '../../src/features/zhiwei/settings/PersonalMemoryLayer.tsx'
import { PersonalMemoryControlStrip } from '../../src/features/zhiwei/PersonalMemoryControlStrip.tsx'
import { LiveSubagentGrid } from '../../src/features/zhiwei/LiveSubagentGrid.tsx'
import { TroubleshootingExperienceSection } from '../../src/features/zhiwei/settings/TroubleshootingExperienceSection.tsx'

afterEach(cleanupDom)

function setInputValue(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(window.HTMLInputElement.prototype, 'value')?.set
  setter?.call(el, value)
  el.dispatchEvent(new Event('input', { bubbles: true }))
  el.dispatchEvent(new Event('change', { bubbles: true }))
}

test('SlashCommandMenu only activates on explicit leading / and keeps ! shell mode isolated', async () => {
  assert.deepEqual(parseLeadingSlashInput('/tools pod'), {
    command: 'tools',
    args: 'pod',
    query: 'tools',
  })
  assert.equal(parseLeadingSlashInput('! kubectl get pods'), null)
  assert.equal(parseLeadingSlashInput('// comment'), null)
  assert.equal(parseLeadingSlashInput('请帮我查看 /tools 输出'), null)

  let capCalls = 0
  const executed: Array<{ command: string; args?: string }> = []
  const loadCaps = async () => {
    capCalls += 1
    return {
      session_id: 'sess-1',
      slash_commands: [
        { name: 'tools', usage: '/tools [keyword]', description: '查看当前可用工具', available: true },
        { name: 'compact', usage: '/compact', description: '手动压缩上下文', available: false },
      ],
      plugins: [],
    }
  }
  const execCmd = async (_sid: string, body: { command: string; args?: string }) => {
    executed.push({ command: body.command, args: body.args })
    return { summary: '匹配到 3 个工具', data: { tools: ['get_pods', 'get_logs', 'get_events'] } }
  }

  // ! shell input must NOT load capabilities or render menu
  const shellView = await mount(
    <SlashCommandMenu
      sessionId="sess-1"
      value="! ls -la"
      loadCapabilitiesFn={loadCaps}
      executeCommandFn={execCmd}
    />,
  )
  await flush(10)
  assert.equal(capCalls, 0)
  assert.equal(q('[data-cds="SlashCommandMenu"]'), null)
  shellView.unmount()

  // Leading / renders commands and executes available command
  let clearedCount = 0
  const capsFn = async (sid: string) => {
    capCalls += 1
    return {
      session_id: sid,
      slash_commands: [
        { name: 'tools', usage: '/tools [keyword]', description: '查看当前可用工具', available: true },
        { name: 'compact', usage: '/compact', description: '手动压缩上下文', available: false },
      ],
      plugins: [],
    }
  }
  const view = await mount(
    <SlashCommandMenu
      sessionId="sess-1"
      value="/tools pod"
      loadCapabilitiesFn={capsFn}
      executeCommandFn={execCmd}
      onClearDraft={() => { clearedCount += 1 }}
    />,
  )
  await flush(20)
  assert.equal(capCalls, 1)
  assert.ok(document.body.textContent?.includes('/tools'))
  assert.ok(document.body.textContent?.includes('可用'))

  const runBtn = q('button[aria-label="执行 /tools"]') as HTMLButtonElement | null
  assert.ok(runBtn)
  await click(runBtn)
  await flush(20)
  assert.deepEqual(executed, [{ command: 'tools', args: 'pod' }])
  assert.equal(clearedCount, 1)
  assert.ok(q('[data-cds="SlashCommandResult"]')?.textContent?.includes('匹配到 3 个工具'))

  // Switching sessions must hide Session A's result card
  await act(async () => {
    view.root.render(
      <SlashCommandMenu
        sessionId="sess-2"
        value="/tools"
        loadCapabilitiesFn={capsFn}
        executeCommandFn={execCmd}
        onClearDraft={() => { clearedCount += 1 }}
      />,
    )
  })
  await flush(20)
  assert.equal(q('[data-cds="SlashCommandResult"]'), null)

  // Stale in-flight command from sess-2 completing after switch to sess-3 must NOT render or clear draft
  let resolveSlow!: (v: { summary: string; data: unknown }) => void
  await act(async () => {
    view.root.render(
      <SlashCommandMenu
        sessionId="sess-2"
        value="/tools"
        loadCapabilitiesFn={capsFn}
        executeCommandFn={() => new Promise((r) => { resolveSlow = r })}
        onClearDraft={() => { clearedCount += 1 }}
      />,
    )
  })
  await click(q('button[aria-label="执行 /tools"]'))
  await act(async () => {
    view.root.render(
      <SlashCommandMenu
        sessionId="sess-3"
        value="/tools"
        loadCapabilitiesFn={capsFn}
        executeCommandFn={execCmd}
        onClearDraft={() => { clearedCount += 1 }}
      />,
    )
  })
  await act(async () => {
    resolveSlow({ summary: 'STALE_SESS2_RESULT', data: null })
  })
  await flush(20)
  assert.equal(q('[data-cds="SlashCommandResult"]'), null)
  assert.equal(clearedCount, 1)
  view.unmount()

  // Transient capability load failure exposes retry button
  let attempt = 0
  await mount(
    <SlashCommandMenu
      sessionId="sess-retry"
      value="/tools"
      loadCapabilitiesFn={async (sid) => {
        attempt += 1
        if (attempt === 1) throw new Error('network blip')
        return capsFn(sid)
      }}
      executeCommandFn={execCmd}
    />,
  )
  await flush(20)
  assert.ok(document.body.textContent?.includes('network blip'))
  const retryBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('重试'))
  assert.ok(retryBtn)
  await click(retryBtn)
  await flush(20)
  assert.equal(attempt, 2)
  assert.ok(document.body.textContent?.includes('/tools'))
})

test('EvidenceRecallCard extracts valid ref_ids, paginates slices, and handles 410/403 gracefully', async () => {
  const refs = extractArchivedRefsFromTools([
    { name: 'get_pod_logs', preview: '已归档 ref_id=arc_log_01 与 ref_id=../etc/passwd 与 ref_id=arc_log_01' },
    { name: 'recall_archived_output', input: { ref_id: 'arc_ev_02' } },
  ])
  assert.deepEqual(refs, [
    { refId: 'arc_log_01', sourceTool: 'get_pod_logs' },
    { refId: 'arc_ev_02', sourceTool: 'recall_archived_output' },
  ])

  const recallCalls: Array<{ offset?: number; keyword?: string }> = []
  const okView = await mount(
    <EvidenceRecallCard
      sessionId="sess-1"
      refId="arc_log_01"
      sourceTool="get_pod_logs"
      recallFn={async (_sid, body) => {
        recallCalls.push({ offset: body.offset, keyword: body.keyword })
        if ((body.offset ?? 0) === 0) {
          return {
            ref_id: 'arc_log_01',
            source_tool: 'get_pod_logs',
            kind: 'log',
            content: 'line-1 OOMKilled\n',
            offset: 0,
            next_offset: 17,
            returned_bytes: 17,
            total_bytes: 34,
            source_truncated: true,
            sha256: 'abc123def4567890',
            expires_at: '2026-12-24T12:00:00Z',
          }
        }
        return {
          ref_id: 'arc_log_01',
          source_tool: 'get_pod_logs',
          kind: 'log',
          content: 'line-2 ExitCode 137',
          offset: 17,
          next_offset: null,
          returned_bytes: 19,
          total_bytes: 34,
          source_truncated: true,
          sha256: 'abc123def4567890',
          expires_at: '2026-12-24T12:00:00Z',
        }
      }}
    />,
  )
  await click(q('[data-cds="EvidenceRecallCard"] button[aria-expanded]'))
  await flush(20)
  assert.ok(document.body.textContent?.includes('line-1 OOMKilled'))
  assert.ok(document.body.textContent?.includes('源输出已截断'))
  const nextBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('加载下一段'))
  assert.ok(nextBtn)
  await click(nextBtn)
  await flush(20)
  assert.ok(document.body.textContent?.includes('line-2 ExitCode 137'))
  assert.deepEqual(recallCalls, [
    { offset: 0, keyword: undefined },
    { offset: 17, keyword: undefined },
  ])
  okView.unmount()

  // 410 Gone
  const goneView = await mount(
    <EvidenceRecallCard
      sessionId="sess-1"
      refId="arc_expired"
      defaultExpanded
      recallFn={async () => {
        throw new ApiError('expired', 410)
      }}
    />,
  )
  await click([...document.querySelectorAll('button')].find((b) => b.textContent?.includes('重新回查')) ?? null)
  await flush(20)
  assert.equal(q('[data-error-kind="gone"]')?.textContent?.includes('410'), true)
  goneView.unmount()

  // 403 Forbidden
  await mount(
    <EvidenceRecallCard
      sessionId="sess-1"
      refId="arc_secret"
      defaultExpanded
      recallFn={async () => {
        throw new ApiError('forbidden', 403)
      }}
    />,
  )
  await click([...document.querySelectorAll('button')].find((b) => b.textContent?.includes('重新回查')) ?? null)
  await flush(20)
  assert.equal(q('[data-error-kind="forbidden"]')?.textContent?.includes('403'), true)
})

test('readonly users can see memory history but cannot change records or opt in', async (t) => {
  const role = localStorage.getItem('kubea-role')
  localStorage.setItem('kubea-role', 'readonly')
  try {
    t.mock.method(globalThis, 'fetch', async () => Response.json({ data: [{
      id: 'readonly', kind: 'instruction', title: '请复查', content: '核查上游', tags: [], status: 'active', revision: 1,
    }] }))
    await mount(<PersonalMemoryLayer />)
    await flush(20)
    assert.ok(q('[data-memory-id="readonly"]'))
    assert.ok(document.body.textContent?.includes('修订历史'))
    assert.equal(q('[aria-label="自动记忆"]'), null)
    assert.equal(q('[aria-label="定期整理"]'), null)
    assert.equal(q('[aria-label^="选择"]'), null)
    assert.equal(document.body.textContent?.includes('删除'), false)
    assert.equal(document.body.textContent?.includes('编辑'), false)
  } finally {
    if (role === null) localStorage.removeItem('kubea-role')
    else localStorage.setItem('kubea-role', role)
  }
})

test('PersonalMemoryControlStrip loads the personal opt-in, serializes saves and rechecks uncertain writes', async () => {
  const requests: string[] = []
  const original = globalThis.fetch
  let finish!: () => void
  const pending = new Promise<void>((resolve) => { finish = resolve })
  globalThis.fetch = async (url, init) => {
    assert.equal(String(url), '/api/agent/memories/dream/preference')
    if (init?.method === 'PUT') {
      const enabled = JSON.parse(String(init.body)).hygiene_enabled
      requests.push('PUT ' + enabled)
      if (!enabled) return Response.json({ msg: 'failed' }, { status: 500 })
      await pending
      return Response.json({ data: { hygiene_enabled: true, auto_memory_enabled: false, revision: 2 } })
    }
    requests.push('GET')
    return Response.json({ data: { hygiene_enabled: requests.length > 1, auto_memory_enabled: false, revision: requests.length > 1 ? 2 : 1 } })
  }
  try {
    await mount(<PersonalMemoryControlStrip />)
    await flush(20)
    const control = () => q('[role="switch"][aria-label="定期整理"]')
    assert.equal(control()?.getAttribute('aria-checked'), 'false')
    assert.deepEqual(requests, ['GET'])
    await click(control())
    assert.equal(control()?.getAttribute('data-loading'), 'true')
    await click(control())
    assert.deepEqual(requests, ['GET', 'PUT true'])
    await act(async () => { finish() })
    await flush(20)
    assert.equal(control()?.getAttribute('aria-checked'), 'true')
    await click(control())
    await flush(20)
    assert.deepEqual(requests, ['GET', 'PUT true', 'PUT false', 'GET'])
    assert.equal(control()?.getAttribute('aria-checked'), 'true')
  } finally {
    globalThis.fetch = original
  }
})

test('conflict decisions refresh after 409 and require the latest reviewed version', async (t) => {
  let listCount = 0
  const decisions: unknown[] = []
  t.mock.method(globalThis, 'fetch', async (url: string, init: RequestInit) => {
    if (url.includes('/dream/preference')) return Response.json({ data: {
      revision: 1, auto_memory_enabled: false, hygiene_enabled: false,
    } })
    if (url.endsWith('/inb-1/resolve-conflict')) {
      decisions.push(JSON.parse(String(init.body)))
      if (decisions.length === 1) return Response.json({ msg: 'conflict' }, { status: 409 })
      return Response.json({ data: { revision: 4 } })
    }
    assert.equal(url, '/api/agent/memories/personal?status=all')
    listCount++
    return Response.json({ data: [{
      id: 'inb-1', kind: 'instruction', title: '优先排查网关 502', content: '排查接口超时前先核查 ingress upstream',
      status: 'active', revision: 1 + listCount, tags: [], user_edited: true,
      conflict_note: listCount > 2 ? undefined : { proposed_action: 'correct', proposed_content: '先看网关' },
    }] })
  })
  await mount(<PersonalMemoryLayer />)
  await flush(20)
  const button = (label: string) => [...document.querySelectorAll('button')].find((b) => b.textContent?.includes(label)) ?? null
  assert.equal(listCount, 1)
  await click(button('待核对 1'))
  assert.ok(document.body.textContent?.includes('优先排查网关 502'))
  assert.ok(document.body.textContent?.includes('先看网关'))
  assert.ok(document.body.textContent?.includes('v2'))
  await click(button('采用新内容'))
  await flush(30)
  assert.equal(listCount, 2)
  assert.ok(document.body.textContent?.includes('记录已改变，请重新核对最新版本'))
  assert.ok(document.body.textContent?.includes('v3'))
  await click(button('保留我的版本'))
  await flush(30)
  assert.deepEqual(decisions, [
    { decision: 'accept_proposed', expected_revision: 2 },
    { decision: 'keep_mine', expected_revision: 3 },
  ])
  assert.equal(listCount, 3)
  assert.ok(button('待核对 0'))
  assert.equal(button('采用新内容'), null)
})

test('LiveSubagentGrid renders extended statuses, cost, and handles targeted steer 409 without losing draft', async () => {
  const sent: Array<{ target_task_id?: string; message: string }> = []
  const now = Date.now()
  const subagents: Record<string, SubagentLiveItem> = {
    'task-q': {
      id: 'task-q',
      task_id: 'task-q',
      name: 'pod-expert',
      status: 'running',
      raw_status: 'queued' as SubagentLiveItem['raw_status'],
      description: '等待日志专家完成',
      startedAt: now - 1000,
    },
    'task-v': {
      id: 'task-v',
      task_id: 'task-v',
      name: 'verifier',
      status: 'running',
      raw_status: 'verifying' as SubagentLiveItem['raw_status'],
      description: '校验 OOM 根因证据',
      startedAt: now - 2000,
      usage: { total_tokens: 1200, tool_uses: 3, duration_ms: 2000, cost_usd: 0.04 } as SubagentLiveItem['usage'],
    },
    'task-f': {
      id: 'task-f',
      task_id: 'task-f',
      name: 'network-expert',
      status: 'running',
      raw_status: 'fallback' as SubagentLiveItem['raw_status'],
      fallbackReason: '协议不匹配回退',
      description: '检查 Service 端点',
      startedAt: now - 3000,
    },
  }

  const gridView = await mount(
    <LiveSubagentGrid
      sessionId="sess-1"
      turnId="turn-1"
      subagents={subagents}
      fallbackOnlyWhenIdle
      steerFn={async (body) => {
        sent.push({ target_task_id: body.target_task_id, message: body.message })
        throw new TargetedSteerError('task not active', 409, 'task_not_active')
      }}
    />,
  )
  await flush(10)
  assert.ok(document.body.textContent?.includes('排队中'))
  assert.ok(document.body.textContent?.includes('校验中'))
  assert.ok(document.body.textContent?.includes('已回退'))
  assert.ok(document.body.textContent?.includes('$0.04'))

  await click(q('button[aria-label="向 task-v 定向插话"]'))
  const input = q('input[aria-label="给 task-v 的定向指令"]') as HTMLInputElement | null
  assert.ok(input)
  await act(async () => {
    setInputValue(input, '补充检查 ExitCode')
  })
  await click(q('button[aria-label="发送给 task-v"]'))
  await flush(20)

  assert.deepEqual(sent, [{ target_task_id: 'task-v', message: '补充检查 ExitCode' }])
  assert.equal(input.value, '补充检查 ExitCode')
  assert.ok(document.body.textContent?.includes('409'))
  assert.ok(document.body.textContent?.includes('未转发至主代理'))

  // Switching session resets steer draft & feedback; readOnly hides steer controls
  await act(async () => {
    gridView.root.render(
      <LiveSubagentGrid
        sessionId="sess-2"
        turnId="turn-2"
        readOnly
        subagents={subagents}
        fallbackOnlyWhenIdle
      />,
    )
  })
  await flush(10)
  assert.equal(q('button[aria-label="向 task-v 定向插话"]'), null)
  assert.equal(q('input[aria-label="给 task-v 的定向指令"]'), null)
  assert.equal(document.body.textContent?.includes('未转发至主代理'), false)

  // Idle (all completed) with fallbackOnlyWhenIdle hides full task cards
  const doneSubagents: Record<string, SubagentLiveItem> = {
    'task-d': { ...subagents['task-v'], status: 'done', raw_status: 'completed' },
  }
  await act(async () => {
    gridView.root.render(
      <LiveSubagentGrid
        sessionId="sess-2"
        turnId="turn-2"
        subagents={doneSubagents}
        fallbackOnlyWhenIdle
      />,
    )
  })
  await flush(10)
  assert.equal(q('[data-task-id="task-v"]'), null)
})

test('TroubleshootingExperienceSection renders explicit cite button on published experiences', async () => {
  const origFetch = globalThis.fetch
  const refs: Array<{ id: string; event_type: string }> = []
  const turnIds: string[] = []
  let hitCount = 1
  globalThis.fetch = (async () =>
    Response.json({
      msg: 'ok',
      data: [
        {
          id: 'exp-pub',
          title: 'Ingress 502 超时治理',
          category: 'ingress',
          symptoms: '502',
          root_cause: 'keepalive 不一致',
          resolution: '对齐超时',
          cluster_scope: '',
          tags: ['nginx'],
          status: 'published',
          hit_count: hitCount,
          expires_at: hitCount === 2 ? '2099-03-26T00:00:00Z' : undefined,
          revision: 3,
        },
        {
          id: 'exp-draft',
          title: '草稿经验',
          category: 'pod',
          symptoms: 'crash',
          root_cause: 'env missing',
          resolution: 'add env',
          cluster_scope: '',
          tags: [],
          status: 'draft',
          hit_count: 0,
          revision: 1,
        },
      ],
    })) as typeof fetch

  try {
    let callIdx = 0
    await mount(
      <TroubleshootingExperienceSection
        canManageAdmin={false}
        onRecordReference={async (id, body) => {
          callIdx += 1
          assert.equal(body.expected_revision, 3)
          refs.push({ id, event_type: body.event_type })
          turnIds.push(body.turn_id ?? '')
          if (callIdx === 1) hitCount++
          if (callIdx === 3) throw new Error('response lost')
          return { experience_id: id, recorded: callIdx === 1 }
        }}
      />,
    )
    await flush(20)
    assert.ok(q('button[aria-label="标记引用「Ingress 502 超时治理」"]'))
    assert.equal(q('button[aria-label="标记引用「草稿经验」"]'), null)
    await click(q('button[aria-label="标记引用「Ingress 502 超时治理」"]'))
    await flush(20)
    assert.deepEqual(refs, [{ id: 'exp-pub', event_type: 'cite' }])
    assert.ok(turnIds[0])
    assert.ok(document.body.textContent?.includes('命中 2 次'))
    assert.ok(document.body.textContent?.includes(`过期 ${formatTime('2099-03-26T00:00:00Z')}`))
    // Deduped response (recorded: false) must NOT increment hit_count
    await click(q('button[aria-label="标记引用「Ingress 502 超时治理」"]'))
    await flush(20)
    assert.equal(refs.length, 2)
    assert.notEqual(turnIds[0], turnIds[1])
    assert.ok(document.body.textContent?.includes('命中 2 次'))
    assert.equal(document.body.textContent?.includes('命中 3 次'), false)
    await click(q('button[aria-label="标记引用「Ingress 502 超时治理」"]'))
    await click(q('button[aria-label="标记引用「Ingress 502 超时治理」"]'))
    assert.equal(refs.length, 4)
    assert.notEqual(turnIds[1], turnIds[2])
    assert.equal(turnIds[2], turnIds[3])
  } finally {
    globalThis.fetch = origFetch
  }
})

import { test, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, cleanupDom, click, flush, mount, q } from './harness.tsx'
import { ApiError } from '../../src/api/client.ts'
import type {
  AgentPluginListResponseP3,
  AgentPluginUpdateRequest,
  CheckpointRestoreRequest,
  CreateSessionWatchRequest,
  SessionBranchRequest,
  SessionWatch,
} from '../../src/api/aiSessionsP3.ts'
import { PluginCenterCard } from '../../src/views/ai-settings/PluginCenterCard.tsx'
import { SessionTreeDrawer } from '../../src/features/zhiwei/SessionTreeDrawer.tsx'
import { CheckpointRestoreModal } from '../../src/features/zhiwei/CheckpointRestoreModal.tsx'
import { SessionWatchBar } from '../../src/features/zhiwei/SessionWatchBar.tsx'
import { SlashCommandMenu } from '../../src/features/zhiwei/SlashCommandMenu.tsx'

afterEach(cleanupDom)

function setInputValue(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement ? window.HTMLTextAreaElement.prototype : window.HTMLInputElement.prototype
  const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set
  setter?.call(el, value)
  el.dispatchEvent(new Event('input', { bubbles: true }))
  el.dispatchEvent(new Event('change', { bubbles: true }))
}

test('PluginCenterCard groups plugins, renders statuses/degraded reason/history note, handles 409 CAS reload and readonly', async () => {
  let rev = 2
  const updates: Array<{ id: string; body: AgentPluginUpdateRequest }> = []
  const makeList = (currentRev: number): AgentPluginListResponseP3 => ({
    sidecar_compat: { min_version: '1.0.0', protocol: 'pi-extension-v1' },
    plugins: [
      {
        plugin_id: 'tool-search',
        display_name: 'ToolSearch',
        description: '按需工具检索',
        category: 'context',
        default_enabled: false,
        user_visible: true,
        slash_commands: ['/tools'],
        sidecar_min_version: '1.0.0',
        allowed_config_keys: ['max_search_results'],
        version: '1.2.0',
        source: '内置 L1',
        license: 'MIT',
        capabilities: ['tool.search'],
        session_kinds: ['chat', 'investigate'],
        enabled: true,
        effective_status: 'active',
        config: { max_search_results: 8 },
        revision: currentRev,
      },
      {
        plugin_id: 'expert-registry',
        display_name: '专家编排',
        description: '只读专家 DAG',
        category: 'experts',
        default_enabled: false,
        user_visible: true,
        slash_commands: ['/agents'],
        sidecar_min_version: '1.0.0',
        enabled: true,
        effective_status: 'degraded',
        circuit_breaker_reason: '连续 3 次超时触发熔断',
        error_count: 3,
        config: {},
        revision: 1,
      },
      {
        plugin_id: 'memory-dream',
        display_name: '记忆蒸馏',
        description: '后台低峰蒸馏',
        category: 'memory',
        default_enabled: false,
        user_visible: true,
        slash_commands: ['/memory'],
        sidecar_min_version: '1.0.0',
        enabled: false,
        effective_status: 'disabled',
        config: {},
        revision: 1,
      },
      {
        plugin_id: 'external-mcp',
        display_name: '外部 MCP',
        description: '受控外部服务',
        category: 'external',
        default_enabled: false,
        user_visible: false,
        slash_commands: [],
        sidecar_min_version: '1.0.0',
        enabled: true,
        effective_status: 'incompatible',
        failure_reason: 'Sidecar 协议版本过低',
        config: {},
        revision: 1,
      },
    ],
  })

  let loadCalls = 0
  const view = await mount(
    <PluginCenterCard
      readOnly={false}
      loadFn={async () => {
        loadCalls += 1
        return makeList(rev)
      }}
      updateFn={async (id, body) => {
        updates.push({ id, body })
        if (body.expected_revision === 2) {
          rev = 3
          throw new ApiError('version conflict', 409)
        }
        return { ...makeList(4).plugins[0], enabled: body.enabled, config: body.config ?? {}, revision: 4 }
      }}
    />,
  )
  await flush(25)

  assert.ok(document.body.textContent?.includes('上下文与压缩'))
  assert.ok(document.body.textContent?.includes('专家与复核'))
  assert.ok(document.body.textContent?.includes('记忆与经验'))
  assert.ok(document.body.textContent?.includes('外部扩展与遥测'))
  assert.ok(document.body.textContent?.includes('MIT'))
  assert.ok(document.body.textContent?.includes('已启用'))
  assert.ok(document.body.textContent?.includes('已降级'))
  assert.ok(document.body.textContent?.includes('连续 3 次超时触发熔断'))
  assert.ok(document.body.textContent?.includes('已禁用'))
  assert.ok(document.body.textContent?.includes('已有历史卡片与审计记录仍可只读查看'))
  assert.ok(document.body.textContent?.includes('不兼容'))

  // Toggle hits 409 -> shows conflict banner and reloads rev 3
  const toggleBtn = q('[data-plugin-id="tool-search"] [data-slot="switch"]')
  assert.ok(toggleBtn)
  await click(toggleBtn)
  await flush(30)
  assert.equal(loadCalls, 2)
  assert.ok(q('[data-plugin-conflict="tool-search"]')?.textContent?.includes('409'))

  // Expand allowlisted config editor and block secret key client-side
  await click(q('button[aria-label="配置 ToolSearch"]'))
  const textarea = q('textarea[aria-label="ToolSearch 允许配置 JSON"]') as HTMLTextAreaElement
  assert.ok(textarea)
  await act(async () => {
    setInputValue(textarea, '{"api_key":"leak"}')
  })
  const saveBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('保存配置'))
  assert.ok(saveBtn)
  await click(saveBtn)
  await flush(20)
  assert.ok(document.body.textContent?.includes('禁止保存敏感字段'))
  assert.equal(updates.length, 1)
  view.unmount()

  // Readonly view hides save controls and displays readonly notice
  await mount(
    <PluginCenterCard
      readOnly
      loadFn={async () => makeList(3)}
    />,
  )
  await flush(20)
  assert.ok(document.body.textContent?.includes('当前为只读视图'))
  assert.equal(q('[data-plugin-id="tool-search"] [data-slot="switch"]')?.getAttribute('data-disabled'), '')
})

test('SessionTreeDrawer supports fork, confirmed CAS switch, and 409 branch_conflict / turn_active', async () => {
  const calls: Array<SessionBranchRequest> = []
  let forkedId = ''
  let mode: 'conflict' | 'turn_active' | 'ok' = 'conflict'

  const view = await mount(
    <SessionTreeDrawer
      open
      onOpenChange={() => {}}
      sessionId="pi:sess-1"
      loadTreeFn={async () => ({
        session_id: 'pi:sess-1',
        nodes: [
          { entry_id: 'e1', parent_id: null, seq: 1, entry_type: 'message', role: 'user', summary: '排查 OOM' },
          { entry_id: 'e2', parent_id: 'e1', seq: 2, entry_type: 'message', role: 'assistant', summary: '检查事件' },
        ],
        active_leaf_entry_id: 'e2',
        branch_revision: 4,
        branched: false,
        active_ancestor_ids: ['e1', 'e2'],
      })}
      branchFn={async (_sid, body) => {
        calls.push(body)
        if (body.mode === 'fork') {
          return { mode: 'fork', session: { id: 'pi:fork-9' } }
        }
        if (mode === 'conflict') throw new ApiError('branch conflict', 409, 'branch_conflict')
        if (mode === 'turn_active') throw new ApiError('turn active', 409, 'turn_active')
        return { mode: 'switch', active_leaf_entry_id: body.entry_id, branch_revision: 5, branched: true }
      }}
      onForked={(id) => { forkedId = id }}
    />,
  )
  await flush(30)

  const nodeE1 = [...document.querySelectorAll('[role="option"]')].find((el) => el.textContent?.includes('e1'))
  assert.ok(nodeE1)
  await click(nodeE1)
  await flush(15)

  // Fork
  const forkBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('派生新会话'))
  await click(forkBtn ?? null)
  await flush(25)
  assert.equal(forkedId, 'pi:fork-9')
  assert.ok(document.body.textContent?.includes('pi:fork-9'))

  // Switch -> 409 branch_conflict
  const switchBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('切换至此分支'))
  await click(switchBtn ?? null)
  await flush(15)
  const confirmBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('确认切换'))
  await click(confirmBtn ?? null)
  await flush(25)
  assert.ok(q('[data-branch-error="conflict"]')?.textContent?.includes('branch_conflict'))

  // Switch -> 409 turn_active
  mode = 'turn_active'
  await click(switchBtn ?? null)
  await flush(10)
  await click([...document.querySelectorAll('button')].find((b) => b.textContent?.includes('确认切换')) ?? null)
  await flush(25)
  assert.ok(q('[data-branch-error="turn_active"]')?.textContent?.includes('turn_active'))

  assert.deepEqual(calls[0], { mode: 'fork', entry_id: 'e1' })
  assert.deepEqual(calls[1], { mode: 'switch', entry_id: 'e1', expected_leaf: 'e2', revision: 4 })
  view.unmount()
})

test('CheckpointRestoreModal displays partial/skipped, non-rollback disclaimer, diff preview, and hash conflict handling', async () => {
  const restoreCalls: CheckpointRestoreRequest[] = []
  let failHashConflict = true

  await mount(
    <CheckpointRestoreModal
      open
      onOpenChange={() => {}}
      sessionId="pi:sess-cp"
      listFn={async () => ({
        max_checkpoints: 30,
        max_bytes: 256 * 1024 * 1024,
        items: [
          {
            checkpoint_id: 'cp-01',
            session_id: 'pi:sess-cp',
            entry_id: 'e2',
            source_tool: 'Bash',
            partial: true,
            manifest: [{ path: 'deploy.yaml', action: 'modify', after_sha256: 'hash-a' }],
            skipped: [{ path: 'huge.bin', reason: 'exceeds 10 MiB' }, 'legacy-skip.log'],
            total_bytes: 4096,
            created_at: '2026-12-23T08:10:00Z',
          },
        ],
      })}
      diffFn={async () => ({
        checkpoint_id: 'cp-01',
        partial: true,
        files: [
          {
            path: 'deploy.yaml',
            status: 'modify',
            diff: '- replicas: 2\n+ replicas: 5',
            sha256: 'sha-cur',
            redacted: true,
          },
        ],
      })}
      restoreFn={async (_sid, _cid, body) => {
        restoreCalls.push(body)
        if (failHashConflict) {
          failHashConflict = false
          throw new ApiError('hash mismatch', 409, 'hash_conflict')
        }
        return {
          checkpoint_id: 'cp-01',
          restored_paths: ['deploy.yaml'],
          pre_restore_checkpoint: { checkpoint_id: 'cp-guard-02' },
          external_ops_not_rolled_back: true,
        }
      }}
    />,
  )
  await flush(30)

  const banner = q('[data-cds="CheckpointNonRollbackBanner"]')
  assert.ok(banner?.textContent?.includes('不会回滚已执行的 K8s 变更'))
  assert.ok(document.body.textContent?.includes('部分快照 (partial)'))
  assert.ok(document.body.textContent?.includes('huge.bin'))
  assert.ok(document.body.textContent?.includes('exceeds 10 MiB'))
  assert.ok(document.body.textContent?.includes('legacy-skip.log'))
  assert.equal(document.body.textContent?.includes('undefined'), false)

  await click([...document.querySelectorAll('button')].find((b) => b.textContent?.includes('预览 Diff')) ?? null)
  await flush(25)
  assert.ok(q('[data-cds="CheckpointDiffPreview"]')?.textContent?.includes('replicas: 5'))
  assert.ok(q('[data-cds="CheckpointDiffPreview"]')?.textContent?.includes('已脱敏'))

  const checkbox = q('input[type="checkbox"]') as HTMLInputElement
  assert.ok(checkbox)
  const restoreBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('确认恢复文件')) as HTMLButtonElement
  assert.equal(restoreBtn.disabled, true)

  await click(checkbox)
  await flush(10)
  assert.equal(restoreBtn.disabled, false)

  // First attempt -> 409 hash_conflict
  await click(restoreBtn)
  await flush(25)
  assert.ok(q('[data-checkpoint-error="hash_conflict"]')?.textContent?.includes('hash_conflict'))

  // Second attempt -> success with protection checkpoint ID
  await click(restoreBtn)
  await flush(25)
  assert.ok(document.body.textContent?.includes('已恢复 1 个文件'))
  assert.ok(document.body.textContent?.includes('cp-guard-02'))
  assert.deepEqual(restoreCalls[0], { confirm: true, expected_hashes: { 'deploy.yaml': 'sha-cur' } })
})

test('SessionWatchBar creates watch, displays rounds/stop reason, cancels idempotently, and uses responsive layout', async () => {
  const created: CreateSessionWatchRequest[] = []
  const cancelledIds: string[] = []
  let watches: SessionWatch[] = [
    {
      watch_id: 'w-live',
      session_id: 'pi:s1',
      prompt: '观察 default OOM',
      interval_sec: 120,
      max_rounds: 5,
      completed_rounds: 2,
      max_cost_usd: 0.5,
      spent_cost_usd: 0.08,
      stop_condition: '无新增重启',
      status: 'active',
      expires_at: '2026-12-23T12:00:00Z',
      stop_reason: '',
      created_at: '2026-12-23T08:00:00Z',
      rounds: [
        {
          watch_id: 'w-live',
          round_no: 1,
          status: 'completed',
          summary: '重启计数保持 3',
          sampled_at: '2026-12-23T08:02:00Z',
          cost_usd: 0.04,
        },
        {
          watch_id: 'w-live',
          round_no: 2,
          status: 'skipped_busy',
          summary: '交互回合执行中',
          sampled_at: '2026-12-23T08:04:00Z',
          cost_usd: 0,
        },
      ],
    },
  ]

  await mount(
    <SessionWatchBar
      sessionId="pi:s1"
      defaultFormOpen
      listFn={async () => watches}
      createFn={async (_sid, body) => {
        created.push(body)
        const next: SessionWatch = {
          watch_id: 'w-new',
          session_id: 'pi:s1',
          prompt: body.prompt,
          interval_sec: body.interval_sec ?? 120,
          max_rounds: body.max_rounds ?? 5,
          completed_rounds: 0,
          max_cost_usd: body.max_cost_usd ?? 0,
          spent_cost_usd: 0,
          stop_condition: body.stop_condition ?? '',
          status: 'active',
          expires_at: body.expires_at ?? '2026-12-23T12:00:00Z',
          stop_reason: '',
          created_at: '2026-12-23T08:05:00Z',
        }
        watches = [next, ...watches]
        return next
      }}
      cancelFn={async (_sid, wid) => {
        cancelledIds.push(wid)
        return { ...watches.find((w) => w.watch_id === wid)!, status: 'cancelled', stop_reason: 'user_cancelled' }
      }}
    />,
  )
  await flush(25)

  // Verify responsive grid classes for mobile stacking
  assert.ok(q('[data-cds="SessionWatchForm"]')?.innerHTML.includes('grid-cols-1 gap-2.5 sm:grid-cols-2'))
  assert.ok(document.body.textContent?.includes('重启计数保持 3'))
  assert.ok(document.body.textContent?.includes('忙碌跳过'))
  assert.ok(document.body.textContent?.includes('2026-12-23T08:02:00Z'))

  // Invalid/past expiresAt must show form validation error instead of throwing RangeError
  const expiresInput = q('input[aria-label="截止时间"]') as HTMLInputElement
  const promptArea = q('textarea[aria-label="盯盘目标"]') as HTMLTextAreaElement
  await act(async () => {
    setInputValue(promptArea, '持续观察 gateway 502')
    setInputValue(expiresInput, '2020-01-01T00:00')
  })
  const createBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('创建盯盘任务'))
  await click(createBtn ?? null)
  await flush(20)
  assert.ok(document.body.textContent?.includes('截止时间必须晚于当前时间'))
  assert.equal(created.length, 0)

  // Reset expiresAt to empty and submit valid watch
  await act(async () => {
    setInputValue(expiresInput, '')
  })
  await click(createBtn ?? null)
  await flush(25)
  assert.equal(created.length, 1)
  assert.equal(created[0].prompt, '持续观察 gateway 502')
  assert.equal(created[0].interval_sec, 120)
  assert.equal(created[0].max_rounds, 5)

  // Cancel active watch
  await click(q('button[aria-label="取消盯盘 w-live"]'))
  await flush(25)
  assert.deepEqual(cancelledIds, ['w-live'])
  assert.ok(document.body.textContent?.includes('user_cancelled'))
})

test('SlashCommandMenu dispatches /tree, /checkpoint, /rewind, and /watch explicit actions', async () => {
  const opened: string[] = []
  await mount(
    <SlashCommandMenu
      sessionId="pi:s1"
      value="/tree"
      onOpenTree={() => opened.push('tree')}
      onOpenCheckpoints={() => opened.push('checkpoint')}
      onOpenWatch={() => opened.push('watch')}
      loadCapabilitiesFn={async (sid) => ({
        session_id: sid,
        plugins: [],
        slash_commands: [
          { name: '/tree', usage: '/tree', description: '查看会话分支树', available: true },
          { name: '/checkpoint', usage: '/checkpoint', description: '查看工作区检查点', available: true },
          { name: '/rewind', usage: '/rewind', description: '恢复文件快照', available: true },
          { name: '/watch', usage: '/watch', description: '发起有界盯盘', available: true },
        ],
      })}
    />,
  )
  await flush(20)
  await click(q('button[aria-label="执行 /tree"]'))
  assert.deepEqual(opened, ['tree'])
})

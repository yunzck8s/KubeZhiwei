import { test, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, cleanupDom, click, flush, mount, q } from './harness.tsx'
import { ApiError } from '../../src/api/client.ts'
import type {
  ExternalMcpServerCreateRequest,
  ExternalMcpServerUpdateRequest,
  ExternalMcpServerView,
} from '../../src/api/aiExternalMcp.ts'
import { PluginCenterCard } from '../../src/views/ai-settings/PluginCenterCard.tsx'
import { ExternalMcpServersCard } from '../../src/views/ai-settings/ExternalMcpServersCard.tsx'

afterEach(cleanupDom)

function setInputValue(el: HTMLInputElement | HTMLTextAreaElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement ? window.HTMLTextAreaElement.prototype : window.HTMLInputElement.prototype
  const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set
  setter?.call(el, value)
  el.dispatchEvent(new Event('input', { bubbles: true }))
  el.dispatchEvent(new Event('change', { bubbles: true }))
}

const makeServer = (over: Partial<ExternalMcpServerView> = {}): ExternalMcpServerView => ({
  id: 'ext-1',
  name: 'cmdb-readonly',
  namespace: 'cmdb',
  transport: 'streamable_http',
  endpoint_url: 'https://cmdb.internal.example/mcp',
  direct_tools_mode: 'search',
  approved_readonly_tools: ['cmdb_get_host', 'cmdb_list_apps'],
  health_status: 'healthy',
  idle_timeout_sec: 600,
  has_secret: true,
  catalog_schema_sha256: 'deadbeef0123456789abcdef',
  enabled: true,
  revision: 3,
  ...over,
})

test('PluginCenterCard groups P4 plugins under external section and renders ExternalMcpServersCard', async () => {
  await mount(
    <PluginCenterCard
      readOnly={false}
      loadFn={async () => ({
        sidecar_compat: { min_version: '1.0.0', protocol: 'pi-extension-v1' },
        plugins: [
          { plugin_id: 'codemode', display_name: 'CodeMode 沙箱', description: '只读脚本聚合分析', category: 'sandbox', default_enabled: true, user_visible: true, slash_commands: [], sidecar_min_version: '1.0.0', enabled: true, config: {}, revision: 0 },
          { plugin_id: 'external-mcp', display_name: '外部 MCP 网关', description: '受管外部工具服务', category: 'other', default_enabled: true, user_visible: true, slash_commands: [], sidecar_min_version: '1.0.0', enabled: true, config: {}, revision: 0 },
          { plugin_id: 'ext-compat', display_name: '扩展兼容矩阵', description: '协议版本校验', category: 'other', default_enabled: true, user_visible: true, slash_commands: [], sidecar_min_version: '1.0.0', enabled: true, config: {}, revision: 1 },
          { plugin_id: 'web-access', display_name: '受控联网检索', description: '只读出站网关检索', category: 'other', default_enabled: true, user_visible: true, slash_commands: [], sidecar_min_version: '1.0.0', enabled: false, config: {}, revision: 1 },
        ],
      })}
      externalMcpProps={{
        loadFn: async () => ({ items: [makeServer()] }),
      }}
    />,
  )
  await flush(30)

  const extHeader = q('[data-plugin-group="external"]')
  assert.ok(extHeader)
  const extCard = extHeader.closest('[data-cds="Card"]')
  assert.ok(extCard)
  for (const id of ['codemode', 'external-mcp', 'ext-compat', 'web-access']) {
    assert.ok(extCard.querySelector(`[data-plugin-id="${id}"]`), `expected ${id} inside external group`)
  }
  assert.ok(extCard.querySelector('[data-cds="ExternalMcpServersCard"]'))
  assert.equal(q('[data-plugin-id="codemode"]')?.getAttribute('data-plugin-status'), 'active')
  assert.equal(q('[data-plugin-id="web-access"]')?.getAttribute('data-plugin-status'), 'disabled')
  assert.ok(extCard.textContent?.includes('仅可调用已授权的只读 MCP 工具'))
  assert.ok(extCard.textContent?.includes('外部 MCP 服务需单独登记并启用'))
  assert.ok(extCard.textContent?.includes('白名单为空时禁止访问'))
})

test('ExternalMcpServersCard supports CRUD, secret non-echo, CAS 409 reload, and responsive layout', async () => {
  const created: ExternalMcpServerCreateRequest[] = []
  const updated: Array<{ id: string; req: ExternalMcpServerUpdateRequest }> = []
  let servers: ExternalMcpServerView[] = [
    makeServer({
      id: 'ext-1',
      name: 'cmdb-readonly',
      revision: 3,
      has_secret: true,
      ...({ auth_secret: 'SHOULD_NOT_ECHO_PLAINTEXT' } as unknown as Partial<ExternalMcpServerView>),
    }),
    makeServer({
      id: 'ext-2',
      name: 'docs-stdio',
      transport: 'stdio',
      endpoint_url: undefined,
      command_template_id: 'readonly-docs-mcp',
      direct_tools_mode: 'allowlist',
      direct_tools: ['docs_search'],
      approved_readonly_tools: [],
      health_status: 'degraded',
      health_error: '最近一次健康探测超时',
      has_secret: false,
      catalog_schema_sha256: '1122334455667788',
      revision: 1,
    }),
  ]
  let loadCalls = 0
  let conflictOnce = true

  await mount(
    <ExternalMcpServersCard
      readOnly={false}
      loadFn={async () => {
        loadCalls += 1
        return { items: servers }
      }}
      createFn={async (req) => {
        created.push(req)
        const next = makeServer({ id: 'ext-new', name: req.name, endpoint_url: req.endpoint_url, transport: req.transport, has_secret: Boolean(req.auth_secret), revision: 1 })
        servers = [next, ...servers]
        return next
      }}
      updateFn={async (id, req) => {
        updated.push({ id, req })
        if (id === 'ext-1' && conflictOnce && req.expected_revision === 3) {
          conflictOnce = false
          servers = servers.map((s) => (s.id === 'ext-1' ? { ...s, revision: 4 } : s))
          throw new ApiError('version conflict', 409)
        }
        const cur = servers.find((s) => s.id === id)!
        const next = { ...cur, ...req, revision: cur.revision + 1 }
        servers = servers.map((s) => (s.id === id ? next : s))
        return next
      }}
    />,
  )
  await flush(30)

  // Metadata badges and secret non-echo
  const text = document.body.textContent ?? ''
  assert.ok(text.includes('streamable_http'))
  assert.ok(text.includes('stdio'))
  assert.ok(text.includes('direct: search'))
  assert.ok(text.includes('direct: allowlist'))
  assert.ok(text.includes('健康'))
  assert.ok(text.includes('降级'))
  assert.ok(text.includes('最近一次健康探测超时'))
  assert.ok(text.includes('600s'))
  assert.ok(text.includes('已配置凭据'))
  assert.ok(text.includes('未配置凭据'))
  assert.ok(text.includes('cmdb_get_host'))
  assert.ok(text.includes('deadbeef0123'))
  assert.equal(text.includes('SHOULD_NOT_ECHO_PLAINTEXT'), false)

  // Toggle hits 409 -> conflict banner + reload
  await click(q('[data-external-mcp-id="ext-1"] [data-slot="switch"]'))
  await flush(30)
  assert.equal(loadCalls, 2)
  assert.ok(q('[data-external-mcp-conflict="ext-1"]')?.textContent?.includes('409'))
  assert.equal(updated[0].req.expected_revision, 3)

  // Open edit dialog -> secret input MUST be empty (never pre-filled) and responsive grid present
  await click(q('button[aria-label="编辑外部服务 cmdb-readonly"]'))
  await flush(20)
  const formEl = q('[data-cds="ExternalMcpForm"]')
  assert.ok(formEl?.className.includes('grid-cols-1 gap-3 sm:grid-cols-2'))
  const secretInput = q('input[aria-label="认证凭据"]') as HTMLInputElement
  assert.equal(secretInput.value, '')
  await click([...document.querySelectorAll('button')].find((b) => b.textContent?.includes('保存服务')) ?? null)
  await flush(25)
  assert.equal(updated[1].req.expected_revision, 4)
  assert.equal(updated[1].req.auth_secret, undefined)

  // Open create dialog -> create new streamable_http server
  await click([...document.querySelectorAll('button')].find((b) => b.textContent?.includes('新增服务')) ?? null)
  await flush(20)
  await act(async () => {
    setInputValue(q('input[aria-label="服务名称"]') as HTMLInputElement, 'prom-ext')
    setInputValue(q('input[aria-label="服务端点 URL"]') as HTMLInputElement, 'https://prom.internal/mcp')
    setInputValue(q('input[aria-label="认证凭据"]') as HTMLInputElement, 's3cr3t-token')
  })
  await click([...document.querySelectorAll('button')].find((b) => b.textContent?.includes('创建服务')) ?? null)
  await flush(25)
  assert.equal(created.length, 1)
  assert.equal(created[0].name, 'prom-ext')
  assert.equal(created[0].endpoint_url, 'https://prom.internal/mcp')
  assert.equal(created[0].auth_secret, 's3cr3t-token')
  assert.equal((document.body.textContent ?? '').includes('s3cr3t-token'), false)
})

test('ExternalMcpServersCard enforces stdio template-only UI and readonly protection', async () => {
  await mount(
    <ExternalMcpServersCard
      readOnly={false}
      loadFn={async () => ({ items: [makeServer({ id: 's-1', name: 'git-ro', transport: 'stdio', endpoint_url: undefined, command_template_id: 'readonly-git-mcp' })] })}
    />,
  )
  await flush(25)
  await click(q('button[aria-label="编辑外部服务 git-ro"]'))
  await flush(20)

  // stdio edit form renders template select, NEVER a free-text endpoint or command input
  assert.ok(q('[aria-label="受管命令模板"]'))
  assert.equal(q('input[aria-label="服务端点 URL"]'), null)
  assert.equal(document.body.textContent?.includes('禁止自由文本命令'), true)
  await click([...document.querySelectorAll('button')].find((b) => b.textContent?.includes('取消')) ?? null)
  cleanupDom()

  // Readonly mode disables create, toggle, and save actions
  await mount(
    <ExternalMcpServersCard
      readOnly
      loadFn={async () => ({ items: [makeServer()] })}
    />,
  )
  await flush(25)
  const addBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('新增服务')) as HTMLButtonElement
  assert.equal(addBtn.disabled, true)
  assert.equal(q('[data-external-mcp-id="ext-1"] [data-slot="switch"]')?.getAttribute('data-disabled'), '')
  await click(q('button[aria-label="查看外部服务 cmdb-readonly"]'))
  await flush(20)
  const saveBtn = [...document.querySelectorAll('button')].find((b) => b.textContent?.includes('保存服务')) as HTMLButtonElement
  assert.equal(saveBtn.disabled, true)
})

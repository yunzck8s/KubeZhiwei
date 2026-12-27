import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { registerHooks } from 'node:module'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import type { ChartDefaultLocation, NginxGatewayConfigSpec, NginxSiteConfig, NginxUpstreamConfig } from '../src/api/nginxGateway.ts'

registerHooks({
  resolve(specifier, context, nextResolve) {
    if (specifier === './client' && context.parentURL?.endsWith('/nginxGateway.ts')) {
      return { url: 'stub://nginx-client', shortCircuit: true }
    }
    if (specifier === './k8s' && context.parentURL?.endsWith('/nginxGateway.ts')) {
      return { url: 'stub://nginx-k8s', shortCircuit: true }
    }
    return nextResolve(specifier, context)
  },
  load(url, context, nextLoad) {
    if (url === 'stub://nginx-client') {
      return {
        format: 'module',
        source: 'export const apiGet = async () => null; export const apiSend = async () => null;',
        shortCircuit: true,
      }
    }
    if (url === 'stub://nginx-k8s') {
      return { format: 'module', source: 'export {};', shortCircuit: true }
    }
    return nextLoad(url, context)
  },
})

const { formatSitePortsSummary, isGatewayConfigDirty, materializeDefaultLocations } = await import(
  '../src/api/nginxGateway.ts'
)
const { buildNewLocationDraft, headersToRows, rowsToHeaders } = await import(
  '../src/views/nginx-gateway/locationDraft.ts'
)

const __dirname = dirname(fileURLToPath(import.meta.url))
const WEB_ROOT = resolve(__dirname, '..')

function sampleSite(overrides: Partial<NginxSiteConfig> = {}): NginxSiteConfig {
  return {
    name: 'portal',
    enabled: true,
    default_locations: true,
    http: { enabled: true, port: 80, node_port: 30080 },
    https: { enabled: true, port: 443, node_port: 30443, secret_name: 'portal-tls' },
    locations: [],
    ...overrides,
  }
}

const sampleUpstreams: NginxUpstreamConfig[] = [
  { name: 'backend', service: 'default', namespace: 'default', port: 8080 },
  { name: 'onlyoffice', service: 'onlyoffice', namespace: 'default', port: 80 },
]

// 与实机 default.conf 等价的 Chart 默认模板（后端 chart_default_locations 下发形态）：
// 实机 /healthz 与 /office-config/ 均为默认前缀匹配（无 = / ^~ 修饰符），office 保留 proxy_buffering off。
const chartDefaults: ChartDefaultLocation[] = [
  {
    rule: { path: '/healthz', modifier: '', target_type: 'return', return_code: 200, return_body: 'ok' },
    raw: 'location /healthz { return 200 "ok"; }',
  },
  {
    rule: {
      path: '/',
      modifier: '',
      target_type: 'upstream',
      upstream_name: 'backend',
      websocket: true,
      client_max_body_size: '1024m',
      proxy_connect_timeout: '30s',
      proxy_send_timeout: '30s',
      proxy_read_timeout: '120s',
      proxy_set_headers: { Host: '$host', 'X-Real-IP': '$remote_addr' },
      extra_directives: 'add_header Access-Control-Allow-Origin *;\nproxy_max_temp_file_size 0;',
    },
    raw: 'location / {\n  proxy_pass http://backend;\n  add_header Access-Control-Allow-Origin *;\n}',
  },
  {
    rule: {
      path: '/office-config/',
      modifier: '',
      target_type: 'upstream',
      upstream_name: 'onlyoffice',
      proxy_pass_path: '/',
      websocket: true,
      buffering: false,
      client_max_body_size: '1024m',
      proxy_set_headers: { 'X-Forwarded-For': '$proxy_add_x_forwarded_for' },
    },
    raw: 'location /office-config/ {\n  proxy_pass http://onlyoffice/;\n  proxy_buffering off;\n}',
  },
]

test('formatSitePortsSummary formats NodePort and ClusterIP ports accurately', () => {
  const site = sampleSite()
  assert.equal(formatSitePortsSummary(site, 'NodePort'), 'HTTP :80 (NP 30080) · HTTPS :443 (NP 30443)')
  assert.equal(formatSitePortsSummary(site, 'ClusterIP'), 'HTTP :80 · HTTPS :443')
  assert.equal(
    formatSitePortsSummary(sampleSite({ http: { enabled: false, port: 80 }, https: { enabled: false, port: 443 } })),
    '未启用监听端口',
  )
})

test('materializeDefaultLocations takes over Chart defaults losslessly without overwriting existing rules', () => {
  const custom: NginxSiteConfig = sampleSite({
    locations: [
      { path: '/', modifier: '', target_type: 'upstream', upstream_name: 'custom-backend', proxy_read_timeout: '300s' },
    ],
    custom_extra_config: '# my own directives',
  })
  const takenOver = materializeDefaultLocations(custom, chartDefaults)

  assert.equal(takenOver.default_locations, false)
  assert.equal(takenOver.custom_extra_config, '# my own directives')
  // 既有规则优先：顺序不变、绝不覆盖
  assert.deepEqual(
    takenOver.locations.map((l) => `${l.modifier}:${l.path}`),
    [':/', ':/healthz', ':/office-config/'],
  )
  assert.equal(takenOver.locations[0].upstream_name, 'custom-backend')
  assert.equal(takenOver.locations[0].proxy_read_timeout, '300s')
  // 已存在的 / 不再重复追加
  assert.equal(takenOver.locations.filter((l) => l.path === '/' && l.modifier === '').length, 1)

  // 追加的 Chart 规则完整保留 Header / CORS / 包体 / 三超时 / buffering / WS
  const healthz = takenOver.locations.find((l) => l.path === '/healthz')
  assert.equal(healthz?.target_type, 'return')
  assert.equal(healthz?.return_code, 200)
  assert.equal(healthz?.return_body, 'ok')

  const office = takenOver.locations.find((l) => l.path === '/office-config/')
  assert.equal(office?.upstream_name, 'onlyoffice')
  assert.equal(office?.proxy_pass_path, '/')
  assert.equal(office?.websocket, true)
  assert.equal(office?.buffering, false)
  assert.equal(office?.client_max_body_size, '1024m')
  assert.deepEqual(office?.proxy_set_headers, { 'X-Forwarded-For': '$proxy_add_x_forwarded_for' })
  // WS 三件套只映射为 websocket=true，不得重复进入 Header / 附加指令
  assert.equal('Upgrade' in (office?.proxy_set_headers ?? {}), false)
  assert.equal('Connection' in (office?.proxy_set_headers ?? {}), false)
  assert.equal(office?.extra_directives?.includes('proxy_http_version') ?? false, false)

  const root = takenOver.locations.find((l) => l.path === '/' && l.modifier === '')
  assert.equal(root?.upstream_name, 'custom-backend')
  assert.equal(root?.proxy_read_timeout, '300s')
})

test('materializeDefaultLocations appends Chart defaults in order for a fresh site', () => {
  const takenOver = materializeDefaultLocations(sampleSite(), chartDefaults)
  assert.equal(takenOver.default_locations, false)
  assert.deepEqual(
    takenOver.locations.map((l) => `${l.modifier}:${l.path}`),
    [':/healthz', ':/', ':/office-config/'],
  )
  const root = takenOver.locations.find((l) => l.path === '/')
  assert.ok(root)
  assert.equal(root.proxy_connect_timeout, '30s')
  assert.equal(root.proxy_send_timeout, '30s')
  assert.deepEqual(root.proxy_set_headers, { Host: '$host', 'X-Real-IP': '$remote_addr' })
  assert.equal(root.extra_directives?.includes('Access-Control-Allow-Origin'), true)
})

test('materializeDefaultLocations returns the site untouched when the template is missing or empty', () => {
  const site = sampleSite()
  for (const missing of [undefined, []] as (ChartDefaultLocation[] | undefined)[]) {
    // 无副作用：原样返回同一对象，default_locations 不得被关闭，不得注入任何硬编码规则
    assert.equal(materializeDefaultLocations(site, missing), site)
    assert.equal(site.default_locations, true)
    assert.equal(site.locations.length, 0)
    assert.equal(site.locations.some((l) => l.path === '/healthz'), false)
  }
})

test('buildNewLocationDraft prefills advanced config from the Chart / template but keeps /api/ + ^~', () => {
  const draft = buildNewLocationDraft('backend', chartDefaults)
  assert.equal(draft.path, '/api/')
  assert.equal(draft.modifier, '^~')
  assert.equal(draft.target_type, 'upstream')
  assert.equal(draft.upstream_name, 'backend')
  const root = chartDefaults[1].rule
  assert.equal(draft.client_max_body_size, root.client_max_body_size)
  assert.equal(draft.proxy_connect_timeout, root.proxy_connect_timeout)
  assert.equal(draft.proxy_send_timeout, root.proxy_send_timeout)
  assert.equal(draft.proxy_read_timeout, root.proxy_read_timeout)
  assert.equal(draft.websocket, root.websocket)
  // 根模板未显式声明 buffering 时不虚构 false，沿用基础默认 true
  assert.equal(root.buffering, undefined)
  assert.equal(draft.buffering, true)
  assert.deepEqual(draft.proxy_set_headers, root.proxy_set_headers)
  assert.equal(draft.extra_directives, root.extra_directives)
  // 根模板无 URI 时不带入重写前缀
  assert.equal(draft.proxy_pass_path, undefined)
  // 预填对象是深拷贝，编辑草稿不回污染模板
  ;(draft.proxy_set_headers as Record<string, string>).Host = 'mutated'
  assert.equal(root.proxy_set_headers?.Host, '$host')

  const withUri = buildNewLocationDraft('backend', [
    { rule: { path: '/', modifier: '', target_type: 'upstream', upstream_name: 'backend', proxy_pass_path: '/app' }, raw: 'x' },
  ])
  assert.equal(withUri.proxy_pass_path, '/app')
})

test('buildNewLocationDraft keeps the safe base defaults when the template is unavailable', () => {
  const missingDraftTemplates: (ChartDefaultLocation[] | undefined)[] = [undefined, []]
  for (const missing of missingDraftTemplates) {
    const draft = buildNewLocationDraft('backend', missing)
    assert.equal(draft.path, '/api/')
    assert.equal(draft.modifier, '^~')
    assert.equal(draft.websocket, false)
    assert.equal(draft.buffering, true)
    assert.equal(draft.client_max_body_size, undefined)
    assert.equal(draft.proxy_set_headers, undefined)
    assert.equal(draft.extra_directives, undefined)
  }
})

test('headersToRows / rowsToHeaders round-trip and drop blank keys deterministically', () => {
  assert.deepEqual(headersToRows(undefined), [])
  assert.deepEqual(
    headersToRows({ Host: '$host', 'X-Real-IP': '$remote_addr' }),
    [
      { key: 'Host', value: '$host' },
      { key: 'X-Real-IP', value: '$remote_addr' },
    ],
  )
  assert.equal(rowsToHeaders([]), undefined)
  assert.equal(rowsToHeaders([{ key: '', value: 'v' }]), undefined)
  assert.deepEqual(
    rowsToHeaders([
      { key: 'Host', value: 'a' },
      { key: '', value: 'ignored' },
      { key: 'Host', value: 'b' },
    ]),
    { Host: 'b' },
  )
})

test('isGatewayConfigDirty detects structured changes cleanly', () => {
  const base: NginxGatewayConfigSpec = {
    sites: [sampleSite()],
    upstreams: sampleUpstreams,
    params: { health_port: 18080, service_type: 'NodePort' },
  }
  const clone = JSON.parse(JSON.stringify(base)) as NginxGatewayConfigSpec
  assert.equal(isGatewayConfigDirty(base, clone), false)
  clone.sites[0].force_https_redirect = true
  assert.equal(isGatewayConfigDirty(base, clone), true)
})

test('chart_default_locations DTO is declared and old hardcoded take-over template is gone', () => {
  const apiSrc = readFileSync(resolve(WEB_ROOT, 'src/api/nginxGateway.ts'), 'utf8')
  assert.ok(apiSrc.includes('chart_default_locations'), 'missing chart_default_locations on NginxGatewayDetail')
  assert.ok(apiSrc.includes('chart_default_locations_error'), 'missing chart_default_locations_error on NginxGatewayDetail')
  assert.ok(apiSrc.includes('chart_default_locations_warnings'), 'missing chart_default_locations_warnings on NginxGatewayDetail')
  assert.ok(apiSrc.includes('ChartDefaultLocation'), 'missing ChartDefaultLocation DTO')
  // 旧的简化硬编码接管模板不得回退保留
  assert.equal(apiSrc.includes("'/healthz'"), false, 'hardcoded /healthz built-in must be removed')
  assert.equal(apiSrc.includes("'/office-config/'"), false, 'hardcoded /office-config/ built-in must be removed')

  const tabSrc = readFileSync(resolve(WEB_ROOT, 'src/views/nginx-gateway/SitesLocationsTab.tsx'), 'utf8')
  assert.ok(tabSrc.includes('chartDefaultsError'), 'SitesLocationsTab must surface chart default template errors')
  assert.ok(tabSrc.includes('chartDefaultsWarnings'), 'SitesLocationsTab must surface chart default template warnings')
  assert.ok(tabSrc.includes('defaultLocColumns'), 'default rules must render in a separate read-only table')
  assert.ok(tabSrc.includes('proxy_connect_timeout') && tabSrc.includes('proxy_send_timeout'), 'connect/send timeout inputs must exist')
  assert.ok(tabSrc.includes('rowsToHeaders'), 'header key-value editor must feed rowsToHeaders')
  assert.ok(tabSrc.includes('Headers'), 'feature tags must include proxy_set_header count for both tables')
  assert.ok(tabSrc.includes('<CodeBlock') && tabSrc.includes('language="nginx"'), 'raw expansion must use the standard CodeBlock with nginx language')
  assert.equal(tabSrc.includes('<pre'), false, 'raw expansion must not use a bare <pre>')
  assert.equal(tabSrc.includes('materializeDefaultLocations(selectedSite, upstreams)'), false, 'take-over must consume chart defaults, not upstreams')

  const viewSrc = readFileSync(resolve(WEB_ROOT, 'src/views/NginxGateway.tsx'), 'utf8')
  assert.ok(viewSrc.includes('chart_default_locations'), 'NginxGateway must pass chart_default_locations to the tab')
  assert.ok(viewSrc.includes('chart_default_locations_warnings'), 'NginxGateway must pass chart_default_locations_warnings to the tab')
})

test('nginx-gateway routing, navigation, and CDS 2.0 contracts are wired cleanly', () => {
  const apiSrc = readFileSync(resolve(WEB_ROOT, 'src/api/nginxGateway.ts'), 'utf8')
  for (const ep of [
    '/nginx-gateway/instances',
    '/nginx-gateway/detail',
    '/nginx-gateway/preview',
    '/nginx-gateway/apply',
    '/nginx-gateway/history',
    '/nginx-gateway/rollback',
    '/nginx-gateway/reload',
    '/nginx-gateway/auto-reload',
    '/nginx-gateway/certificates',
    '/nginx-gateway/cert-issuers',
    '/nginx-gateway/certificates/renew',
  ]) {
    assert.ok(apiSrc.includes(ep), `missing endpoint ${ep} in nginxGateway.ts`)
  }
  const navSrc = readFileSync(resolve(WEB_ROOT, 'src/components/layout/nav.tsx'), 'utf8')
  assert.ok(navSrc.includes("to: '/nginx-gateway'") && navSrc.includes('<Waypoints size="1em" />'))

  const paletteSrc = readFileSync(resolve(WEB_ROOT, 'src/components/layout/CommandPalette.tsx'), 'utf8')
  assert.ok(paletteSrc.includes("to: '/nginx-gateway'"))

  const appSrc = readFileSync(resolve(WEB_ROOT, 'src/App.tsx'), 'utf8')
  assert.ok(appSrc.includes('path="/nginx-gateway"') && appSrc.includes("perm=\"helm.read\""))
})

test('nginx-gateway page tree has no antd imports and uses the shadcn primitives (R3a)', () => {
  const dir = resolve(WEB_ROOT, 'src/views/nginx-gateway')
  const files = [
    resolve(WEB_ROOT, 'src/views/NginxGateway.tsx'),
    ...readdirSync(dir).filter((f) => f.endsWith('.tsx') || f.endsWith('.ts')).map((f) => resolve(dir, f)),
  ]
  const src = Object.fromEntries(files.map((f) => [f.slice(WEB_ROOT.length + 1).replaceAll('\\', '/'), readFileSync(f, 'utf8')]))
  for (const [name, text] of Object.entries(src)) {
    assert.equal(/from\s+['"](antd|@ant-design\/[^'"]+)['"]/.test(text), false, `${name} must not import antd`)
    assert.equal(/\bApp\.useApp\b/.test(text), false, `${name} must use use-message instead of App.useApp`)
  }
  const uses = (file: string, token: string) => assert.ok(src[`src/views/nginx-gateway/${file}`].includes(token), `${file} must use ${token}`)
  for (const f of ['SitesLocationsTab.tsx', 'CertificatesTab.tsx', 'UpstreamsTab.tsx', 'HistoryDrawer.tsx']) uses(f, '<DataTable')
  for (const f of ['CertificatesTab.tsx', 'UpstreamsTab.tsx', 'HistoryDrawer.tsx']) uses(f, '<Sheet ')
  for (const f of ['SitesLocationsTab.tsx', 'CertificatesTab.tsx', 'ConfigPreviewModal.tsx']) uses(f, '<DialogModal')
  for (const f of ['SitesLocationsTab.tsx', 'ParamsTab.tsx']) uses(f, '<Combobox')
  // 表头常驻骨架：证书与历史首次加载走 DataTable 的 isInitialLoading，不再用 buildTableSkeleton
  for (const f of ['CertificatesTab.tsx', 'HistoryDrawer.tsx']) uses(f, 'isInitialLoading={isInitialLoading}')
  for (const text of Object.values(src)) assert.equal(text.includes('buildTableSkeleton'), false)
})

import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { toast } from 'sonner'
import { act, cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import { SilenceModal } from '../../src/views/alerts/SilenceModal.tsx'
import { serviceMatchers } from '../../src/views/alerts/serviceSilenceModel.ts'

// R4-AL-A：静默弹窗改成 useZodForm 后的行为。校验文字沿用迁移前，错误落在字段下面、不弹 toast、不发写请求；
// 提交的请求体（matchers / duration / 具体起止时刻）与迁移前逐字一致。

const realFetch = globalThis.fetch
const realToastError = toast.error
let calls: { method: string; path: string; body: unknown }[] = []
let toasts: string[] = []
let namespaces: string[]
let serviceTargets: {
  application: string
  namespace: string
  deployment: string
  sources?: string[]
  active_alert_count?: number
  active_scopes?: ('sla_interface' | 'sla_service' | 'app_metrics' | 'workload')[]
}[]

beforeEach(() => {
  namespaces = ['backend']
  serviceTargets = []
  calls = []
  toasts = []
  toast.error = ((content: unknown) => {
    toasts.push(String(content))
    return 1
  }) as typeof toast.error
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    const method = (init?.method ?? 'GET').toUpperCase()
    if (method !== 'GET') calls.push({ method, path: url.pathname, body: init?.body ? JSON.parse(String(init.body)) : undefined })
    const data = method === 'GET'
      ? url.pathname.endsWith('/service-targets')
        ? { cluster: url.searchParams.get('cluster') ?? '', items: serviceTargets }
        : { items: namespaces.map(namespace => ({ metadata: { namespace, name: 'database-server' } })) }
      : url.pathname.endsWith('/preview') ? { matched_count: 0, items: [] } : { id: 'sil-1' }
    return new Response(JSON.stringify({ msg: 'ok', data }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  }) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  globalThis.fetch = realFetch
  toast.error = realToastError
})

function setValue(el: HTMLInputElement, text: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, text)
    el.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data: text.slice(-1) }))
  })
}
const field = (placeholder: string) => q(`input[placeholder="${placeholder}"]`) as HTMLInputElement
const button = (text: string) => qa('button').find((b) => b.textContent?.replace(/\s+/g, '') === text.replace(/\s+/g, '')) ?? null
const alertTexts = () => qa('[data-slot="field-error"]').map((e) => e.textContent)
const writes = () => calls.filter((c) => c.path === '/api/alerts/silences')

const scope = { cluster: '', application: 'databaseserver', namespace: 'backend', deployment: 'database-server' }
test('service preview explains invalid names and prevents submission', async () => {
  globalThis.fetch = async () => Response.json({ msg: '命名空间无效' }, { status: 400 })
  await mount(<SilenceModal initial={serviceMatchers(scope, { ...scope, namespace: 'Bad_NS' })} onClose={() => {}} onSaved={() => {}} />)
  await flush(350)
  assert.match(document.body.textContent ?? '', /命名空间无效/)
  assert.ok(button('创建静默')?.hasAttribute('disabled'))
})

const serviceBody = [
  { name: 'cluster', value: '', is_regex: false, is_equal: true },
  { name: '@service_v2', value: JSON.stringify({ application: scope.application, namespace: scope.namespace, deployment: scope.deployment, scopes: ['sla_interface', 'sla_service', 'app_metrics', 'workload'] }), is_regex: false, is_equal: true },
]

test('service discovery previews and submits a single rule, retaining empty cluster and distinct names', async () => {
  await mount(<SilenceModal initial={[]} seed={{ ...scope, namespace: '', deployment: '' }} onClose={() => {}} onSaved={() => {}} />)
  await flush(100)
  await flush(350)
  assert.equal((q('input[aria-label="deployment"]') as HTMLInputElement).value, scope.deployment)
  assert.match(document.body.textContent ?? '', /service 和 instance 均等于应用名/)
  assert.deepEqual(calls.find(c => c.path.endsWith('/preview'))?.body, { matchers: serviceBody })
  assert.deepEqual(writes(), [])
  await click(button('创建静默'))
  await flush(20)
  assert.deepEqual(writes().map(c => c.body), [{ matchers: serviceBody, comment: '', created_by: '', duration: '2h' }])
})

test('reopening a service rule hides internal JSON, blocks incomplete targets and previews corrections', async () => {
  await mount(<SilenceModal initial={serviceMatchers(scope, scope)} onClose={() => {}} onSaved={() => {}} />)
  await flush(350)
  assert.equal(qa('input[placeholder="匹配值"]').length, 0)
  const deployment = q('input[aria-label="deployment"]') as HTMLInputElement
  setValue(deployment, '')
  assert.ok(button('创建静默')?.hasAttribute('disabled'))
  setValue(deployment, 'new-deploy')
  assert.ok(button('创建静默')?.hasAttribute('disabled'))
  await flush(350)
  assert.equal(button('创建静默')?.hasAttribute('disabled'), false)
  assert.match(JSON.stringify(calls.at(-1)?.body), /new-deploy/)
  assert.deepEqual(writes(), [])
})

test('ambiguous candidates require a selection or manual correction before preview', async () => {
  namespaces = ['backend', 'other']
  await mount(<SilenceModal initial={[]} seed={{ ...scope, namespace: '', deployment: '' }} onClose={() => {}} onSaved={() => {}} />)
  await flush(100)
  await flush(350)
  assert.ok(button('创建静默')?.hasAttribute('disabled'))
  assert.deepEqual(calls, [])
  assert.equal((q('input[aria-label="namespace"]') as HTMLInputElement).value, '')
  setValue(q('input[aria-label="namespace"]') as HTMLInputElement, scope.namespace)
  setValue(q('input[aria-label="deployment"]') as HTMLInputElement, scope.deployment)
  await flush(350)
  assert.deepEqual(calls.find(c => c.path.endsWith('/preview'))?.body, { matchers: serviceBody })
})

test('editing preserves the associated scope and updates the original silence ID', async () => {
  const silence = {
    id: 'sil-1', matchers: serviceBody, status: 'active' as const, matched_count: 0,
    created_by: 'alice', comment: 'maintenance', created_at: '2030-01-01T00:00:00Z',
    starts_at: '2030-01-01T00:00:00Z', ends_at: '2030-01-01T02:00:00Z',
  }
  await mount(<SilenceModal initial={serviceMatchers(scope, scope)} silenceToEdit={silence} onClose={() => {}} onSaved={() => {}} />)
  await flush(350)
  await click(button('保存更改'))
  await flush(20)
  assert.deepEqual(calls.filter(c => !c.path.endsWith('/preview')), [{
    method: 'PUT', path: '/api/alerts/silences/sil-1',
    body: { matchers: serviceBody, comment: 'maintenance', created_by: 'alice', duration: '2h' },
  }])
})

async function openModal() {
  const m = await mount(<SilenceModal initial={[]} onClose={() => {}} onSaved={() => {}} />)
  await flush(20)
  return m
}
async function fillMatcher(name: string, value: string) {
  setValue(field('标签名，如 alertname'), name)
  setValue(field('匹配值'), value)
  await flush(300) // 实时预览的 250ms 防抖
}

test('empty submit: the matcher message shows under the rows (not a toast) and nothing is written', async () => {
  await openModal()
  await click(button('创建静默'))
  await flush(20)
  assert.deepEqual(alertTexts(), ['请至少填写一个完整的匹配条件（标签名与值）'])
  assert.equal(field('标签名，如 alertname').getAttribute('aria-invalid'), 'true')
  assert.deepEqual(toasts, [])
  assert.deepEqual(writes(), [])
  assert.ok(q('[data-cds="ConfirmationDialog"]'), 'the dialog stays open')
})

test('duration mode: POST body is matchers (trimmed name, raw value) + comment / created_by trimmed + duration', async () => {
  await openModal()
  await fillMatcher('  service  ', 'order-.*')
  setValue(field('如 oncall-sre'), '  alice  ')
  setValue(field('如：发布变更窗口，预期滚动重启'), '  升级维护  ')
  await click(button('创建静默'))
  await flush(20)
  assert.deepEqual(alertTexts(), [])
  assert.deepEqual(writes(), [
    {
      method: 'POST',
      path: '/api/alerts/silences',
      body: {
        matchers: [{ name: 'service', value: 'order-.*', is_regex: false, is_equal: true }],
        comment: '升级维护',
        created_by: 'alice',
        duration: '2h',
      },
    },
  ])
})

test('custom mode: end <= start shows the original message under the end field and writes nothing; a valid window sends the exact instants', async () => {
  await openModal()
  await fillMatcher('alertname', 'B')
  await click(button('预约起止时间'))
  await flush(20)
  const [starts, ends] = qa('input[type="datetime-local"]') as HTMLInputElement[]
  setValue(starts, '2030-01-02T10:00')
  setValue(ends, '2030-01-02T09:00')
  await click(button('创建静默'))
  await flush(20)
  assert.deepEqual(alertTexts(), ['结束时间必须晚于开始时间'])
  assert.equal(ends.getAttribute('aria-invalid'), 'true')
  assert.deepEqual(toasts, [])
  assert.deepEqual(writes(), [])

  setValue(ends, '2030-01-02T12:30')
  await flush(20)
  assert.deepEqual(alertTexts(), [], 'the error clears as soon as the window is valid (reValidate onChange)')
  await click(button('创建静默'))
  await flush(20)
  assert.deepEqual(writes(), [
    {
      method: 'POST',
      path: '/api/alerts/silences',
      body: {
        matchers: [{ name: 'alertname', value: 'B', is_regex: false, is_equal: true }],
        comment: '',
        created_by: '',
        starts_at: new Date('2030-01-02T10:00').toISOString(),
        ends_at: new Date('2030-01-02T12:30').toISOString(),
      },
    },
  ])
})

test('both rules failing at once: each message sits in its own place, focus goes to the first invalid control, nothing is written', async () => {
  await openModal()
  await click(button('预约起止时间'))
  await flush(20)
  const [starts, ends] = qa('input[type="datetime-local"]') as HTMLInputElement[]
  setValue(starts, '2030-01-02T10:00')
  setValue(ends, '2030-01-02T09:00')
  await click(button('创建静默'))
  await flush(20)

  const nameInput = field('标签名，如 alertname')
  const errors = qa('[data-slot="field-error"]')
  assert.deepEqual(
    errors.map((e) => e.textContent),
    ['请至少填写一个完整的匹配条件（标签名与值）', '结束时间必须晚于开始时间'],
    'matcher message first (it is above the schedule), end-time message second',
  )
  const [matcherError, endError] = errors
  assert.equal(nameInput.getAttribute('aria-describedby'), matcherError.id, 'matcher message is tied to the empty row inputs')
  assert.equal(ends.closest('[data-slot="field"]'), endError.closest('[data-slot="field"]'), 'end-time message is inside the end-time field')
  assert.equal(starts.closest('[data-slot="field"]')?.querySelector('[data-slot="field-error"]') ?? null, null, 'start-time field shows no message')
  assert.equal(nameInput.getAttribute('aria-invalid'), 'true')
  assert.equal(ends.getAttribute('aria-invalid'), 'true')
  assert.equal(document.activeElement, nameInput, 'focus lands on the first invalid control (the matcher name input)')
  assert.deepEqual(toasts, [])
  assert.deepEqual(writes(), [])
})

test('initialMode="service" supports switching between service silence and advanced matcher mode', async () => {
  await mount(<SilenceModal initial={[]} initialMode="service" defaultCluster="prod-cluster" onClose={() => {}} onSaved={() => {}} />)
  await flush(60)
  assert.ok(q('input[aria-label="选择服务"]'), 'shows service picker Combobox in service mode')
  assert.equal(qa('input[placeholder="标签名，如 alertname"]').length, 0)
  await click(button('标签匹配（高级）'))
  await flush(20)
  assert.ok(field('标签名，如 alertname'), 'shows matcher rows after switching to advanced mode')
  assert.equal(qa('input[aria-label="选择服务"]').length, 0)
  await click(button('服务静默'))
  await flush(20)
  assert.ok(q('input[aria-label="选择服务"]'), 'returns to service mode')
})

test('picking a service from service-targets Combobox and toggling scopes updates preview, POST body, and disables submit at 0 scopes', async () => {
  serviceTargets = [
    {
      application: 'demo-order',
      namespace: 'default',
      deployment: 'demo-order-server',
      sources: ['nacos', 'k8s', 'active_alert'],
      active_alert_count: 2,
      active_scopes: ['sla_interface', 'app_metrics'],
    },
    {
      application: 'demo-user',
      namespace: 'default',
      deployment: 'demo-user-server',
      sources: ['k8s'],
      active_alert_count: 0,
      active_scopes: [],
    },
  ]
  await mount(<SilenceModal initial={[]} initialMode="service" defaultCluster="prod-cluster" onClose={() => {}} onSaved={() => {}} />)
  await flush(60)

  const combo = q('input[aria-label="选择服务"]') as HTMLInputElement
  await act(async () => {
    combo.focus()
    setValue(combo, 'order-server')
  })
  await flush(50)
  const options = qa('[data-slot="combobox-item"]')
  assert.equal(options.length, 1, 'filters by deployment name')
  assert.match(options[0].textContent ?? '', /demo-order/)
  assert.match(options[0].textContent ?? '', /default\/demo-order-server/)
  assert.match(options[0].textContent ?? '', /2 告警/)

  await click(options[0])
  await flush(350)

  // 默认全选 4 板块
  const allExpected = [
    { name: 'cluster', value: 'prod-cluster', is_regex: false, is_equal: true },
    {
      name: '@service_v2',
      value: JSON.stringify({
        application: 'demo-order',
        namespace: 'default',
        deployment: 'demo-order-server',
        scopes: ['sla_interface', 'sla_service', 'app_metrics', 'workload'],
      }),
      is_regex: false,
      is_equal: true,
    },
  ]
  assert.deepEqual(calls.filter(c => c.path.endsWith('/preview')).at(-1)?.body, { matchers: allExpected })

  // 点击快捷预设「仅网关 SLA」
  await click(button('仅网关 SLA'))
  await flush(350)
  const slaExpected = [
    { name: 'cluster', value: 'prod-cluster', is_regex: false, is_equal: true },
    {
      name: '@service_v2',
      value: JSON.stringify({
        application: 'demo-order',
        namespace: 'default',
        deployment: 'demo-order-server',
        scopes: ['sla_interface', 'sla_service'],
      }),
      is_regex: false,
      is_equal: true,
    },
  ]
  assert.deepEqual(calls.filter(c => c.path.endsWith('/preview')).at(-1)?.body, { matchers: slaExpected })

  // 取消剩余两个勾选 -> 0 板块禁用提交并显示提示（label 里的 Base UI Checkbox 在 happy-dom 直接点原生 input，避免双切）
  const checkboxInput = (label: string) =>
    q(`[aria-label="${label}"]`)?.closest('label')?.querySelector('input[type="checkbox"]') ?? null
  await click(checkboxInput('网关接口 SLA'))
  await click(checkboxInput('网关服务 SLA'))
  await flush(40)
  assert.match(document.body.textContent ?? '', /请至少选择一个静默板块/)
  assert.ok(button('创建静默')?.hasAttribute('disabled'))

  // 切到「仅应用与 K8s」-> 恢复预览并提交
  await click(button('仅应用与 K8s'))
  await flush(350)
  const appK8sExpected = [
    { name: 'cluster', value: 'prod-cluster', is_regex: false, is_equal: true },
    {
      name: '@service_v2',
      value: JSON.stringify({
        application: 'demo-order',
        namespace: 'default',
        deployment: 'demo-order-server',
        scopes: ['app_metrics', 'workload'],
      }),
      is_regex: false,
      is_equal: true,
    },
  ]
  assert.deepEqual(calls.filter(c => c.path.endsWith('/preview')).at(-1)?.body, { matchers: appK8sExpected })
  assert.equal(button('创建静默')?.hasAttribute('disabled'), false)

  await click(button('创建静默'))
  await flush(20)
  assert.deepEqual(writes().map(c => c.body), [
    { matchers: appK8sExpected, comment: '', created_by: '', duration: '2h' },
  ])
})

test('editing a partial-scope silence preserves its exact checked scopes and renders annotation service in preview', async () => {
  const partialMatchers = [
    { name: 'cluster', value: 'prod-cluster', is_regex: false, is_equal: true },
    {
      name: '@service_v2',
      value: JSON.stringify({
        application: 'demo-order',
        namespace: '',
        deployment: '',
        scopes: ['sla_interface', 'app_metrics'],
      }),
      is_regex: false,
      is_equal: true,
    },
  ]
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    const method = (init?.method ?? 'GET').toUpperCase()
    if (method !== 'GET') calls.push({ method, path: url.pathname, body: init?.body ? JSON.parse(String(init.body)) : undefined })
    const data = method === 'GET'
      ? url.pathname.endsWith('/service-targets') ? { cluster: 'prod-cluster', items: [] } : { items: [] }
      : url.pathname.endsWith('/preview')
        ? {
            matched_count: 1,
            items: [{
              fingerprint: 'fp-1',
              alertname: 'NginxInterfaceSla',
              severity: 'warning',
              starts_at: '2030-01-01T00:00:00Z',
              labels: { alert_type: 'nginx_performance', level: 'interface', path: '/api/order' },
              annotations: { service: 'demo-order' },
            }],
          }
        : { id: 'sil-partial' }
    return new Response(JSON.stringify({ msg: 'ok', data }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  }) as typeof fetch

  const silence = {
    id: 'sil-partial',
    matchers: partialMatchers,
    status: 'active' as const,
    matched_count: 1,
    created_by: 'bob',
    comment: 'partial window',
    created_at: '2030-01-01T00:00:00Z',
    starts_at: '2030-01-01T00:00:00Z',
    ends_at: '2030-01-01T02:00:00Z',
  }
  await mount(
    <SilenceModal
      initial={partialMatchers.map(m => ({ name: m.name, op: '=' as const, value: m.value }))}
      silenceToEdit={silence}
      onClose={() => {}}
      onSaved={() => {}}
    />,
  )
  await flush(350)

  assert.equal(q('[aria-label="网关接口 SLA"]')?.getAttribute('aria-checked'), 'true')
  assert.equal(q('[aria-label="网关服务 SLA"]')?.getAttribute('aria-checked'), 'false')
  assert.equal(q('[aria-label="应用与 JVM 指标"]')?.getAttribute('aria-checked'), 'true')
  assert.equal(q('[aria-label="K8s 工作负载与 Pod"]')?.getAttribute('aria-checked'), 'false')
  assert.match(document.body.textContent ?? '', /demo-order/, 'preview shows attributed service from annotations')

  await click(button('保存更改'))
  await flush(20)
  assert.deepEqual(calls.filter(c => !c.path.endsWith('/preview')), [{
    method: 'PUT',
    path: '/api/alerts/silences/sil-partial',
    body: { matchers: partialMatchers, comment: 'partial window', created_by: 'bob', duration: '2h' },
  }])
})

test('switching cluster clears prior cluster target identity while keeping chosen scopes and disabling submit', async () => {
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    const method = (init?.method ?? 'GET').toUpperCase()
    if (method !== 'GET') calls.push({ method, path: url.pathname, body: init?.body ? JSON.parse(String(init.body)) : undefined })
    const data = method === 'GET'
      ? url.pathname.endsWith('/clusters')
        ? ['cluster-a', 'cluster-b']
        : url.pathname.endsWith('/service-targets')
          ? url.searchParams.get('cluster') === 'cluster-a'
            ? {
                cluster: 'cluster-a',
                items: [{
                  application: 'svc-a',
                  namespace: 'ns-a',
                  deployment: 'dep-a',
                  sources: ['k8s'],
                  active_alert_count: 1,
                  active_scopes: ['workload'],
                }],
              }
            : {
                cluster: 'cluster-b',
                items: [{
                  application: 'svc-b',
                  namespace: 'ns-b',
                  deployment: 'dep-b',
                  sources: ['k8s'],
                  active_alert_count: 0,
                  active_scopes: [],
                }],
              }
          : { items: [] }
      : url.pathname.endsWith('/preview') ? { matched_count: 0, items: [] } : { id: 'sil-switch' }
    return new Response(JSON.stringify({ msg: 'ok', data }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' },
    })
  }) as typeof fetch

  await mount(<SilenceModal initial={[]} initialMode="service" defaultCluster="cluster-a" onClose={() => {}} onSaved={() => {}} />)
  await flush(60)

  // Narrow scopes to 仅网关 SLA and pick svc-a in cluster-a
  await click(button('仅网关 SLA'))
  const combo = q('input[aria-label="选择服务"]') as HTMLInputElement
  await act(async () => {
    combo.focus()
    setValue(combo, 'svc-a')
  })
  await flush(40)
  await click(q('[data-slot="combobox-item"]'))
  await flush(350)
  assert.equal(button('创建静默')?.hasAttribute('disabled'), false)

  // Switch to cluster-b: stale target must clear and disable submit; scopes stay 仅网关 SLA
  await click(q('[aria-label="选择集群"]'))
  await flush(40)
  const clusterB = qa('[data-slot="select-item"]').find((el) => el.textContent?.includes('cluster-b')) ?? null
  assert.ok(clusterB, 'cluster-b option visible')
  await click(clusterB)
  await flush(350)
  assert.ok(button('创建静默')?.hasAttribute('disabled'), 'submit disabled until new cluster target is picked')
  assert.equal(q('[aria-label="网关接口 SLA"]')?.getAttribute('aria-checked'), 'true')
  assert.equal(q('[aria-label="网关服务 SLA"]')?.getAttribute('aria-checked'), 'true')
  assert.equal(q('[aria-label="应用与 JVM 指标"]')?.getAttribute('aria-checked'), 'false')
  assert.equal(q('[aria-label="K8s 工作负载与 Pod"]')?.getAttribute('aria-checked'), 'false')
  assert.match(document.body.textContent ?? '', /请选择服务或补全必填关联字段/)
})

test('picking an app-only service strips workload without widening user-narrowed app scopes', async () => {
  serviceTargets = [{
    application: 'nacos-only-app',
    namespace: '',
    deployment: '',
    sources: ['nacos'],
    active_alert_count: 1,
    active_scopes: ['sla_interface'],
  }]
  await mount(<SilenceModal initial={[]} initialMode="service" defaultCluster="prod-cluster" onClose={() => {}} onSaved={() => {}} />)
  await flush(60)

  const checkboxInput = (label: string) =>
    q(`[aria-label="${label}"]`)?.closest('label')?.querySelector('input[type="checkbox"]') ?? null
  // Narrow to ['sla_interface', 'workload']
  await click(checkboxInput('网关服务 SLA'))
  await click(checkboxInput('应用与 JVM 指标'))
  await flush(30)
  assert.equal(q('[aria-label="网关接口 SLA"]')?.getAttribute('aria-checked'), 'true')
  assert.equal(q('[aria-label="网关服务 SLA"]')?.getAttribute('aria-checked'), 'false')
  assert.equal(q('[aria-label="应用与 JVM 指标"]')?.getAttribute('aria-checked'), 'false')
  assert.equal(q('[aria-label="K8s 工作负载与 Pod"]')?.getAttribute('aria-checked'), 'true')

  const combo = q('input[aria-label="选择服务"]') as HTMLInputElement
  await act(async () => {
    combo.focus()
    setValue(combo, 'nacos-only-app')
  })
  await flush(40)
  await click(q('[data-slot="combobox-item"]'))
  await flush(350)

  // Only 'workload' stripped; sla_service and app_metrics must NOT be re-enabled
  assert.equal(q('[aria-label="网关接口 SLA"]')?.getAttribute('aria-checked'), 'true')
  assert.equal(q('[aria-label="网关服务 SLA"]')?.getAttribute('aria-checked'), 'false')
  assert.equal(q('[aria-label="应用与 JVM 指标"]')?.getAttribute('aria-checked'), 'false')
  assert.equal(q('[aria-label="K8s 工作负载与 Pod"]')?.getAttribute('aria-checked'), 'false')
  assert.deepEqual(calls.filter(c => c.path.endsWith('/preview')).at(-1)?.body, {
    matchers: [
      { name: 'cluster', value: 'prod-cluster', is_regex: false, is_equal: true },
      {
        name: '@service_v2',
        value: JSON.stringify({
          application: 'nacos-only-app',
          namespace: '',
          deployment: '',
          scopes: ['sla_interface'],
        }),
        is_regex: false,
        is_equal: true,
      },
    ],
  })
})

const checked = (label: string) => q(`[aria-label="${label}"]`)?.getAttribute('aria-checked')
async function pickTarget(text: string) {
  const combo = q('input[aria-label="选择服务"]') as HTMLInputElement
  await act(async () => {
    combo.focus()
    setValue(combo, text)
  })
  await flush(40)
  await click(q('[data-slot="combobox-item"]'))
  await flush(350)
}

test('picking a deployment-only entry does not leave the next service narrowed to workload', async () => {
  serviceTargets = [
    { application: '', namespace: 'backend', deployment: 'bare-dep' },
    { application: 'full-app', namespace: 'backend', deployment: 'full-dep' },
  ]
  await mount(<SilenceModal initial={[]} initialMode="service" defaultCluster="prod-cluster" onClose={() => {}} onSaved={() => {}} />)
  await flush(60)

  await pickTarget('bare-dep')
  assert.equal(checked('网关接口 SLA'), 'false')
  assert.equal(checked('K8s 工作负载与 Pod'), 'true')

  await pickTarget('full-app')
  for (const label of ['网关接口 SLA', '网关服务 SLA', '应用与 JVM 指标', 'K8s 工作负载与 Pod']) {
    assert.equal(checked(label), 'true', label)
  }
})

test('a group seed keeps its label matchers when switching to advanced mode', async () => {
  const initial = [{ name: 'namespace', op: '=' as const, value: 'backend' }]
  await mount(<SilenceModal initial={initial} seed={scope} onClose={() => {}} onSaved={() => {}} />)
  await flush(100)
  await click(button('标签匹配（高级）'))
  await flush(20)
  assert.equal(field('标签名，如 alertname').value, 'namespace')
  assert.equal(field('匹配值').value, 'backend')
})

test('extending a legacy @service rule resubmits it unchanged and shows interface SLA as not covered', async () => {
  const legacy = [
    { name: 'cluster', value: '', is_regex: false, is_equal: true },
    { name: '@service', value: JSON.stringify({ application: 'databaseserver', namespace: 'backend', deployment: 'database-server' }), is_regex: false, is_equal: true },
  ]
  const silence = {
    id: 'sil-old', matchers: legacy, status: 'active' as const, matched_count: 0,
    created_by: 'alice', comment: 'old', created_at: '2030-01-01T00:00:00Z',
    starts_at: '2030-01-01T00:00:00Z', ends_at: '2030-01-01T02:00:00Z',
  }
  await mount(<SilenceModal initial={legacy.map((m) => ({ name: m.name, op: '=' as const, value: m.value }))} silenceToEdit={silence} onClose={() => {}} onSaved={() => {}} />)
  await flush(350)
  assert.equal(checked('网关接口 SLA'), 'false')
  assert.equal(checked('网关服务 SLA'), 'true')
  assert.match(document.body.textContent ?? '', /集群范围 · 仅无集群标签的告警/)
  await click(button('保存更改'))
  await flush(20)
  assert.deepEqual(calls.filter((c) => !c.path.endsWith('/preview')).map((c) => (c.body as { matchers: unknown }).matchers), [legacy])
})

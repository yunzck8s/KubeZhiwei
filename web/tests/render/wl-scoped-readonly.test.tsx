import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import type { ReactElement } from 'react'
import { click, cleanupDom, flush, mount, q, qa } from './harness.tsx'
import { ReadonlyContext } from '../../src/components/ui/readonly-context.ts'
import { AuthProvider } from '../../src/context/AuthContext.tsx'
import { AppProvider } from '../../src/context/AppContext.tsx'
import { DNS_POLICY_DEFS } from '../../src/views/workload-config/constants.ts'
import { initForm } from '../../src/views/workload-config/model.ts'
import { ProbesEditor, LifecycleEditor, VolumesEditor } from '../../src/views/workload-config/ContainerEditors.tsx'
import { ContainersSection } from '../../src/views/workload-config/ContainersSection.tsx'
import { ControllerSection, NetworkDnsSection } from '../../src/views/workload-config/ControllerNetworkSections.tsx'
import { RevisionsTab } from '../../src/views/workload-detail/ScalingRevisionsTabs.tsx'

// R4-WL-N 修复 Y2 / Y3（来自 R4-WL-D 审查）：
// Y2：workload-config 里的写入口原来读全局 isReadonly()（localStorage 的角色标记），
//     「作用域只读」（角色不是 readonly，但当前集群 / 命名空间只读，ReadonlyDisabled 判为只读）时仍可点。现在必须跟 ReadonlyContext。
//     这里不设 localStorage 的角色（等价 admin），只靠 ReadonlyContext 表达只读，旧写法会全部变红。
// Y3：版本历史「回滚到此」与对比弹窗的确认钮原来读全局 isReadonly()，现在必须走 WriteOnly（按当前集群 / 命名空间的 hasWriteAccess）。

const realFetch = globalThis.fetch
beforeEach(() => localStorage.clear())
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

const wl = {
  metadata: { name: 'web', namespace: 'prod' },
  spec: {
    replicas: 2,
    template: {
      spec: {
        containers: [
          {
            name: 'app',
            image: 'nginx:1',
            volumeMounts: [{ name: 'data', mountPath: '/data' }],
          },
        ],
        volumes: [{ name: 'data', emptyDir: {} }],
      },
    },
  },
}
const form = initForm(wl, 'deployment')
const noop = () => {}
const ro = (ui: ReactElement, readonly: boolean) =>
  readonly ? <ReadonlyContext.Provider value>{ui}</ReadonlyContext.Provider> : ui

const tabs = () => qa('[role="tab"]') as HTMLButtonElement[]

for (const readonly of [true, false]) {
  const tag = readonly ? '只读' : '可写'

  test(`Y2 ProbesEditor 探针模式分段（${tag}）`, async () => {
    await mount(ro(<ProbesEditor curC={form.containers[0]} updC={noop} />, readonly))
    assert.ok(tabs().length > 0)
    assert.equal(tabs().every((t) => t.disabled), readonly)
  })

  test(`Y2 LifecycleEditor 生命周期模式分段（${tag}）`, async () => {
    await mount(ro(<LifecycleEditor curC={form.containers[0]} updC={noop} />, readonly))
    assert.ok(tabs().length > 0)
    assert.equal(tabs().every((t) => t.disabled), readonly)
  })

  test(`Y2 VolumesEditor RO/RW 徽标（${tag}）`, async () => {
    const calls: unknown[] = []
    await mount(
      ro(
        <VolumesEditor
          form={form}
          curC={form.containers[0]}
          cListSet={(...a) => void calls.push(a)}
          cListDel={noop}
          listDel={noop}
        />,
        readonly,
      ),
    )
    const badge = [...document.querySelectorAll('span,button,div')].find((el) => el.children.length === 0 && el.textContent === 'RW') as HTMLElement
    assert.ok(badge, 'RW badge rendered')
    assert.equal(badge.getAttribute('role') === 'button', !readonly)
    await click(badge)
    assert.equal(calls.length, readonly ? 0 : 1)
  })

  test(`Y2 ControllerSection 更新策略分段（${tag}）`, async () => {
    await mount(ro(<ControllerSection form={form} kind="deployment" upd={noop} listSet={noop} hpaData={null} />, readonly))
    const t = tabs().filter((x) => /Recreate|RollingUpdate/.test(x.textContent ?? ''))
    assert.ok(t.length >= 2)
    assert.equal(t.every((x) => x.disabled), readonly)
  })

  test(`Y2 NetworkDnsSection DNS 策略卡（${tag}）`, async () => {
    const patches: unknown[] = []
    await mount(
      ro(
        <NetworkDnsSection form={form} kind="deployment" upd={(p) => void patches.push(p)} listSet={noop} listAdd={noop} listDel={noop} />,
        readonly,
      ),
    )
    // 只数 DNS 策略卡本身（文字以策略名开头的 div），别的原语（Switch / Select）也可能带 aria-disabled
    const cards = qa('div[aria-disabled="true"]').filter((d) => DNS_POLICY_DEFS.some((p) => d.textContent?.startsWith(p.label)))
    assert.equal(cards.length, readonly ? DNS_POLICY_DEFS.length : 0)
    for (const c of cards) await click(c)
    assert.equal(patches.length, 0)
  })

  test(`Y2 ContainersSection 拉取策略与快捷规格（${tag}）`, async () => {
    await mount(
      ro(
        <ContainersSection
          form={form}
          kind="deployment"
          isNarrow={false}
          curC={form.containers[0]}
          safeIdx={0}
          setActiveContainerIdx={noop}
          onJumpNetwork={noop}
          updC={noop}
          cListSet={noop}
          cListAdd={noop}
          cListDel={noop}
          listDel={noop}
          portError={null}
        />,
        readonly,
      ),
    )
    const pull = tabs().filter((x) => /^(Always|IfNotPresent|Never)$/.test(x.textContent ?? ''))
    assert.equal(pull.length, 3)
    assert.equal(pull.every((x) => x.disabled), readonly)
    const presets = qa('button.tabular-nums') as HTMLButtonElement[]
    assert.ok(presets.length > 0)
    assert.equal(presets.every((x) => x.disabled), readonly)
  })
}

// ---- Y3：作用域只读账号（全局有写权限，但当前集群 c1 只有读权限）----
const REVS = [
  { revision: 3, name: 'web-3', images: ['nginx:3'], replicas: 2, readyReplicas: 2, creationTimestamp: '2026-12-01T00:00:00Z', current: true },
  { revision: 2, name: 'web-2', images: ['nginx:2'], replicas: 0, readyReplicas: 0, creationTimestamp: '2026-11-01T00:00:00Z', current: false },
]

function installScopedFetch(writeInK6: boolean) {
  const me = {
    user: { id: 'u1', username: 'dev', display_name: 'dev', status: 'active' },
    is_super_admin: false,
    breakglass: false,
    platform_permissions: [],
    roles: [],
    cluster_grants: {
      c1: { cluster_permissions: [writeInK6 ? 'deployment.write' : 'deployment.read'], all_namespaces: true, all_namespace_permissions: [], namespace_permissions: {} },
      other: { cluster_permissions: ['deployment.write'], all_namespaces: true, all_namespace_permissions: [], namespace_permissions: {} },
    },
  }
  const env = (data: unknown) => new Response(JSON.stringify({ msg: 'ok', data }), { status: 200, headers: { 'Content-Type': 'application/json' } })
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    const url = new URL(typeof input === 'string' ? input : input instanceof URL ? input.href : input.url, 'http://localhost')
    if (url.pathname === '/api/auth/me') return new Response(JSON.stringify(me), { status: 200, headers: { 'Content-Type': 'application/json' } })
    if (url.pathname === '/api/k8s/clusters') return env(['c1', 'other'])
    if (url.pathname === '/api/k8s/deployment/revisions') return env({ items: REVS, total: REVS.length })
    return env({ items: [], total: 0 })
  }) as typeof fetch
}

async function mountRevisions() {
  localStorage.setItem('kubea-token', 'not-a-real-token')
  localStorage.setItem('kubea-cluster', 'c1')
  await mount(
    <AuthProvider>
      <AppProvider>
        <RevisionsTab name="web" namespace="prod" cluster="c1" tick={0} refreshToken={0} busy={false} onRollback={noop} />
      </AppProvider>
    </AuthProvider>,
  )
  await flush(80)
}
const btn = (text: string) => ([...document.querySelectorAll('button')] as HTMLButtonElement[]).find((b) => b.textContent?.trim() === text)

for (const writable of [false, true]) {
  test(`Y3 版本历史回滚入口按作用域写权限显示（c1 ${writable ? '可写' : '只读'}）`, async () => {
    installScopedFetch(writable)
    await mountRevisions()
    assert.ok(btn('对比当前版本'), '「对比当前版本」始终可见')
    assert.equal(Boolean(btn('回滚到此')), writable)
    await click(btn('对比当前版本')!)
    await flush(40)
    assert.ok(q('[data-cds="ConfirmationDialog"]'), '对比弹窗已打开')
    assert.ok(btn('取消'), '取消钮始终可见')
    assert.equal(btn('取消')!.disabled, false, '只读下取消钮仍可点')
    assert.equal(Boolean(btn('回滚到 #2')), writable)
  })
}

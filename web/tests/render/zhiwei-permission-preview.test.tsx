import assert from 'node:assert/strict'
import test from 'node:test'
import { useState } from 'react'
import { act, cleanupDom, click, flush, mount, q, qa } from './harness.tsx'
import type { HostScopeLike } from '../../src/lib/iamBindingModel.ts'
import { HostScopeEditor } from '../../src/views/iam/HostScopeEditor.tsx'
import { PermissionPicker } from '../../src/components/ai/PermissionPicker.tsx'
import { ToolPreviewBanner } from '../../src/components/ai/ToolPreviewBanner.tsx'
import { evaluateClientDecisionRisk } from '../../src/lib/toolDecisionPolicy.ts'
import type { UiPermissionMode } from '../../src/lib/permissionModes.ts'

test.afterEach(cleanupDom)

test('HostScopeEditor keeps separators during typing, commits four lists and respects the cluster preset', async () => {
  let scope: HostScopeLike = {}
  function Form() {
    const [value, update] = useState<HostScopeLike>({})
    scope = value
    return <HostScopeEditor rowNo={1} defaultCluster="c1" value={value} onChange={update} />
  }
  await mount(<Form />)
  const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!
  for (const [label, field] of [
    ['主机所属集群', 'clusters'], ['主机分组', 'groups'], ['主机标签', 'tags'], ['指定主机 ID', 'host_ids'],
  ] as const) {
    const input = q(`input[aria-label="${label} 1"]`) as HTMLInputElement
    await act(async () => input.focus())
    for (const char of 'one, two,') {
      await act(async () => {
        setValue.call(input, input.value + char)
        input.dispatchEvent(new Event('input', { bubbles: true }))
      })
    }
    assert.equal(input.value, 'one, two,', label)
    await act(async () => input.blur())
    assert.equal(input.value, 'one, two')
    assert.deepEqual(scope[field], ['one', 'two'], field)
  }
  await click(qa('button').find(button => button.textContent?.includes('一键绑定'))!)
  assert.deepEqual(scope.clusters, ['c1'])
  assert.deepEqual(qa('input[placeholder]').map(input => (input as HTMLInputElement).value), ['c1', '', '', ''])
})

test('PermissionPicker offers plan when allowed and keeps it selected', async () => {
  function Picker() {
    const [mode, setMode] = useState<UiPermissionMode>('default')
    return <PermissionPicker value={mode} onChange={setMode} allowedModes={['default', 'plan']} canBypassPermissions={false} />
  }
  await mount(<Picker />)
  await click(q('[data-cds="PermissionPicker"]'))
  await flush()
  const item = qa('[role="menuitem"]').find(el => el.textContent?.includes('计划模式'))
  assert.ok(item)
  const denied = qa('[role="menuitem"]').find(el => el.textContent?.includes('完全访问权限'))
  assert.equal(denied?.getAttribute('aria-disabled'), 'true')
  await click(item)
  assert.ok(q('[aria-label="执行权限：计划模式"]'))
})

test('PermissionPicker keeps the read-only badge locked even if plan was saved', async () => {
  await mount(<PermissionPicker value="plan" onChange={() => assert.fail()} lockedReadOnly />)
  assert.ok(q('[data-readonly-lock="true"]'))
  assert.equal(q('button[data-cds="PermissionPicker"]'), null)
})

test('ToolPreviewBanner separates history-only previews, errors and successful Dry-Run requests', async () => {
  for (const [ok, error, expected] of [
    [false, '', 'Dry-Run 未执行'],
    [false, 'server denied', 'Dry-Run 失败'],
    [true, '', 'Dry-Run 通过'],
  ] as const) {
    const view = await mount(
      <ToolPreviewBanner loading={false} error={null}
        clientRisk={evaluateClientDecisionRisk('k8s_helm_rollback', {})}
        preview={{
          supported: true, risk_level: 'medium', risk_reasons: [], warnings: [], blocked: false,
          block_reason: '', system_namespace: false, single_approval_only: true, cluster: 'c1',
          namespace: 'app', kind: 'HelmRelease', name: 'demo', summary: '预览',
          dry_run_ok: ok, dry_run_error: error, diff: '',
        }}
      />,
    )
    assert.ok(view.container.textContent?.includes(expected), view.container.textContent ?? '')
    view.unmount()
  }
})

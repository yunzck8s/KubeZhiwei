import { test } from 'node:test'
import assert from 'node:assert/strict'
import type { ActiveAlert } from '../src/api/alerts.ts'
import {
  ALL_SERVICE_SILENCE_SCOPES,
  formatServiceScopesSummary,
  groupServiceSeed,
  normalizeServiceScopes,
  parseServiceMatchers,
  scopesForTarget,
  serviceCandidates,
  serviceMatchers,
  serviceSeed,
} from '../src/views/alerts/serviceSilenceModel.ts'

const application = 'demo-business-databaseserver'
const deployment = 'demo-business-database-server'
const namespace = 'default'
const target = { application, deployment, namespace }
const item = { metadata: { name: deployment, namespace } }
const makeAlert = (labels: ActiveAlert['labels'], annotations?: ActiveAlert['annotations']) =>
  ({ labels, ...(annotations ? { annotations } : {}) } as ActiveAlert)

test('服务 SLA 双标签可独立发起静默，也可为 Pod 反查应用名；单标签和不一致的实例不参与', () => {
  const sla = makeAlert({ service: application, instance: application, level: 'service' })
  const seed = groupServiceSeed([sla])!
  assert.equal(seed?.application, application)
  assert.deepEqual(serviceCandidates(seed, [item]), [target])
  assert.equal(serviceSeed(makeAlert({ namespace, deployment }), [sla])?.application, application)
  assert.equal(serviceSeed(makeAlert({ service: application })), null)
  assert.equal(serviceSeed(makeAlert({ instance: application })), null)
  assert.equal(serviceSeed(makeAlert({ service: application, instance: 'gateway' })), null)
})

test('组首只有 service 时仍发现后续工作负载，优先使用完整关联', () => {
  const common = { namespace, service: 'db' }
  const alerts = [makeAlert(common), makeAlert({ ...common, deployment })]
  assert.equal(groupServiceSeed(alerts)?.deployment, deployment)
  alerts.push(makeAlert({ ...common, ...target }))
  assert.deepEqual(groupServiceSeed(alerts), { ...target, cluster: '' })
})

test('application 告警保留原名，连字符差异只影响 Deployment 候选，歧义候选全部可见', () => {
  const seed = serviceSeed(makeAlert({ application }))!
  assert.deepEqual(seed, { application, cluster: '', deployment: '', namespace: '' })
  const other = { metadata: { name: deployment, namespace: 'other' } }
  const backup = { metadata: { name: deployment + '-backup', namespace } }
  assert.deepEqual(serviceCandidates(seed, [item, backup]), [target])
  assert.deepEqual(serviceCandidates(seed, [item, other]), [target, { ...target, namespace: 'other' }])
  assert.deepEqual(serviceCandidates({ ...seed, namespace }, [item, other]), [target])
})

test('Deployment 和滚动 Pod 仅从相同集群和兼容命名空间反查应用', () => {
  const cluster = 'prod-cluster'
  const alerts = [
    makeAlert({ cluster, application }),
    makeAlert({ cluster, application: deployment, namespace: 'other' }),
    makeAlert({ application: deployment }),
  ]
  const cases: ActiveAlert['labels'][] = [{ deployment }, { pod: deployment + '-59f98c647b-rd2cw' }]
  for (const labels of cases) {
    const seed = serviceSeed(makeAlert({ cluster, namespace, ...labels }), alerts)!
    assert.deepEqual(seed, { cluster, ...target })
    assert.deepEqual(serviceCandidates(seed, [item, { metadata: { name: application, namespace } }]), [target])
  }
  assert.equal(serviceSeed(makeAlert({ pod: 'database-0' })), null)
  assert.equal(serviceSeed(makeAlert({ instance: 'example' })), null)
})

test('服务范围往返保留空 cluster，不携带告警名、实例或级别', () => {
  for (const cluster of ['', 'prod-cluster']) {
    const seed = serviceSeed(makeAlert({ cluster, application, alertname: 'JvmGc', severity: 'critical' }))!
    const rows = serviceMatchers(seed, target)
    assert.deepEqual(rows, [
      { name: 'cluster', op: '=', value: cluster },
      { name: '@service_v2', op: '=', value: JSON.stringify({ application, namespace, deployment, scopes: ALL_SERVICE_SILENCE_SCOPES }) },
    ])
    assert.deepEqual(parseServiceMatchers(rows.toReversed()), { cluster, ...target, scopes: [...ALL_SERVICE_SILENCE_SCOPES] })
    assert.equal(parseServiceMatchers(rows.slice(1)), null)
    assert.equal(parseServiceMatchers([...rows, rows[0]]), null)
    assert.equal(parseServiceMatchers([rows[0], { ...rows[1], op: '=~' }]), null)
    assert.equal(parseServiceMatchers([rows[0], { ...rows[1], value: '{' }]), null)
    for (const field of Object.keys(target)) {
      assert.deepEqual(serviceMatchers(seed, { ...target, [field]: ' ' }), [])
    }
  }
})

test('接口 SLA 告警从 annotations.service 提取应用名，非接口 SLA 不误取', () => {
  const iface = makeAlert(
    { cluster: 'prod-cluster', alert_type: 'nginx_performance', level: 'interface', path: '/api/order' },
    { service: `  ${application}  ` },
  )
  assert.deepEqual(serviceSeed(iface), {
    cluster: 'prod-cluster',
    application,
    namespace: '',
    deployment: '',
  })
  assert.deepEqual(groupServiceSeed([iface]), {
    cluster: 'prod-cluster',
    application,
    namespace: '',
    deployment: '',
  })
  assert.equal(
    serviceSeed(makeAlert({ alert_type: 'other', level: 'interface' }, { service: application })),
    null,
  )
  assert.equal(
    serviceSeed(makeAlert({ alert_type: 'nginx_performance', level: 'service' }, { service: application })),
    null,
  )
  assert.equal(
    serviceSeed(makeAlert({ alert_type: 'nginx_performance', level: 'interface' }, { service: '   ' })),
    null,
  )
})

test('4 板块 scopes 序列化：@service_v2 总是带 scopes 并按规范顺序保留，空/非法/重复拒绝', () => {
  const seed = { cluster: 'prod-cluster', application, namespace, deployment }

  assert.deepEqual(normalizeServiceScopes(undefined), [...ALL_SERVICE_SILENCE_SCOPES])
  assert.deepEqual(normalizeServiceScopes(null), [...ALL_SERVICE_SILENCE_SCOPES])
  assert.deepEqual(normalizeServiceScopes([]), [])
  assert.equal(formatServiceScopesSummary(undefined), '全部板块')
  assert.equal(formatServiceScopesSummary([]), '未选择板块')
  assert.equal(formatServiceScopesSummary(['workload', 'sla_interface']), '接口 SLA · K8s 工作负载')

  // 全选 4 项 -> 仍写出 scopes
  const allRows = serviceMatchers(seed, { ...target, scopes: ['workload', 'app_metrics', 'sla_service', 'sla_interface'] })
  assert.deepEqual(JSON.parse(allRows[1].value).scopes, [...ALL_SERVICE_SILENCE_SCOPES])
  assert.deepEqual(parseServiceMatchers(allRows), { ...seed, scopes: [...ALL_SERVICE_SILENCE_SCOPES] })

  // 部分选择 -> 规范顺序
  const partialRows = serviceMatchers(seed, { ...target, scopes: ['workload', 'sla_interface'] })
  assert.deepEqual(JSON.parse(partialRows[1].value), {
    application,
    namespace,
    deployment,
    scopes: ['sla_interface', 'workload'],
  })
  assert.deepEqual(parseServiceMatchers(partialRows), {
    ...seed,
    scopes: ['sla_interface', 'workload'],
  })

  // 空数组 -> 拒绝
  assert.deepEqual(serviceMatchers(seed, { ...target, scopes: [] }), [])
  const makeRaw = (value: unknown) => [
    { name: 'cluster', op: '=' as const, value: 'prod-cluster' },
    { name: '@service_v2', op: '=' as const, value: JSON.stringify(value) },
  ]
  assert.equal(parseServiceMatchers(makeRaw({ ...target, scopes: [] })), null)
  assert.equal(parseServiceMatchers(makeRaw({ ...target, scopes: ['unknown'] })), null)
  assert.equal(parseServiceMatchers(makeRaw({ ...target, scopes: ['workload', 'workload'] })), null)
  assert.equal(parseServiceMatchers(makeRaw({ ...target, scopes: 'workload' })), null)
})

test('按板块条件校验字段：仅工作负载可空 application，仅网关/指标可空 namespace 与 deployment', () => {
  const workloadOnlySeed = { cluster: 'prod-cluster', application: '', namespace, deployment }
  const workloadRows = serviceMatchers(workloadOnlySeed, {
    application: '',
    namespace,
    deployment,
    scopes: ['workload'],
  })
  assert.deepEqual(JSON.parse(workloadRows[1].value), {
    application: '',
    namespace,
    deployment,
    scopes: ['workload'],
  })
  assert.deepEqual(parseServiceMatchers(workloadRows), {
    ...workloadOnlySeed,
    scopes: ['workload'],
  })
  assert.deepEqual(
    serviceMatchers(workloadOnlySeed, { application: '', namespace: '', deployment, scopes: ['workload'] }),
    [],
  )

  const appOnlySeed = { cluster: 'prod-cluster', application, namespace: '', deployment: '' }
  const appRows = serviceMatchers(appOnlySeed, {
    application,
    namespace: '',
    deployment: '',
    scopes: ['sla_interface', 'sla_service'],
  })
  assert.deepEqual(JSON.parse(appRows[1].value), {
    application,
    namespace: '',
    deployment: '',
    scopes: ['sla_interface', 'sla_service'],
  })
  assert.deepEqual(parseServiceMatchers(appRows), {
    ...appOnlySeed,
    scopes: ['sla_interface', 'sla_service'],
  })
  assert.deepEqual(
    serviceMatchers(appOnlySeed, { application: ' ', namespace, deployment, scopes: ['app_metrics'] }),
    [],
  )
})

test('旧格式 @service 只覆盖原有三项，且不接受 scopes；@service_v2 必须带 scopes', () => {
  const rows = (name: string, value: unknown) => [
    { name: 'cluster', op: '=' as const, value: '' },
    { name, op: '=' as const, value: JSON.stringify(value) },
  ]
  assert.deepEqual(parseServiceMatchers(rows('@service', target))?.scopes, ['sla_service', 'app_metrics', 'workload'])
  assert.equal(parseServiceMatchers(rows('@service', { ...target, scopes: ['workload'] })), null)
  assert.equal(parseServiceMatchers(rows('@service_v2', target)), null)
})

test('换选目标按用户选定的板块推导：只收窄、不扩大', () => {
  const appOnly = { application, namespace: '', deployment: '' }
  const depOnly = { application: '', namespace, deployment }
  assert.deepEqual(scopesForTarget(undefined, depOnly), ['workload'])
  assert.equal(scopesForTarget(undefined, target), undefined)
  assert.deepEqual(scopesForTarget(undefined, appOnly), ['sla_interface', 'sla_service', 'app_metrics'])
  // 一项都不具备时保持原选择，等待手动补全
  assert.deepEqual(scopesForTarget(['workload'], appOnly), ['workload'])
  assert.deepEqual(scopesForTarget(['sla_service'], depOnly), ['sla_service'])
})

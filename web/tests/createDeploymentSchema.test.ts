import test from 'node:test'
import assert from 'node:assert/strict'

import { createDeploymentSchema, type CreateDeploymentValues } from '../src/lib/createDeploymentSchema.ts'

// R3a CreateDeployment：表单校验模型。每条规则的提示文字与迁移前 validate() 一致。
const valid: CreateDeploymentValues = {
  name: 'my-app',
  ns: 'default',
  replicas: '1',
  image: 'registry.example.com/app/nginx:1.25',
  containerPort: '8080',
  cpu: '500m',
  memory: '1Gi',
  hostNetwork: false,
  hostPort: false,
  dnsPolicy: 'ClusterFirst',
  hc: false,
  hcPath: '/healthz',
  labels: [{ k: 'app', v: 'my-app' }],
}

/** 返回 { 字段路径: 提示文字 }（同一路径取第一条） */
function errorsOf(patch: Partial<CreateDeploymentValues>): Record<string, string> {
  const r = createDeploymentSchema.safeParse({ ...valid, ...patch })
  if (r.success) return {}
  const out: Record<string, string> = {}
  for (const i of r.error.issues) out[i.path.join('.')] ??= i.message
  return out
}

test('createDeploymentSchema: 合法表单通过', () => {
  assert.equal(createDeploymentSchema.safeParse(valid).success, true)
  // 名称/镜像前后空白在迁移前也是先 trim 再校验
  assert.deepEqual(errorsOf({ name: '  my-app  ', image: '  nginx  ', cpu: ' 1 ', memory: ' 1Gi ' }), {})
})

test('name：RFC 1123 小写字母/数字/中划线', () => {
  const msg = '名称必填，仅限小写字母/数字/中划线（RFC 1123）'
  for (const bad of ['', '   ', 'My-App', '-app', 'app-', 'my_app', 'my.app', '名称']) {
    assert.deepEqual(errorsOf({ name: bad }), { name: msg }, `name=${JSON.stringify(bad)}`)
  }
  for (const ok of ['a', '0', 'a-b', 'a1-2b', 'my-app-01']) assert.deepEqual(errorsOf({ name: ok }), {}, ok)
})

test('ns：必填', () => {
  assert.deepEqual(errorsOf({ ns: '' }), { ns: '请选择命名空间' })
  assert.deepEqual(errorsOf({ ns: 'kube-system' }), {})
})

test('replicas：不小于 1 的整数（边界 0 / 1 / 小数 / 空）', () => {
  const msg = '副本数需为不小于 1 的整数'
  for (const bad of ['', '0', '-1', '1.5', 'abc']) assert.deepEqual(errorsOf({ replicas: bad }), { replicas: msg }, bad)
  for (const ok of ['1', '2', '100']) assert.deepEqual(errorsOf({ replicas: ok }), {}, ok)
})

test('image：必填（空白不算）', () => {
  assert.deepEqual(errorsOf({ image: '' }), { image: '镜像地址必填' })
  assert.deepEqual(errorsOf({ image: '   ' }), { image: '镜像地址必填' })
})

test('containerPort：1-65535 整数（边界 0 / 1 / 65535 / 65536）', () => {
  const msg = '容器端口需为 1-65535 的整数'
  for (const bad of ['', '0', '65536', '-1', '80.5', 'http']) assert.deepEqual(errorsOf({ containerPort: bad }), { containerPort: msg }, bad)
  for (const ok of ['1', '8080', '65535']) assert.deepEqual(errorsOf({ containerPort: ok }), {}, ok)
})

test('cpu：K8s quantity（500m / 0.5 / 1）', () => {
  const msg = 'CPU 格式不正确，如 500m、0.5、1'
  for (const bad of ['', '0.5m.1', '1Gi', '-1', 'abc', '500M']) assert.deepEqual(errorsOf({ cpu: bad }), { cpu: msg }, bad)
  for (const ok of ['500m', '0.5', '1', '2000m']) assert.deepEqual(errorsOf({ cpu: ok }), {}, ok)
})

test('memory：K8s quantity（512Mi / 1Gi / 字节数）', () => {
  const msg = '内存格式不正确，如 512Mi、1Gi'
  for (const bad of ['', '1G', '512mi', 'Mi', '-1Gi', '1.Gi']) assert.deepEqual(errorsOf({ memory: bad }), { memory: msg }, bad)
  for (const ok of ['512Mi', '1Gi', '134217728', '0.5Gi', '1Ei']) assert.deepEqual(errorsOf({ memory: ok }), {}, ok)
})

test('hcPath：仅在健康检查开启时校验，且须以 / 开头（字段联动）', () => {
  const msg = '健康检查路径必填，且以 / 开头'
  assert.deepEqual(errorsOf({ hc: true, hcPath: '' }), { hcPath: msg })
  assert.deepEqual(errorsOf({ hc: true, hcPath: 'healthz' }), { hcPath: msg })
  assert.deepEqual(errorsOf({ hc: true, hcPath: '   ' }), { hcPath: msg })
  assert.deepEqual(errorsOf({ hc: true, hcPath: '/' }), {})
  assert.deepEqual(errorsOf({ hc: true, hcPath: '  /healthz ' }), {})
  // 关闭时即使路径非法也不报错
  assert.deepEqual(errorsOf({ hc: false, hcPath: '' }), {})
})

test('hcPath 联动错误与其它字段错误同时出现（不因字段错误被跳过）', () => {
  assert.deepEqual(errorsOf({ name: 'Bad', hc: true, hcPath: 'x' }), {
    name: '名称必填，仅限小写字母/数字/中划线（RFC 1123）',
    hcPath: '健康检查路径必填，且以 / 开头',
  })
})

test('labels：至少一行 / 键值都填 / 键不重复，只报第一条，挂在 labels 上', () => {
  const none = '至少填写一行标签（将同时作为 selector 与 Pod 标签）'
  assert.deepEqual(errorsOf({ labels: [] }), { labels: none })
  assert.deepEqual(errorsOf({ labels: [{ k: '', v: '' }] }), { labels: none })
  assert.deepEqual(errorsOf({ labels: [{ k: ' ', v: ' ' }] }), { labels: none })

  const half = '标签的键与值均需填写'
  assert.deepEqual(errorsOf({ labels: [{ k: 'app', v: '' }] }), { labels: half })
  assert.deepEqual(errorsOf({ labels: [{ k: '', v: 'x' }] }), { labels: half })
  // 空白行被忽略，只看有内容的行
  assert.deepEqual(errorsOf({ labels: [{ k: 'app', v: 'x' }, { k: '', v: '' }] }), {})

  const dup = '标签键不能重复'
  assert.deepEqual(errorsOf({ labels: [{ k: 'app', v: 'a' }, { k: ' app ', v: 'b' }] }), { labels: dup })
  assert.deepEqual(errorsOf({ labels: [{ k: 'app', v: 'a' }, { k: 'tier', v: 'b' }] }), {})
  // 先报「键值都填」，再报重复
  assert.deepEqual(errorsOf({ labels: [{ k: 'app', v: '' }, { k: 'app', v: 'b' }] }), { labels: half })
})

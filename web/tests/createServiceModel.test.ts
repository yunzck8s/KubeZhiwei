import test from 'node:test'
import assert from 'node:assert/strict'

import {
  CREATE_SERVICE_MESSAGES as M,
  NAME_RE,
  createServiceSchema,
  type CreateServiceValues,
} from '../src/lib/createServiceModel.ts'

// 迁移前（6e059c5）CreateService.tsx 的 validate() 原样搬来当对照基准；state 全是字符串。
interface OldState {
  name: string
  ns: string
  svcType: string
  port: string
  containerPort: string
  nodePort: string
  labels: { k: string; v: string }[]
}
function oldValidate(s: OldState): string | null {
  const { name, ns, svcType, port, containerPort, nodePort, labels } = s
  if (!NAME_RE.test(name.trim())) return '名称必填，仅限小写字母/数字/中划线（RFC 1123）'
  if (!ns) return '请选择命名空间'
  const p = Number(port)
  if (!Number.isInteger(p) || p < 1 || p > 65535) return '服务端口需为 1-65535 的整数'
  const cp = Number(containerPort)
  if (!Number.isInteger(cp) || cp < 1 || cp > 65535) return '容器端口需为 1-65535 的整数'
  if (svcType === 'NodePort' && nodePort.trim()) {
    const np = Number(nodePort)
    if (!Number.isInteger(np) || np < 30000 || np > 32767) return 'NodePort 需在 30000-32767 范围内，或留空自动分配'
  }
  const rows = labels.filter((l) => l.k.trim() || l.v.trim())
  if (rows.length === 0) return '至少填写一行标签（将作为 selector 匹配 Pod）'
  if (rows.some((l) => !l.k.trim() || !l.v.trim())) return '标签的键与值均需填写'
  const keys = rows.map((l) => l.k.trim())
  if (new Set(keys).size !== keys.length) return '标签键不能重复'
  return null
}

// 新模型：数字输入框给 number | null（空 = null），与旧的字符串 state 一一对应
const num = (s: string): number | null => (s === '' ? null : Number(s))
function newValidate(s: OldState): string | null {
  const values: CreateServiceValues = {
    name: s.name,
    namespace: s.ns,
    type: s.svcType,
    port: num(s.port),
    containerPort: num(s.containerPort),
    nodePort: num(s.nodePort),
    labels: s.labels,
  }
  const r = createServiceSchema.safeParse(values)
  if (r.success) return null
  // issue 的产生顺序就是旧 validate() 的返回顺序：第一条 issue 即旧版会报的那一条
  return r.error.issues[0].message
}

const OK: OldState = {
  name: 'my-app',
  ns: 'default',
  svcType: 'ClusterIP',
  port: '80',
  containerPort: '8080',
  nodePort: '',
  labels: [{ k: 'app', v: 'my-app' }],
}

test('提示文字常量与迁移前逐字一致', () => {
  assert.equal(M.name, '名称必填，仅限小写字母/数字/中划线（RFC 1123）')
  assert.equal(M.namespace, '请选择命名空间')
  assert.equal(M.port, '服务端口需为 1-65535 的整数')
  assert.equal(M.containerPort, '容器端口需为 1-65535 的整数')
  assert.equal(M.nodePort, 'NodePort 需在 30000-32767 范围内，或留空自动分配')
  assert.equal(M.labelsEmpty, '至少填写一行标签（将作为 selector 匹配 Pod）')
  assert.equal(M.labelsBlank, '标签的键与值均需填写')
  assert.equal(M.labelsDuplicate, '标签键不能重复')
})

test('新 schema 对 40+ 组输入给出与旧 validate() 相同的第一条错误', () => {
  const cases: Partial<OldState>[] = [
    {},
    { name: '' },
    { name: '  my-app  ' },
    { name: 'My-App' },
    { name: '-a' },
    { name: 'a-' },
    { name: 'a_b' },
    { name: 'a' },
    { ns: '' },
    { port: '' },
    { port: '0' },
    { port: '1' },
    { port: '65535' },
    { port: '65536' },
    { port: '80.5' },
    { port: '-1' },
    { containerPort: '' },
    { containerPort: '0' },
    { containerPort: '70000' },
    { containerPort: '8080.1' },
    { svcType: 'NodePort', nodePort: '' },
    { svcType: 'NodePort', nodePort: '30000' },
    { svcType: 'NodePort', nodePort: '32767' },
    { svcType: 'NodePort', nodePort: '29999' },
    { svcType: 'NodePort', nodePort: '32768' },
    { svcType: 'NodePort', nodePort: '30000.5' },
    { svcType: 'NodePort', nodePort: '0' },
    { svcType: 'ClusterIP', nodePort: '1' },
    { labels: [] },
    { labels: [{ k: '', v: '' }] },
    { labels: [{ k: ' ', v: ' ' }] },
    { labels: [{ k: 'app', v: '' }] },
    { labels: [{ k: '', v: 'x' }] },
    { labels: [{ k: 'app', v: 'a' }, { k: '', v: '' }] },
    { labels: [{ k: 'app', v: 'a' }, { k: 'app', v: 'b' }] },
    { labels: [{ k: 'app', v: 'a' }, { k: ' app ', v: 'b' }] },
    { labels: [{ k: 'app', v: 'a' }, { k: 'tier', v: '' }] },
    // 多处同时出错：只报第一条，顺序 名称 → 命名空间 → 端口 → 容器端口 → NodePort → 标签
    { name: '', ns: '', port: '', containerPort: '', labels: [] },
    { ns: '', port: '', containerPort: '' },
    { port: '', containerPort: '', labels: [] },
    { containerPort: '', svcType: 'NodePort', nodePort: '1', labels: [] },
    { svcType: 'NodePort', nodePort: '1', labels: [] },
  ]
  assert.ok(cases.length >= 40)
  for (const c of cases) {
    const s = { ...OK, ...c }
    assert.equal(newValidate(s), oldValidate(s), JSON.stringify(c))
  }
})

test('合法输入通过', () => {
  assert.equal(newValidate(OK), null)
  assert.equal(newValidate({ ...OK, svcType: 'NodePort', nodePort: '30080' }), null)
})

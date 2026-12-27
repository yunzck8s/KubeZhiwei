import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import {
  SYSTEM_PROTECTED_NAMESPACES,
  isSystemProtectedNamespace,
  normalizeRemediationSettings,
  remediationActionStatusLabel,
  remediationActionTone,
  remediationPillMeta,
  remediationToolLabel,
  validateRemediationSettingsDraft,
} from '../src/lib/remediation.ts'
import { KUBEA } from '../src/lib/toolLabel.ts'

test('isSystemProtectedNamespace matches protected namespaces case-insensitively', () => {
  for (const ns of [
    'kube-system',
    '  VMKS ',
    'openebs',
    'argocd',
    'harbor',
    'longhorn-system',
    'rook-ceph',
    'istio-system',
    'kyverno',
    'gatekeeper-system',
    'kubea-system',
  ]) {
    assert.equal(isSystemProtectedNamespace(ns), true, `expected protected: ${ns}`)
  }
  assert.equal(isSystemProtectedNamespace('default'), false)
})

test('normalizeRemediationSettings fills defaults and deduplicates slices', () => {
  const norm = normalizeRemediationSettings({
    mode: 'auto',
    allowed_namespaces: [' default ', 'default', ''],
    excluded_workloads: ['order-svc', ' order-svc '],
    cooldown_minutes: 0,
    max_actions_per_hour: 0,
    external_console_url: 'https://kubea.example.com///',
  })
  assert.equal(norm.mode, 'auto')
  assert.deepEqual(norm.allowed_namespaces, ['default'])
  assert.deepEqual(norm.excluded_workloads, ['order-svc'])
  assert.equal(norm.cooldown_minutes, 60)
  assert.equal(norm.max_actions_per_hour, 5)
  assert.equal(norm.external_console_url, 'https://kubea.example.com')
})

test('validateRemediationSettingsDraft enforces allowlist and bounds', () => {
  assert.equal(
    validateRemediationSettingsDraft(normalizeRemediationSettings({ mode: 'off' })),
    null,
  )
  assert.match(
    validateRemediationSettingsDraft(normalizeRemediationSettings({ mode: 'approval' })) ?? '',
    /白名单/,
  )
  assert.match(
    validateRemediationSettingsDraft(
      normalizeRemediationSettings({ mode: 'auto', allowed_namespaces: ['kube-system'] }),
    ) ?? '',
    /安全禁区/,
  )
  assert.match(
    validateRemediationSettingsDraft(
      normalizeRemediationSettings({
        mode: 'auto',
        allowed_namespaces: ['default'],
        external_console_url: 'ftp://bad.host',
      }),
    ) ?? '',
    /http/,
  )
  assert.equal(
    validateRemediationSettingsDraft(
      normalizeRemediationSettings({
        mode: 'auto',
        allowed_namespaces: ['default'],
        cooldown_minutes: 30,
        max_actions_per_hour: 3,
        external_console_url: 'https://kubea.example.com',
      }),
    ),
    null,
  )
})

test('remediation labels and status pills project cleanly', () => {
  assert.equal(remediationToolLabel('remediate_delete_pod'), '重建异常 Pod')
  assert.equal(remediationToolLabel('remediate_rollback_deployment'), '回滚 Deployment 至上一版本')

  assert.equal(remediationPillMeta(null), null)
  assert.equal(
    remediationPillMeta({
      action_id: 'a1',
      status: 'pending_approval',
      risk_tier: 'L2',
      summary: '扩容',
    })?.label,
    '待批自愈',
  )
  assert.equal(
    remediationPillMeta({
      action_id: 'a2',
      status: 'executed',
      risk_tier: 'L1',
      summary: '重启',
    })?.label,
    '自愈已执行',
  )
  assert.equal(
    remediationActionStatusLabel({
      id: 'a1',
      tool: 'remediate_delete_pod',
      risk_tier: 'L1',
      namespace: 'default',
      target_kind: 'Pod',
      target_name: 'p1',
      summary: 's',
      reason: 'r',
      status: 'executed',
      trigger_source: 'human_approved',
      created_at: '2026-11-13T00:00:00Z',
    }),
    '已人工批准执行',
  )
  assert.equal(
    remediationPillMeta({
      action_id: 'a3',
      status: 'executing',
      risk_tier: 'L1',
      summary: '滚动重启',
    })?.label,
    '自愈执行中',
  )
  assert.equal(
    remediationActionStatusLabel({
      id: 'a3',
      tool: 'remediate_rollout_restart',
      risk_tier: 'L1',
      namespace: 'default',
      target_kind: 'Deployment',
      target_name: 'order-svc',
      summary: 's',
      reason: 'r',
      status: 'executing',
      created_at: '2026-11-13T00:00:00Z',
    }),
    '自愈执行中',
  )
  assert.equal(remediationActionTone('executing').accent, 'var(--cds-clay)')
})

test('SYSTEM_PROTECTED_NAMESPACES matches Go systemProtectedNamespaces in service/agent_provider_store.go', () => {
  const goSrc = readFileSync(new URL('../../service/agent_provider_store.go', import.meta.url), 'utf8')
  const m = /var systemProtectedNamespaces = map\[string\]bool\{([\s\S]*?)\}/.exec(goSrc)
  assert.ok(m, 'failed to locate systemProtectedNamespaces map in service/agent_provider_store.go')
  const goProtected = new Set<string>()
  for (const item of m[1].matchAll(/"([^"]+)"\s*:\s*true/g)) {
    goProtected.add(item[1])
  }
  assert.equal(goProtected.size, 21, `expected 21 protected namespaces in Go, got ${goProtected.size}`)
  assert.deepEqual([...SYSTEM_PROTECTED_NAMESPACES].toSorted(), [...goProtected].toSorted())
})

test('toolLabel.ts KUBEA registry covers all 51 Go MCP tools with no retired fetch_skill', () => {
  const goToolFiles = [
    '../../service/agent_tools.go',
    '../../service/agent_tools_extra.go',
    '../../service/agent_tools_deep_triage.go',
    '../../service/agent_tools_http_probe.go',
    '../../service/agent_tools_host.go',
    '../../service/agent_tools_notify.go',
    '../../service/agent_tools_inspection.go',
    '../../service/agent_tools_k8s_write.go',
    '../../service/agent_tools_memory.go',
    '../../service/agent_tools_log_export.go',
    '../../service/agent_tools_k8s_phase4.go',
  ]
  const goTools = new Set<string>()
  for (const rel of goToolFiles) {
    const src = readFileSync(new URL(rel, import.meta.url), 'utf8')
    for (const match of src.matchAll(/&mcp\.Tool\s*\{[\s\S]*?Name:\s*"([^"]+)"/g)) {
      goTools.add(match[1])
    }
  }
  const remSrc = readFileSync(new URL('../../service/agent_remediation.go', import.meta.url), 'utf8')
  for (const match of remSrc.matchAll(/remediationTool[A-Za-z0-9_]+\s*=\s*"([^"]+)"/g)) {
    goTools.add(match[1])
  }
  assert.equal(goTools.size, 51, `expected 51 Go MCP tools, got ${goTools.size}`)
  assert.deepEqual(Object.keys(KUBEA).toSorted(), [...goTools].toSorted())
  assert.equal('fetch_skill' in KUBEA, false, 'retired fetch_skill must not remain in KUBEA')
  assert.equal(
    KUBEA.list_crds({ group: 'victoriametrics.com', only_with_instances: true, namespace: 'monitoring' }),
    '列出自定义资源定义 · 组「victoriametrics.com」 · 仅含实例 · monitoring',
  )
  assert.equal(
    KUBEA.get_custom_resource({ crd: 'vmrules.operator.victoriametrics.com', name: 'app-rules', namespace: 'monitoring' }),
    '查看自定义资源 · vmrules.operator.victoriametrics.com/app-rules · monitoring',
  )
  assert.equal(KUBEA.list_wecom_targets({}), '列出企微群机器人')
  assert.equal(
    KUBEA.send_wecom_notification({ mode: 'html_report', title: '日常巡检' }),
    '发送企微离线 HTML 报告 · 日常巡检',
  )
  assert.equal(
    KUBEA.get_inspection_snapshot({ window: '24h' }),
    '采集集群业务全景快照 · 24h',
  )
  assert.equal(
    KUBEA.get_sla_error_details({ path: '/mainApi//bn/smart' }),
    '查看 SLA 错误明细 · /mainApi//bn/smart',
  )
  assert.equal(
    KUBEA.get_pod_logs_k8s({ namespace: 'prod', pod: 'web-0', previous: true }),
    '读取 Pod 日志 · web-0 · 上次终止',
  )
  assert.equal(
    KUBEA.get_k8s_resource({ kind: 'ingress', name: 'main-gw', namespace: 'prod' }),
    '查看 K8s ingress · main-gw',
  )
  assert.equal(
    KUBEA.http_probe_readonly({ url: 'https://mes.example.com/app.js' }),
    '只读探测 URL · https://mes.example.com/app.js',
  )
  assert.equal(
    KUBEA.get_secret_metadata({ namespace: 'prod', name: 'db-cred' }),
    '查看 Secret 键名元数据 · db-cred',
  )
  assert.equal(
    KUBEA.k8s_rollout_restart({ kind: 'Deployment', name: 'order-svc', namespace: 'prod' }),
    '滚动重启工作负载 · Deployment/order-svc',
  )
  assert.equal(
    KUBEA.k8s_scale_workload({ kind: 'Deployment', name: 'order-svc', replicas: 3 }),
    '扩缩容工作负载 · Deployment/order-svc → 3 副本',
  )
  assert.equal(
    KUBEA.k8s_rollback_workload({ name: 'order-svc', to_revision: 2 }),
    '回滚工作负载 · order-svc · rev 2',
  )
  assert.equal(
    KUBEA.k8s_delete_pod({ namespace: 'prod', pod: 'order-svc-0' }),
    '删除重建 Pod · order-svc-0',
  )
  assert.equal(
    KUBEA.k8s_patch_configmap({ namespace: 'prod', name: 'app-cfg' }),
    '修改 ConfigMap · app-cfg',
  )
  assert.equal(
    KUBEA.k8s_apply_yaml({ namespace: 'prod' }),
    '应用 K8s YAML 变更 · prod',
  )
  assert.equal(
    KUBEA.k8s_prepare_secret_update({ namespace: 'prod', name: 'db-cred' }),
    '安全更新 Secret（盲填） · db-cred',
  )
  assert.equal(KUBEA.personal_memory_list({ kind: 'instruction' }), '列出个人记忆 · 个人指令')
  assert.equal(KUBEA.personal_memory_read({ id: 'pm-1' }), '读取个人记忆 · pm-1')
  assert.equal(KUBEA.personal_memory_read({ memory_id: 'pm-3' }), '读取个人记忆 · pm-3')
  assert.equal(KUBEA.personal_memory_write({ title: '集群约定' }), '写入个人记忆 · 集群约定')
  assert.equal(KUBEA.personal_memory_delete({ id: 'pm-2' }), '失效个人记忆 · pm-2')
  assert.equal(KUBEA.personal_memory_delete({ memory_id: 'pm-4' }), '失效个人记忆 · pm-4')
  assert.equal(
    KUBEA.search_troubleshooting_experience({ keyword: 'CrashLoopBackOff' }),
    '检索全局排障经验 · CrashLoopBackOff',
  )
  assert.equal(
    KUBEA.propose_troubleshooting_experience({ title: 'Redis 连接池耗尽' }),
    '提议排障经验草稿 · Redis 连接池耗尽',
  )
})

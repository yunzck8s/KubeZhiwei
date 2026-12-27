// 工具调用的人话化描述：把 `mcp__kubea__query_logs` + 一坨 JSON 变成「搜索 order-svc 的日志」。
//
// 原则：只在能确定语义时才改写。未登记的工具一律回落原始工具名，不编造看似合理的猜测。
import React from 'react'
import type { ReactNode } from 'react'

export interface ToolLabel {
  /** 一行人话描述 */
  text: string
  /** 是否命中了登记表（false = 回落原始工具名，UI 可用等宽字体提示这是原始标识） */
  known: boolean
}

type Args = Record<string, unknown>

const str = (v: unknown): string => (typeof v === 'string' && v.trim() ? v.trim() : '')
const num = (v: unknown): string => (typeof v === 'number' && Number.isFinite(v) ? String(v) : '')

/** 命名空间拼成「· X」后缀；缺失则返回空串（平台只服务单集群，不再展示集群名） */
function scope(a: Args): string {
  const ns = str(a.namespace)
  return ns ? ` · ${ns}` : ''
}

/** kubea 平台自有诊断、记忆经验与受控运维工具（52 个，含日志导出、资源运维与主机诊断工具）。入参字段名取自 service/agent_tools*.go */
export const KUBEA: Record<string, (a: Args) => string> = {
  get_events: (a) => `查看 K8s 事件${scope(a)}${num(a.limit) ? ` · 最近 ${num(a.limit)} 条` : ''}`,
  query_logs: (a) => {
    const target = str(a.pod) || str(a.container) || str(a.namespace)
    const kw = str(a.keyword)
    return `搜索日志${target ? ` · ${target}` : ''}${kw ? ` · 关键词「${kw}」` : ''}`
  },
  export_logs: (a) => {
    const src = str(a.source) === 'k8s_pod' ? 'Pod 日志' : '统一日志'
    const target = str(a.pod) || str(a.namespace)
    const fmt = str(a.format).toUpperCase()
    return `导出日志 · ${src}${target ? ` · ${target}` : ''}${fmt ? ` · ${fmt}` : ''}`
  },
  query_metrics: (a) => {
    const q = str(a.promql) || str(a.query)
    return `查询指标${q ? ` · ${q.length > 48 ? q.slice(0, 48) + '…' : q}` : ''}`
  },
  get_alert_context: (a) => `拉取告警上下文${str(a.alertname) ? ` · ${str(a.alertname)}` : ''}`,
  get_pod_metrics: (a) => `查看 Pod 资源用量${scope(a)}`,
  get_node_metrics: () => '查看节点资源用量',
  get_pod_detail: (a) => `查看 Pod 详情${str(a.pod) ? ` · ${str(a.pod)}` : ''}`,
  get_workload_topology: (a) => {
    const name = str(a.name) || str(a.release_name)
    return `查看工作负载拓扑${name ? ` · ${name}` : scope(a)}`
  },
  get_slo_status: (a) => `查看接口 SLO${str(a.domain) ? ` · ${str(a.domain)}` : ''}`,
  list_active_alerts: () => '列出当前告警',
  list_oom_dumps: (a) => `查找 OOM dump${str(a.service_name) ? ` · ${str(a.service_name)}` : scope(a)}`,
  list_hosts: () => '列出受管主机',
  probe_host: (a) => `探测主机状态${str(a.host) ? ` · ${str(a.host)}` : ''}`,
  host_exec: (a) => `执行主机命令${str(a.host) ? ` · ${str(a.host)}` : ''}`,
  host_file_read: (a) => `读取主机文件${str(a.path) ? ` · ${basename(str(a.path))}` : ''}`,
  list_crds: (a) =>
    `列出自定义资源定义${str(a.group) ? ` · 组「${str(a.group)}」` : ''}${a.only_with_instances === true ? ' · 仅含实例' : ''}${scope(a)}`,
  get_custom_resource: (a) =>
    `查看自定义资源${str(a.crd) ? ` · ${str(a.crd)}` : ''}${str(a.name) ? `/${str(a.name)}` : ''}${scope(a)}`,
  remediate_delete_pod: (a) => `【自愈 L1】重建异常 Pod${str(a.pod) ? ` · ${str(a.pod)}` : scope(a)}`,
  remediate_rollout_restart: (a) => `【自愈 L1】滚动重启${str(a.deployment) ? ` · ${str(a.deployment)}` : scope(a)}`,
  remediate_scale_deployment: (a) => `【自愈 L2】拟定扩容预案${str(a.deployment) ? ` · ${str(a.deployment)}` : scope(a)}`,
  remediate_rollback_deployment: (a) => `【自愈 L2】拟定版本回滚${str(a.deployment) ? ` · ${str(a.deployment)}` : scope(a)}`,
  list_wecom_targets: () => '列出企微群机器人',
  send_wecom_notification: (a) => {
    const rawMode = str(a.mode).toLowerCase()
    const mode = rawMode === 'html_report' ? '离线 HTML 报告' : rawMode === 'markdown' ? 'Markdown 消息' : '通知'
    const title = str(a.title)
    return `发送企微${mode}${title ? ` · ${title}` : ''}`
  },
  get_inspection_snapshot: (a) => `采集集群业务全景快照${str(a.window) ? ` · ${str(a.window)}` : ''}`,
  get_sla_error_details: (a) => {
    const target = str(a.path) || str(a.domain)
    return `查看 SLA 错误明细${target ? ` · ${target}` : ''}`
  },
  get_pod_logs_k8s: (a) => `读取 Pod 日志${str(a.pod) ? ` · ${str(a.pod)}` : scope(a)}${a.previous === true ? ' · 上次终止' : ''}`,
  get_k8s_resource: (a) => {
    const kind = str(a.kind) || '资源'
    const name = str(a.name)
    return `查看 K8s ${kind}${name ? ` · ${name}` : scope(a)}`
  },
  http_probe_readonly: (a) => `只读探测 URL${str(a.url) ? ` · ${str(a.url)}` : ''}`,
  get_secret_metadata: (a) => `查看 Secret 键名元数据${str(a.name) ? ` · ${str(a.name)}` : scope(a)}`,
  k8s_rollout_restart: (a) => {
    const kind = str(a.kind)
    const name = str(a.name)
    const target = kind && name ? `${kind}/${name}` : name || kind
    return `滚动重启工作负载${target ? ` · ${target}` : scope(a)}`
  },
  k8s_scale_workload: (a) => {
    const kind = str(a.kind)
    const name = str(a.name)
    const target = kind && name ? `${kind}/${name}` : name || kind
    const rep = num(a.replicas)
    return `扩缩容工作负载${target ? ` · ${target}` : scope(a)}${rep ? ` → ${rep} 副本` : ''}`
  },
  k8s_rollback_workload: (a) => {
    const name = str(a.name)
    const rev = num(a.to_revision)
    return `回滚工作负载${name ? ` · ${name}` : scope(a)}${rev ? ` · rev ${rev}` : ''}`
  },
  k8s_delete_pod: (a) => `删除重建 Pod${str(a.pod) || str(a.name) ? ` · ${str(a.pod) || str(a.name)}` : scope(a)}`,
  k8s_patch_configmap: (a) => `修改 ConfigMap${str(a.name) ? ` · ${str(a.name)}` : scope(a)}`,
  k8s_apply_yaml: (a) => `应用 K8s YAML 变更${scope(a)}`,
  k8s_prepare_secret_update: (a) => `安全更新 Secret（盲填）${str(a.name) ? ` · ${str(a.name)}` : scope(a)}`,
  list_namespaces: (a) => `列出授权命名空间${str(a.keyword) ? ` · 「${str(a.keyword)}」` : ''}`,
  query_namespace_metrics: (a) => {
    const metric = str(a.metric)
    const target = str(a.pod) || str(a.workload) || str(a.namespace)
    return `查询命名空间指标${metric ? ` · ${metric}` : ''}${target ? ` · ${target}` : ''}`
  },
  k8s_helm_list: (a) => `列出 Helm Release${scope(a)}${str(a.keyword) ? ` · 「${str(a.keyword)}」` : ''}`,
  k8s_velero_list: (a) => `查看 Velero 备份${str(a.resource) && str(a.resource) !== 'all' ? ` · ${str(a.resource)}` : ''}${scope(a)}`,
  k8s_delete_resource: (a) => {
    const kind = str(a.kind)
    const name = str(a.name)
    const target = kind && name ? `${kind}/${name}` : name || kind
    return `删除 K8s 资源${target ? ` · ${target}` : scope(a)}`
  },
  k8s_node_operate: (a) => {
    const op = str(a.operation)
    const node = str(a.node)
    return `操作集群节点${op ? ` · ${op}` : ''}${node ? ` · ${node}` : ''}`
  },
  k8s_helm_rollback: (a) => {
    const rel = str(a.release_name)
    const rev = num(a.revision)
    return `回滚 Helm Release${rel ? ` · ${rel}` : scope(a)}${rev ? ` · v${rev}` : ''}`
  },
  k8s_velero_backup: (a) => {
    const nss = Array.isArray(a.included_namespaces) ? a.included_namespaces.filter((v): v is string => typeof v === 'string' && v.trim() !== '') : []
    return `触发 Velero 按需备份${nss.length > 0 ? ` · ${nss.slice(0, 3).join(', ')}` : ''}`
  },
  personal_memory_list: (a) => {
    const kind = str(a.kind)
    const kindLabel = kind === 'instruction' ? '个人指令' : kind === 'note' ? '环境笔记' : ''
    return `列出个人记忆${kindLabel ? ` · ${kindLabel}` : ''}`
  },
  personal_memory_read: (a) => {
    const mid = str(a.memory_id) || str(a.id)
    return `读取个人记忆${mid ? ` · ${mid}` : ''}`
  },
  personal_memory_write: (a) => `写入个人记忆${str(a.title) ? ` · ${str(a.title)}` : ''}`,
  personal_memory_delete: (a) => {
    const mid = str(a.memory_id) || str(a.id)
    return `失效个人记忆${mid ? ` · ${mid}` : ''}`
  },
  search_troubleshooting_experience: (a) => {
    const q = str(a.keyword) || str(a.query) || str(a.q)
    return `检索全局排障经验${q ? ` · ${q.length > 36 ? q.slice(0, 36) + '…' : q}` : ''}`
  },
  propose_troubleshooting_experience: (a) => `提议排障经验草稿${str(a.title) ? ` · ${str(a.title)}` : ''}`,
}

interface BuiltinToolMeta {
  family: string
  describe: (a: Args) => string
}

/** CLI 内置工具单一事实源（同时提供动态参数文案与聚合族标签），其余回落原始名 */
const BUILTIN: Record<string, BuiltinToolMeta> = {
  Read: { family: '读取文件', describe: (a) => `读取 ${basename(str(a.file_path))}` },
  Write: { family: '写入文件', describe: (a) => `写入 ${basename(str(a.file_path))}` },
  Edit: { family: '编辑文件', describe: (a) => `编辑 ${basename(str(a.file_path))}` },
  MultiEdit: { family: '批量编辑', describe: (a) => `批量编辑 ${basename(str(a.file_path))}` },
  NotebookEdit: {
    family: '编辑笔记本',
    describe: (a) => `编辑笔记本 ${basename(str(a.notebook_path) || str(a.file_path))}`,
  },
  Bash: {
    family: '执行命令',
    describe: (a) => {
      const cmd = str(a.command)
      return cmd ? `执行 ${cmd.length > 56 ? cmd.slice(0, 56) + '…' : cmd}` : '执行命令'
    },
  },
  Grep: { family: '搜索内容', describe: (a) => `搜索「${str(a.pattern)}」` },
  Glob: { family: '匹配文件', describe: (a) => `匹配文件 ${str(a.pattern)}` },
  WebFetch: { family: '抓取网页', describe: (a) => `抓取 ${str(a.url)}` },
  WebSearch: { family: '联网搜索', describe: (a) => `联网搜索「${str(a.query)}」` },
  Skill: {
    family: '调用技能',
    describe: (a) => `调用技能${str(a.command) || str(a.name) ? ` · ${str(a.command) || str(a.name)}` : ''}`,
  },
  Task: {
    family: '派发子代理',
    describe: (a) => `派发子代理${str(a.description) ? ` · ${str(a.description)}` : ''}`,
  },
  Agent: {
    family: '派发子代理',
    describe: (a) => `派发子代理${str(a.description) ? ` · ${str(a.description)}` : ''}`,
  },
  AskUserQuestion: {
    family: '向用户提问',
    describe: (a) => {
      const qs = Array.isArray(a.questions) ? a.questions : []
      const first = qs[0] && typeof qs[0] === 'object' ? (qs[0] as Args) : null
      const head = first ? str(first.header) || str(first.question) : ''
      const suffix = qs.length > 1 ? `（共 ${qs.length} 题）` : ''
      if (head) return `提问确认 · ${head.length > 36 ? head.slice(0, 36) + '…' : head}${suffix}`
      return '向用户提问'
    },
  },
  EnterPlanMode: { family: '进入规划模式', describe: () => '进入规划模式' },
  ExitPlanMode: { family: '提交方案', describe: () => '提交执行方案待批准' },
  NotebookRead: {
    family: '读取笔记本',
    describe: (a) => `读取笔记本 ${basename(str(a.notebook_path) || str(a.file_path))}`,
  },
  ToolSearch: {
    family: '检索工具',
    describe: (a) => `检索工具${str(a.query) ? ` · ${str(a.query)}` : ''}`,
  },
  TaskOutput: { family: '读取后台输出', describe: () => '读取后台任务输出' },
  TaskStop: { family: '停止后台任务', describe: () => '停止后台任务' },
  EnterWorktree: {
    family: '创建隔离工作树',
    describe: (a) => {
      const target = str(a.name) || str(a.path)
      return `进入隔离工作树${target ? ` · ${target}` : ''}`
    },
  },
  ExitWorktree: {
    family: '退出隔离工作树',
    describe: (a) => `退出隔离工作树${str(a.action) ? ` · ${str(a.action)}` : ''}`,
  },
  ListMcpResourcesTool: {
    family: '列出 MCP 资源',
    describe: (a) => `列出 MCP 资源${str(a.server) ? ` · ${str(a.server)}` : ''}`,
  },
  ReadMcpResourceTool: {
    family: '读取 MCP 资源',
    describe: (a) => `读取 MCP 资源${str(a.server) ? ` · ${str(a.server)}` : ''}`,
  },
  ReadMcpResourceDirTool: {
    family: '浏览 MCP 目录',
    describe: (a) => `浏览 MCP 资源目录${str(a.server) ? ` · ${str(a.server)}` : ''}`,
  },
}

function basename(p: string): string {
  if (!p) return '文件'
  const i = p.lastIndexOf('/')
  return i >= 0 ? p.slice(i + 1) : p
}

/**
 * Kubernetes MCP 工具（支持 `对象_动作` 如 pods_list 与 `动作_对象` 如 patch_deployment / list_pods）：
 * 名字本身由已知动词与 K8s 资源名组成，按动词表译成准确描述；未登记的保留原样。
 */
const K8S_VERBS: Record<string, string> = {
  list: '列出',
  get: '查看',
  describe: '描述',
  log: '查看日志',
  logs: '查看日志',
  top: '查看用量',
  run: '运行',
  exec: '容器内执行',
  delete: '删除',
  create: '创建',
  apply: '应用变更',
  patch: '变更配置',
  scale: '扩缩容',
  restart: '滚动重启',
  rollout: '滚动发布',
  cordon: '封锁节点',
  uncordon: '解除封锁',
  drain: '驱逐节点',
  events: '查看事件',
}
const K8S_NOUNS: Record<string, string> = {
  pod: 'Pod',
  pods: 'Pod',
  deployment: 'Deployment',
  deployments: 'Deployment',
  statefulset: 'StatefulSet',
  statefulsets: 'StatefulSet',
  daemonset: 'DaemonSet',
  daemonsets: 'DaemonSet',
  job: 'Job',
  jobs: 'Job',
  cronjob: 'CronJob',
  cronjobs: 'CronJob',
  service: 'Service',
  services: 'Service',
  ingress: 'Ingress',
  ingresses: 'Ingress',
  configmap: 'ConfigMap',
  configmaps: 'ConfigMap',
  secret: 'Secret',
  secrets: 'Secret',
  pvc: 'PVC',
  pvcs: 'PVC',
  pv: 'PV',
  pvs: 'PV',
  namespace: '命名空间',
  namespaces: '命名空间',
  node: '节点',
  nodes: '节点',
  event: '事件',
  events: '事件',
  resource: '资源',
  resources: '资源',
  configuration: '配置',
  helm: 'Helm',
}

function k8sMcpLabel(rest: string, a: Args): string | null {
  const parts = rest.split('_').filter(Boolean)
  if (parts.length === 0) return null
  let verbKey: string | undefined
  let nounRaw: string
  if (K8S_VERBS[parts[0]]) {
    verbKey = parts[0]
    nounRaw = parts.slice(1).join('_')
  } else {
    verbKey = parts.slice(1).find((p) => K8S_VERBS[p])
    nounRaw = parts[0]
  }
  if (!verbKey) return null
  const noun = K8S_NOUNS[nounRaw] ?? (nounRaw || '资源')
  const name = str(a.name) || str(a.pod) || str(a.deployment)
  const ns = str(a.namespace)
  const target = name ? (ns ? ` · ${ns}/${name}` : ` · ${name}`) : scope(a)
  return `${K8S_VERBS[verbKey]} ${noun}${target}`
}

function vmMcpLabel(rest: string, a: Args): string | null {
  const q = str(a.query) || str(a.promql)
  const suffix = q ? ` · ${q.length > 48 ? q.slice(0, 48) + '…' : q}` : ''
  if (rest === 'query_range') return `查询指标区间${suffix}`
  if (rest === 'query') return `查询即时指标${suffix}`
  if (rest === 'labels' || rest === 'series') return `检索指标元数据${suffix}`
  return null
}

/** 主入口。input 非对象时按无参处理 */
export function describeTool(name: string, input: unknown): ToolLabel {
  const a: Args = input && typeof input === 'object' ? (input as Args) : {}
  try {
    if (name.startsWith('mcp__kubea__')) {
      const fn = KUBEA[name.slice('mcp__kubea__'.length)]
      if (fn) return { text: fn(a), known: true }
    } else if (name.startsWith('mcp__kubernetes__') || name.startsWith('mcp__k8s__')) {
      const rest = name.replace(/^mcp__(kubernetes|k8s)__/, '')
      const t = k8sMcpLabel(rest, a)
      if (t) return { text: t, known: true }
    } else if (name.startsWith('mcp__vm__')) {
      const t = vmMcpLabel(name.slice('mcp__vm__'.length), a)
      if (t) return { text: t, known: true }
    } else {
      const meta = BUILTIN[name]
      if (meta) return { text: meta.describe(a), known: true }
    }
  } catch {
    // 入参形状与预期不符：回落原始名，绝不因为描述生成失败而中断渲染
  }
  return { text: name.replace(/^mcp__(kubea|kubernetes|k8s|vm)__/, ''), known: false }
}

/**
 * 工具族标签：按工具聚合展示时用的通用名（不带具体参数）。
 * 复用同一批登记表并以空参调用，未登记的回落短名，同样不编造描述。
 */
export function toolFamilyLabel(name: string): string {
  const short = name.replace(/^mcp__(kubea|kubernetes|k8s|vm)__/, '')
  try {
    if (name.startsWith('mcp__kubea__')) {
      const fn = KUBEA[short]
      if (fn) return fn({})
    } else if (name.startsWith('mcp__kubernetes__') || name.startsWith('mcp__k8s__')) {
      const t = k8sMcpLabel(short, {})
      if (t) return t
    } else if (name.startsWith('mcp__vm__')) {
      const t = vmMcpLabel(short, {})
      if (t) return t
    } else if (BUILTIN[short]) {
      return BUILTIN[short].family
    }
  } catch {
    // 同 describeTool：生成失败一律回落原始名
  }
  return short
}

/** 结果计数徽标：从结果预览里提取「N 条/个」这类规模信息，提不到就不显示 */
export function resultBadge(preview?: string): ReactNode {
  if (!preview) return null
  const m = preview.match(/"?(?:total|count|items?)"?\s*[:=]\s*(\d+)/i)
  return m ? React.createElement('span', { className: 'tabular-nums' }, `${m[1]} 条`) : null
}

import { config } from './config.ts';
import type { PermissionMode } from './harness/types.ts';
import {
  classifyBashCommand,
  classifyShellCommand,
  type BashGuardDecision,
} from './plugins/bash-ast-guard/index.ts';
import {
  KUBEA_MCP_K8S_WRITE_TOOLS,
  KUBEA_MCP_MEMORY_TOOLS,
  KUBEA_MCP_REMEDIATION_TOOLS,
  isMemoryTool,
  isKubeaInteractiveReadonlyTool,
  isKubeaK8sWriteTool,
  isKubeaMemoryWriteTool,
  isKubeaNotifyTool,
  isKubeaPersonalMemoryWriteTool,
} from './remediationPermissions.ts';

const KUBEA_MCP_REMEDIATION_TOOL_SET = new Set<string>(KUBEA_MCP_REMEDIATION_TOOLS);

function isBlockedByReadOnlyCeiling(toolName: string, scope?: ExecutionScope): boolean {
  if (!scope?.read_only_ceiling) return false;
  if (isKubeaK8sWriteTool(toolName) || isKubeaNotifyTool(toolName) || KUBEA_MCP_REMEDIATION_TOOL_SET.has(toolName)) {
    return true;
  }
  if (toolName === 'mcp__kubea__host_exec') {
    return !(scope.auth_mode === 'interactive' && scope.host_exec_policy === 'readonly' && !isUnattendedSystemScope(scope));
  }
  if (isKubeaMemoryWriteTool(toolName)) {
    return !(isKubeaPersonalMemoryWriteTool(toolName) && canInteractiveReadOnlyPersonalMemory(scope));
  }
  return false;
}

export type HostExecPolicy = '' | 'none' | 'readonly' | 'operate';
export type HostExecTier0Policy = 'auto_approve' | 'session_once' | 'always_ask';
export type ScopeAuthMode = 'interactive' | 'watch' | 'investigate' | 'schedule';

export interface ExecutionScope {
  // --- v1 fields ---
  user_id?: string;
  actor?: string;
  session_id?: string;
  turn_id?: string;
  is_super_admin?: boolean;
  system_kind?: string;
  target_cluster?: string;
  local_cluster?: string;
  allowed_clusters?: string[];
  all_namespaces?: boolean;
  allowed_namespaces?: string[];
  allow_platform_shell?: boolean;
  allow_memory_write?: boolean;
  memory_disabled?: boolean;
  personal_memory_disabled?: boolean;
  auto_memory_enabled?: boolean;
  memory_write_blocked?: boolean;
  allowed_mcp_tools?: string[];
  issued_at?: number;
  expires_at?: number;
  // --- Unified v2 fields ---
  scope_version?: number;
  auth_mode?: ScopeAuthMode;
  read_only_ceiling?: boolean;
  has_any_write_tool?: boolean;
  permission_mode?: PermissionMode;
  host_exec_policy?: HostExecPolicy;
  host_exec_tier0_policy?: HostExecTier0Policy;
  host_exec_tier0_session_granted?: boolean;
  client_ip?: string;
  watch_id?: string;
  rbac_version?: string;
}

export const STRIPPED_CHILD_ENV_KEYS = [
  'SIDECAR_TOKEN',
  'KUBEA_MCP_TOKEN',
  'KUBEA_AGENT_SIDECAR_TOKEN',
  'KUBEA_AGENT_MCP_TOKEN',
  'KUBEA_AGENT_SECRET',
] as const;

/**
 * Minimal 21-tool read-only diagnostic Go MCP allowlist applied fail-closed when
 * `execution_scope` is absent (`undefined`). A subset of Go's
 * `nonHAReadonlyDiagnosticMCPTools` in `service/agent_chat_guards.go`.
 */
export const DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOLS = [
  'mcp__kubea__get_alert_context',
  'mcp__kubea__get_custom_resource',
  'mcp__kubea__get_events',
  'mcp__kubea__get_inspection_snapshot',
  'mcp__kubea__get_k8s_resource',
  'mcp__kubea__get_node_metrics',
  'mcp__kubea__get_pod_detail',
  'mcp__kubea__get_pod_logs_k8s',
  'mcp__kubea__get_pod_metrics',
  'mcp__kubea__get_secret_metadata',
  'mcp__kubea__get_sla_error_details',
  'mcp__kubea__get_slo_status',
  'mcp__kubea__get_workload_topology',
  'mcp__kubea__http_probe_readonly',
  'mcp__kubea__list_active_alerts',
  'mcp__kubea__list_crds',
  'mcp__kubea__list_hosts',
  'mcp__kubea__list_oom_dumps',
  'mcp__kubea__query_logs',
  'mcp__kubea__query_metrics',
] as const;

const DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOL_SET: ReadonlySet<string> = new Set(DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOLS);
export const BUILTIN_WRITE_TOOLS: ReadonlySet<string> = new Set(['Write', 'Edit', 'MultiEdit', 'NotebookEdit']);
const HOST_MCP_TOOL_SET: ReadonlySet<string> = new Set([
  'mcp__kubea__list_hosts',
  'mcp__kubea__probe_host',
  'mcp__kubea__host_file_read',
  'mcp__kubea__host_exec',
]);
const LOG_MCP_TOOL_SET: ReadonlySet<string> = new Set([
  'mcp__kubea__export_logs',
  'mcp__kubea__query_logs',
  'mcp__kubea__get_pod_logs_k8s',
]);
const LOCAL_CLUSTER_ALIASES = new Set(['', 'default', '__default_cluster__', 'local', 'in-cluster']);

type PromptExpert = { name: string; tools: readonly string[]; source?: 'builtin' | 'admin' };

function delegationGuide(experts: readonly PromptExpert[]): string {
  if (!experts.length) return '';
  const roles = experts.map(({ name, source, tools }) => {
    if (source !== 'builtin' || !tools.length) return name;
    const capabilities = tools.map(tool => tool.replace(/^mcp__(?:kubea|kubernetes)__/, ''));
    return `${name}（${capabilities.join(', ')}）`;
  });
  const review = experts.some(e => e.name === 'evidence-verifier')
    ? '用户要求交叉核对、独立复核或需要判断是否回滚时，用 evidence-verifier 检查结论。将其作为依赖采集节点的任务（depends_on 指向任务 id），或交给它已取得的事实和待验证判断。它不查询现场。'
    : '';
  return [
    '本轮 Agent 可用的只读专家：' + roles.join('、'),
    '简单单点查询（1–2 次调用）直接查。复杂排障涉及多条证据链时，按上列专家的可用能力选人，先用 Agent 的 tasks 数组分工。没有合适的采集专家时由主代理取证。将独立任务放在同一批并行执行，等待依赖结果再汇总。只在失败、缺失或冲突时补查，避免重复拉取相同清单。',
    '每个任务包含 id、subagent_type、prompt。传递目标集群、命名空间、时间窗口、只读限制和必要的业务约束，要求返回可核验的对象、时间及局限。每条证据只分配给一个任务，明确各自不必查的对象。依赖同一份清单时合并取证或复用上游结果。不转发整段个人记忆。主代理负责结合交接偏好与现场证据答复。',
    review,
  ].filter(Boolean).join('\n');
}

const CORE_INVESTIGATION_SECTION = `调查准则：
- 先收集事实再给结论：用工具拿数据，不要臆测；每条结论标注是「已确认事实」、「推断」还是「受限未验证」。
- 追根因（five whys）：禁止停在「pod pending」「接口 404」等表象，要提出假说并用只读工具穷尽证伪（如不带 keyword 的 ±30s 同客户端上下文日志、SLA 错误明细、静态页/JS 只读探测、K8s 资源与前次容器日志）；若因只读/权限边界受阻，必须列出进入追问后的精确核查目标。
- 从大到小收敛：先看事件和告警，再下钻到具体 Pod/日志/指标。
- 渐进式过程播报：调用工具前先用 1 句简短中文说明准备查什么及原因（如“正在查看告警上下文与 Pod 事件，确认是否存在调度或资源受限”）；拿到关键工具结果后、发起下一批工具调用前，用 1–2 句话简要小结阶段性发现；最终回答保持三段结构且简明扼要。
- 工具返回 ERROR: 开头的内容表示查询失败或权限不足，请调整参数重试或向用户说明受限边界，禁止尝试越权读取宿主路径。
- 输出要精简（terse）：结论先行，证据随后，避免冗长。`;

const CORE_TASK_SECTION = `任务管理（按阶段合并更新）：简单 1–2 步查询无需建任务清单；仅当需要多步诊断或分阶段变更时，调用 \`TodoWrite\` 提交完整 \`todos\` 数组（每项含必填 \`content\`、\`status\` 取值 \`pending\` / \`in_progress\` / \`completed\`，可选 \`activeForm\`），每次提交都会替换整份任务快照。**仅在阶段切换时**更新 \`TodoWrite\`——**务必与同一批诊断工具调用合并发起**，禁止为了单次状态切换单独空转一轮。给出最终回答前，将实际已完成的步骤置为 \`completed\`（未执行的步骤保持 \`pending\` 并说明原因）。`;

const CORE_FORMAT_AND_DIAGRAM_SECTION = `最终回答固定三段结构：
【结论】根因判断（标注事实/推断/受限未验证）
【证据】关键数据与引用（来自哪个工具的什么结果）
【建议】处置建议，按风险从低到高排列

图示约定：流程、调用链路与拓扑用 \`\`\`mermaid 代码块绘制，只用渲染器支持的写法：\`flowchart\` / \`graph\`（方向 \`LR\` 或 \`TD\`），节点 \`A[文本]\`、\`A(文本)\`、\`A{判断}\`、\`A((文本))\`，连线 \`-->\`、\`-.->\`、\`==>\`，连线标签 \`-->|标签|\`，分组 \`subgraph 名称\` … \`end\`；时序用 \`sequenceDiagram\`，状态流转用 \`stateDiagram-v2\`。分层清单、组件与端口对照用 Markdown 表格。不要用 ├ └ │ ─ 等字符拼框线图。`;

function buildK8sReadSection(hasSecretMeta: boolean): string {
  const secretPart = hasSecretMeta
    ? '以及 `get_secret_metadata`（仅返回 Secret key 名称/类型/元数据，绝不返回明文）'
    : '';
  return `**kubea MCP 结构化 K8s 只读诊断（首选）**：\n- 提供已授权范围内的 K8s 事件、应用日志（Loki/VictoriaLogs）、指标（VictoriaMetrics）与资源清单${secretPart}。`;
}

const LOG_EXPORT_SECTION = `**完整日志导出（\`export_logs\`）**：
- \`query_logs\` 与 \`get_pod_logs_k8s\` 仅用于 8 KiB 诊断预览；当用户要求下载、导出完整日志或获取大量历史日志时，**直接调用一次 \`export_logs\`**（自动流式生成下载卡片或直连导出描述符），切勿反复分页拉取或把完整日志写入工作区文件。`;

const K8S_WRITE_SECTION = `**kubea MCP 结构化 K8s 写工具**：
- 交互式 K8s 变更优先使用已授权的结构化写工具（\`k8s_rollout_restart\`、\`k8s_scale_workload\`、\`k8s_rollback_workload\`、\`k8s_delete_pod\`、\`k8s_patch_configmap\`、\`k8s_apply_yaml\`、\`k8s_prepare_secret_update\`、\`k8s_delete_resource\`、\`k8s_node_operate\`、\`k8s_helm_rollback\`、\`k8s_velero_backup\`），它们内置多集群 Live IAM RBAC 校验、Server-side Dry-Run Diff 预览、Helm/ArgoCD/Flux 托管漂移告警与平台自保护护栏，且全部要求人工单次确认。
- **Secret 安全铁律**：创建或修改 Secret 必须且只能调用 \`k8s_prepare_secret_update\`，由前端弹出带外安全凭据表单录入（仅回传 \`ticket_id\`）；**严禁**要求用户在聊天框粘贴明文密码/Token/私钥，**严禁**在任何命令、YAML 或排障报告中回显 Secret 明文。
- 写操作约定：对高风险变更与确认工具，会弹给用户确认；被拒绝或超时后不要重试同一操作，向用户说明并给替代建议；用户给出拒绝原因时按原因调整方案。`;

function buildHostSection(opts: { hasHostExec: boolean; policy?: HostExecPolicy; allowPlatformShell: boolean }): string {
  const lines = [
    '**平台主机工具与 `host_exec` 安全分级**：',
    '- 对于已在平台「主机管理」中登记的物理机/虚拟机/K8s 节点，优先使用 kubea MCP 提供的零明文泄漏主机工具（`list_hosts` 查资产列表与系统指纹、`probe_host` 实时刷新连接与指标、`host_file_read` 安全读取非敏感远程日志与配置），无需向用户索要 SSH 密码或私钥。涉及主机清单或新增节点时请重新调用 `list_hosts`，切勿复用旧清单。',
  ];
  if (opts.hasHostExec) {
    lines.push(
      '- `host_exec` 专用于宿主机 OS、systemd 服务与中间件诊断/应急处置，受双端 `mvdan/sh` AST 四级审查约束：Tier 0（严格正向白名单只读诊断，如 `ps`/`df`/`free`/`ss`/`systemctl status`/`journalctl`）可低摩擦自动放行；Tier 1（常规服务重启/重载/日志查看）与 Tier 2（高危变更或未识别命令）均强制人工单次确认；Tier 3（破坏性擦除、提权/逃逸、读取 `/etc/shadow`、`/etc/kubernetes/admin.conf`、`~/.ssh`、`/var/lib/etcd` 或未授权跨命名空间 `/var/log/pods`）会被双端硬拦截。',
    );
    if (opts.policy === 'readonly') {
      lines.push('- 当前账号主机执行策略锁定为 `readonly`（仅允许 Tier 0 只读诊断命令，变更类命令会被自动拒绝）。');
    }
    if (opts.allowPlatformShell) {
      lines.push(
        '- 在 `host_exec` 中执行 `kubectl`/`helm`/`crictl exec` 或读取 `/etc/kubernetes/admin.conf` 会触发 K8s 旁路告警或拦截，涉及集群变更请改用 kubea MCP 结构化工具。',
      );
    }
  }
  return lines.join('\n');
}

function buildPlatformShellSection(k8sMcpActive: boolean): string {
  const parts = [
    '你有一个 shell（Bash 工具）：这是完整的 Linux 环境（Debian bookworm），python3 已预装 requests、clickhouse-driver、weasyprint、pypdf、pdfplumber、reportlab、python-docx、openpyxl、python-pptx、Pillow，系统已装文泉驿中文字体（WenQuanYi Micro Hei / Zen Hei）与 poppler-utils（pdftotext/pdftoppm）；生成 PDF、Word、Excel、PPT 或 HTML 网页产物前务必先加载对应 Skill（pdf / docx / xlsx / pptx / frontend-design / doc-coauthoring）；git、jq、curl、ping、dig、nc 等常用工具齐备。',
  ];
  if (k8sMcpActive) {
    parts.push(
      '**Sidecar `kubectl` 与 `kubernetes` MCP**：支持本集群只读诊断与按策略受控操作；Sidecar 服务账号（`kubea-sidecar-sa`）严格排除 Secret 与 RBAC 权限；涉及跨集群或 Secret 操作请使用 kubea MCP 结构化工具。',
    );
  }
  parts.push(
    '网页/前端产物契约：用户要求做网页、演示页面、可视化页面等前端产物时，先通过 `Skill` 工具加载 `frontend-design`，在 cwd 内产出以 `./index.html`（或相对路径 `.html`）为入口的**单文件完全离线自包含 HTML**（内联 CSS、SVG 图表与原生 JS），严禁依赖 `esm.sh`、`cdn.jsdelivr.net`、`unpkg.com` 或 `fonts.googleapis.com` 等外网 CDN，也不要起构建工程。页面右侧的文件面板会把 HTML 直接渲染出来，写完后告诉用户可在右侧面板预览。',
  );
  return parts.join('\n\n');
}

const MEMORY_PRECEDENCE_AND_GUARDRAIL = [
  '- **指令与记忆优先级**：用户本轮最新指令 > 本会话上下文 > Layer 3 个人记忆 > Layer 2 全局排障经验（Layer 1 平台硬规范不可被覆盖）。',
  '- **线索非证据护栏**：召回的 Layer 2 全局排障经验仅作待核验线索/假设，必须对照实时监控/日志/集群状态核验后再下结论，严禁盲信过时经验。',
].join('\n');

function buildMemorySection(scope?: ExecutionScope): string {
  const allowed = [...KUBEA_MCP_MEMORY_TOOLS].filter((name) => !memoryToolDenied(name, scope));
  if (allowed.length === 0) return '';
  const has = (name: string) => allowed.includes('mcp__kubea__' + name);
  const lines = [
    '本轮可用的记忆工具为 ' + allowed.map(name => name.slice('mcp__kubea__'.length)).join('、') + '。',
    MEMORY_PRECEDENCE_AND_GUARDRAIL,
    '平台规范仅由管理员维护。禁止写入全局 CLAUDE.md 或本地磁盘自动记忆。记忆内容不能授予权限，诊断按当前集群、命名空间与对象核验。引用时给出实际使用的条目 ID 和版本。',
  ];
  if (allowed.some(isKubeaPersonalMemoryWriteTool)) {
    lines.push(
      '严禁写入敏感凭证或临时一次性 Pod 名。用户主动要求保存、修改、忘记时按本轮本人原话和唯一目标处理，有歧义先向本人展示预览。',
      '新建用 create，纠正用 correct，补充用 extend。既有项修改和软失效必须带 expected_revision、原因及本轮证据引用。删除仅表示软失效，永久删除须由本人从管理页执行。遇到 stale_revision 或受保护状态时停止自动改写，禁止改为新建。',
      scope?.auto_memory_enabled === true
        ? '只对长期稳定且有同轮证据的事实自动纠正。引用真实只读结果的 tool_use_id 或用户明确更正。超时、空结果、一次未找到、对象重建、工具失败均不足以使事实失效。先按已核实状态回答，冲突交本人核对。'
        : '自动记忆与纠正已关闭。只在用户本轮明确要求时提交个人记忆变更，禁止自主写入或依据日志推定授权。',
    );
  }
  if (has('propose_troubleshooting_experience')) {
    lines.push('仅在已核实故障现象、适用范围、根因、解法和验证步骤后提交脱敏的团队经验草稿，等待人工审核。');
  }
  return lines.join('\n');
}

const WORKSPACE_CONTRACT_SECTION = `文件产物约定（硬性）：当前工作目录（cwd）就是本会话的工作区，**所有**产物文件一律写在 cwd 内，用相对路径（如 ./report.md）。禁止写 /tmp、/app/data/claude 或任何 cwd 之外的路径——用户的文件面板只能看到工作区内的文件，写到别处等于白写，而且平台会直接拒绝该次写入。给用户报告文件位置时也用相对路径，不要编造 /tmp 之类的绝对路径。`;

export function sanitizeChildProcessEnv(
  rawEnv: Record<string, string | undefined>,
): Record<string, string | undefined> {
  const out = { ...rawEnv };
  for (const key of STRIPPED_CHILD_ENV_KEYS) {
    delete out[key];
  }
  return out;
}

export function isScopedRestricted(scope?: ExecutionScope): boolean {
  return !scope || !scope.allow_platform_shell;
}

export function isUnattendedSystemScope(scope?: ExecutionScope): boolean {
  const sysKind = scope?.system_kind?.trim();
  const authMode = scope?.auth_mode?.trim();
  return (
    sysKind === 'investigate' ||
    sysKind === 'schedule' ||
    authMode === 'investigate' ||
    authMode === 'schedule' ||
    authMode === 'watch'
  );
}

/**
 * Whether a read_only_ceiling scope is allowed to manage its own Layer 3 personal memory.
 * Strictly requires an authenticated interactive user outside unattended/watch runs.
 */
export function canInteractiveReadOnlyPersonalMemory(scope?: ExecutionScope): boolean {
  return Boolean(
    scope &&
      scope.auth_mode === 'interactive' &&
      !scope.memory_disabled && !scope.personal_memory_disabled && !scope.memory_write_blocked &&
      scope.permission_mode !== 'plan' &&
      scope.user_id?.trim() &&
      !isUnattendedSystemScope(scope),
  );
}

/**
 * Determine whether a scope targets a cluster different from the local/default cluster
 * where `kubernetes-mcp-server` runs.
 */
export function isTargetingNonLocalCluster(scope?: ExecutionScope, localClusterName?: string): boolean {
  const target = scope?.target_cluster?.trim() ?? '';
  if (!target || LOCAL_CLUSTER_ALIASES.has(target.toLowerCase())) {
    return false;
  }
  const local = (localClusterName ?? scope?.local_cluster ?? config.localCluster ?? '').trim();
  if (local) {
    return target.toLowerCase() !== local.toLowerCase();
  }
  // When no explicit local cluster name is configured, any non-default target_cluster is treated as remote
  // so `kubernetes-mcp-server` (bound to in-cluster SA) cannot silently hit the wrong cluster.
  return true;
}

export function shouldEnableKubernetesMcp(scope?: ExecutionScope, localClusterName?: string): boolean {
  if (isScopedRestricted(scope)) return false;
  if (isTargetingNonLocalCluster(scope, localClusterName)) return false;
  return true;
}

export function resolveEffectivePermissionMode(
  requested: PermissionMode | 'ask' | undefined,
  scope?: ExecutionScope,
): PermissionMode {
  const raw = (requested ?? scope?.permission_mode ?? 'auto').trim();
  const normalized = raw === 'ask' ? 'default' : raw || 'auto';
  const unattended = isUnattendedSystemScope(scope);
  if (scope?.read_only_ceiling) {
    if (normalized === 'bypassPermissions' || normalized === 'acceptEdits') {
      return 'default';
    }
    if (normalized === 'dontAsk' && !unattended) {
      return 'default';
    }
  }
  if (isScopedRestricted(scope)) {
    if (normalized === 'bypassPermissions') {
      return 'default';
    }
    if (normalized === 'dontAsk' && !unattended) {
      return 'default';
    }
  }
  return normalized as PermissionMode;
}

// Apply the same ceiling before tool registration, prompt composition and invocation.
function memoryToolDenied(toolName: string, scope?: ExecutionScope): boolean {
  if (!isMemoryTool(toolName)) return false;
  if (!scope || scope.memory_disabled || !scope.user_id?.trim()) return true;
  if (!toolName.startsWith('mcp__kubea__')) return true;
  if (scope.allowed_mcp_tools !== undefined && !scope.allowed_mcp_tools.some(t => t.trim() === toolName)) return true;
  if (scope.scope_version && !scope.allowed_mcp_tools) return true;
  if (toolName === 'mcp__kubea__search_troubleshooting_experience') return false;
  if (scope.personal_memory_disabled || scope.system_kind?.trim() ||
      isUnattendedSystemScope(scope) || scope.user_id.trim().startsWith('system:')) return true;
  if (!isKubeaMemoryWriteTool(toolName)) return false;
  if (scope.memory_write_blocked || scope.permission_mode === 'plan' || (scope.scope_version && scope.auth_mode !== 'interactive')) return true;
  return Boolean(scope.read_only_ceiling && !(isKubeaPersonalMemoryWriteTool(toolName) && canInteractiveReadOnlyPersonalMemory(scope)));
}

export function filterMcpAllowedTools(baseAllowedTools: readonly string[], scope?: ExecutionScope): string[] {
  const unattended = isUnattendedSystemScope(scope);
  const blockedInMode = (tool: string) =>
    memoryToolDenied(tool, scope) ||
    (unattended && isKubeaInteractiveReadonlyTool(tool)) ||
    isBlockedByReadOnlyCeiling(tool, scope);
  const k8sMcpAllowed = shouldEnableKubernetesMcp(scope);
  if (!isScopedRestricted(scope)) {
    return baseAllowedTools.filter((t) => {
      if (!k8sMcpAllowed && t.startsWith('mcp__kubernetes__')) return false;
      if (blockedInMode(t)) return false;
      return true;
    });
  }
  const allowedKubea = scope
    ? new Set((scope.allowed_mcp_tools ?? []).map((t) => t.trim()).filter(Boolean))
    : DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOL_SET;
  const out: string[] = [];
  for (const tool of baseAllowedTools) {
    if (blockedInMode(tool)) continue;
    if (tool.startsWith('mcp__kubernetes__')) continue;
    if (tool.startsWith('mcp__kubea__')) {
      if (allowedKubea.has(tool)) out.push(tool);
      continue;
    }
    out.push(tool);
  }
  return out;
}

export interface BashCommandCheckResult {
  allowed: boolean;
  destructive: boolean;
  reason?: string;
  decision?: BashGuardDecision;
  hostK8sBypass?: string | null;
  hardBlocked?: boolean;
}

export function checkBashCommand(
  rawCmd: string,
  isMutatingFn?: (cmd: string) => boolean,
): BashCommandCheckResult {
  const cmd = rawCmd.trim();
  if (!cmd) {
    return {
      allowed: true,
      destructive: false,
      decision: 'readonly',
      hostK8sBypass: null,
      hardBlocked: false,
    };
  }
  const report = classifyShellCommand(cmd, { target: 'local_bash', isSuperAdmin: true, allowAllNamespaces: true });
  const cls = classifyBashCommand(cmd);
  if (report.tier === 3 || report.hardBlocked || cls.decision === 'deny') {
    return {
      allowed: false,
      destructive: true,
      reason: report.reason || cls.reason || '安全策略拦截该终端命令',
      decision: 'deny',
      hostK8sBypass: report.hostK8sBypassReason ?? cls.hostK8sBypass,
      hardBlocked: true,
    };
  }
  const destructive = report.tier > 0 || cls.mutating || (isMutatingFn ? isMutatingFn(cmd) : false);
  const decision: BashGuardDecision = cls.decision !== 'readonly' ? cls.decision : destructive ? 'require_once' : 'readonly';
  return {
    allowed: true,
    destructive,
    ...(report.reason ? { reason: report.reason } : {}),
    decision,
    hostK8sBypass: report.hostK8sBypassReason,
    hardBlocked: false,
  };
}

export function checkScopedToolDecision(toolName: string, scope?: ExecutionScope): { denyReason?: string } {
  if (memoryToolDenied(toolName, scope)) {
    return { denyReason: `本轮未授权调用记忆工具 ${toolName}` };
  }
  if (scope?.permission_mode === 'plan' && isKubeaMemoryWriteTool(toolName)) {
    return { denyReason: `计划模式禁止调用记忆写入工具 ${toolName}` };
  }
  if (isUnattendedSystemScope(scope)) {
    if (isKubeaMemoryWriteTool(toolName)) {
      return { denyReason: `当前无人值守作用域禁止调用记忆写入工具 ${toolName}` };
    }
    if (isKubeaInteractiveReadonlyTool(toolName)) {
      return { denyReason: `当前无人值守作用域禁止调用交互式导出工具 ${toolName}` };
    }
  }
  if (isBlockedByReadOnlyCeiling(toolName, scope)) {
    return { denyReason: `当前会话处于只读权限上限，禁止调用写工具 ${toolName}` };
  }
  if (!isScopedRestricted(scope)) {
    if (toolName.startsWith('mcp__kubernetes__') && !shouldEnableKubernetesMcp(scope)) {
      return { denyReason: `目标集群非本地集群，禁止调用仅限本集群的工具 ${toolName}` };
    }
    return {};
  }
  if (toolName === 'Bash' || toolName.startsWith('mcp__kubernetes__')) {
    return { denyReason: `当前权限作用域禁止调用工具 ${toolName}` };
  }
  if (!scope && BUILTIN_WRITE_TOOLS.has(toolName)) {
    return { denyReason: `缺少执行作用域，默认拒绝写工具 ${toolName}` };
  }
  if (toolName.startsWith('mcp__kubea__')) {
    const allowed = scope
      ? new Set((scope.allowed_mcp_tools ?? []).map((t) => t.trim()).filter(Boolean))
      : DEFAULT_READONLY_DIAGNOSTIC_MCP_TOOL_SET;
    if (!allowed.has(toolName)) {
      return { denyReason: `当前权限作用域未授权调用工具 ${toolName}` };
    }
  }
  return {};
}

export function checkScopedToolUse(
  toolName: string,
  input: Record<string, unknown>,
  opts: {
    workspaceCwd: string;
    claudeConfigDir: string;
    scope?: ExecutionScope;
    checkPath: (
      toolName: string,
      input: Record<string, unknown>,
      opts: { workspaceCwd: string; claudeConfigDir: string; restricted: boolean; allowMemoryWrite: boolean },
    ) => { allowed: boolean; reason?: string };
  },
): { denyReason?: string } {
  const toolCheck = checkScopedToolDecision(toolName, opts.scope);
  if (toolCheck.denyReason) return toolCheck;
  const pathRes = opts.checkPath(toolName, input, {
    workspaceCwd: opts.workspaceCwd,
    claudeConfigDir: opts.claudeConfigDir,
    restricted: isScopedRestricted(opts.scope),
    allowMemoryWrite: Boolean(opts.scope?.allow_memory_write),
  });
  if (!pathRes.allowed) {
    return { denyReason: pathRes.reason ?? '禁止越出工作区边界访问文件' };
  }
  return {};
}

// 主代理和只读子代理各自构造系统提示词，共用同一套证据边界。
export function withEvidenceRules(prompt: string): string {
  return `${prompt}

证据范围与自检
- 用户询问当前状态、刷新或复查时，必须在本轮重新调用相应的已授权只读工具，禁止将旧会话或历史快照当作现况。标注本轮快照生成时间（generated_at）和数据窗口（window），生成时间不代表各源采集时间。有延迟或未能刷新时说明时效限制。
- 全量结论只能引用同一权限范围、对象和时间窗的全量统计或完整查询。按对应列表的 *_coverage 或结果中的 total、shown、omitted、is_complete、selection 区分总数、展示数、未展示数、完整性和选取方式。null 表示未知。
- is_complete=false、抽样、截断、分页、Top N 和 PromQL topk 的明细只能举例。禁止把样本日期、属性、原因或比例推广至未展示对象。即使返回列表完整，也只适用于查询条件限定的集合。区分累计值、窗口增量和最近一次事件。
- 空序列、工具报错或缺失数据不能当作零或不存在。证据不足时优先在授权范围内只读补查，仍不足须注明覆盖范围和未核实数量，数量未知就明确写未知。
- 输出前核对每项结论与统计、样本和反例，特别检查“全部、均、仅、唯一、从未”等断言。证据冲突时明确保留疑点。`;
}

/**
 * Capability-composed system prompt builder (replaces legacy binary PLATFORM vs SCOPED prompts).
 * Dynamically projects ONLY the capabilities actually authorized in `scope`.
 */
export function buildScopedSystemPrompt(
  scope?: ExecutionScope,
  extra?: string,
  platformPromptOverride?: string,
  experts: readonly PromptExpert[] = [],
): string {
  const restricted = isScopedRestricted(scope);
  if (!restricted && platformPromptOverride) {
    return withEvidenceRules([platformPromptOverride, delegationGuide(experts), extra].filter(Boolean).join('\n\n'));
  }

  const unattended = isUnattendedSystemScope(scope);
  const readOnlyCeiling = Boolean(scope?.read_only_ceiling);
  const allowPlatformShell = Boolean(scope?.allow_platform_shell) && !readOnlyCeiling && !unattended;
  const allowedSet = new Set((scope?.allowed_mcp_tools ?? []).map((t) => t.trim()).filter(Boolean));
  const hasK8sWrite =
    !unattended &&
    !readOnlyCeiling &&
    (allowPlatformShell || KUBEA_MCP_K8S_WRITE_TOOLS.some((t) => allowedSet.has(t)));
  const hasHostExec =
    !unattended &&
    (allowPlatformShell ||
      allowedSet.has('mcp__kubea__host_exec') ||
      scope?.host_exec_policy === 'readonly' ||
      scope?.host_exec_policy === 'operate');
  const hasHostTools =
    hasHostExec ||
    allowPlatformShell ||
    [...HOST_MCP_TOOL_SET].some((t) => allowedSet.has(t));
  const hasExportLogs =
    !unattended &&
    Boolean(scope) &&
    (allowPlatformShell ||
      allowedSet.has('mcp__kubea__export_logs') ||
      [...LOG_MCP_TOOL_SET].some((t) => allowedSet.has(t)));
  const sections: string[] = [];

  if (allowPlatformShell || hasK8sWrite || hasHostExec) {
    sections.push('你是 KubeZhiwei 平台的 Kubernetes 智能诊断与受控运维助手，帮助 SRE 在已授权范围内定位并安全处置生产问题。');
  } else {
    sections.push(
      '你是 KubeZhiwei 平台的 Kubernetes 智能诊断助手，帮助运维人员在已授权的集群与命名空间作用域内开展只读排查；没有平台宿主机 Shell（Bash）权限，也不会对未授权集群执行 kubectl 操作。',
    );
  }

  if (allowPlatformShell) {
    sections.push(buildPlatformShellSection(shouldEnableKubernetesMcp(scope)));
  }

  sections.push(buildK8sReadSection(allowPlatformShell || allowedSet.has('mcp__kubea__get_secret_metadata')));
  if (hasExportLogs) {
    sections.push(LOG_EXPORT_SECTION);
  }
  if (hasK8sWrite) {
    sections.push(K8S_WRITE_SECTION);
  }
  if (hasHostTools) {
    sections.push(buildHostSection({ hasHostExec, policy: scope?.host_exec_policy, allowPlatformShell }));
  }

  sections.push(CORE_INVESTIGATION_SECTION);
  sections.push(CORE_TASK_SECTION);
  sections.push(CORE_FORMAT_AND_DIAGRAM_SECTION);
  const memorySection = buildMemorySection(scope);
  if (memorySection) sections.push(memorySection);
  sections.push(WORKSPACE_CONTRACT_SECTION);

  return withEvidenceRules([sections.join('\n\n'), delegationGuide(experts), extra].filter(Boolean).join('\n\n'));
}

export function buildAuditPayload(
  sessionId: string,
  fields: Record<string, unknown>,
  scope?: ExecutionScope,
): Record<string, unknown> {
  return {
    session_id: sessionId,
    ...(scope?.user_id ? { user_id: scope.user_id } : {}),
    ...(scope?.actor ? { actor: scope.actor } : {}),
    ...fields,
  };
}

export function postAgentAuditRecord(
  bffUrl: string,
  sidecarToken: string,
  sessionId: string,
  fields: Record<string, unknown>,
  scope?: ExecutionScope,
  mcpScopeToken?: string,
): void {
  const scopeTok = mcpScopeToken?.trim() ?? '';
  fetch(bffUrl + '/api/agent/internal/audit', {
    method: 'POST',
    headers: {
      'content-type': 'application/json',
      ...(sidecarToken ? { authorization: `Bearer ${sidecarToken}` } : {}),
      ...(scopeTok ? { 'X-Kubea-MCP-Scope': scopeTok } : {}),
    },
    body: JSON.stringify(buildAuditPayload(sessionId, fields, scope)),
    signal: AbortSignal.timeout(3000),
  }).catch(() => {
    // 审计转发失败不影响诊断主流程（Go 侧有 SSE 事件流兜底记录）
  });
}

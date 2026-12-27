// sidecar 运行配置（全部走环境变量；业务配置在 Go 侧，sidecar 不持有任何 LLM key）
export const config = {
  port: Number(process.env.PORT ?? 19192),
  // Go BFF → sidecar 的共享 token（Authorization: Bearer）
  token: process.env.SIDECAR_TOKEN ?? '',
  // kubea Go 进程的 MCP 工具端点
  kubeaMcpUrl: process.env.KUBEA_MCP_URL ?? 'http://127.0.0.1:19090/api/agent/mcp',
  kubeaMcpToken: process.env.KUBEA_MCP_TOKEN ?? '',
  // Pi 与直通 Shell 共用的并发会话上限
  maxConcurrentSessions: Number(process.env.MAX_CONCURRENT_SESSIONS ?? 12),
  // agent loop 最大轮次
  maxTurns: Number(process.env.AGENT_MAX_TURNS ?? 150),
  // 空闲会话回收（毫秒），默认 30 分钟
  sessionIdleTtlMs: Number(process.env.SESSION_IDLE_TTL_MS ?? 30 * 60 * 1000),
  // 模型响应停滞判定（毫秒）：纯等待模型响应期间无任何 SDK 消息超过该值即中断（默认 180s）。
  // 工具执行中/等待确认不计（iperf 类长命令、用户离开都合法）；防止上游流假死导致前端永远「生成中」
  streamStallMs: Number(process.env.STREAM_STALL_MS ?? 180_000),
  // 工具确认等待超时（毫秒），默认 30 分钟
  confirmTimeoutMs: Number(process.env.TOOL_CONFIRM_TIMEOUT_MS ?? 1_800_000),
  // 会话工作区根目录：每业务会话一个子目录（POST /chat 的 workspace_id），作为工具执行 cwd
  workspaceBase: process.env.WORKSPACE_BASE ?? '/app/data/workspaces',
  // Go BFF 地址（hooks 审计回调）
  kubeaBffUrl: process.env.KUBEA_BFF_URL ?? 'http://127.0.0.1:19090',
  // Kubernetes MCP（containers/kubernetes-mcp-server，通用集群工具，补充 kubea  curated 工具；访问级别见 k8sMcpAccess）
  k8sMcpEnabled: process.env.K8S_MCP_ENABLED !== 'false',
  // 访问级别三档：readonly=--read-only / no-destructive=--disable-destructive / full=全开放（默认）。
  // 写能力默认开放——三档工具确认体系（permission_mode）才是本 release 的闸门；非法值按 full
  k8sMcpAccess: ((): 'readonly' | 'no-destructive' | 'full' => {
    const v = process.env.K8S_MCP_ACCESS;
    return v === 'readonly' || v === 'no-destructive' ? v : 'full';
  })(),
  // Pi 内置工具面（Bash/Read/Edit/Grep 等）：full=全开放（默认，写类仍走确认体系）/ off=整体移除（只留任务清单家族）。
  builtinToolsAccess: process.env.BUILTIN_TOOLS_ACCESS === 'off' ? 'off' : 'full',
  // kubeconfig 路径；留空时 server 自动探测（in-cluster SA → 默认 ~/.kube/config）
  kubeconfigPath: process.env.KUBECONFIG_PATH ?? '',
  // 本地集群名称（可选；设置后用于识别非本地 target_cluster 并隐藏仅限本集群的 kubernetes-mcp-server）
  localCluster: (process.env.KUBEA_LOCAL_CLUSTER ?? process.env.LOCAL_CLUSTER ?? '').trim(),
  // Sidecar HA 广告 URL 与 Pod 名称（供 Go Turn Broker 路由确认/停止/插话请求）
  sidecarAdvertiseUrl: (process.env.SIDECAR_ADVERTISE_URL ?? '').trim(),
  podName: (process.env.POD_NAME ?? process.env.HOSTNAME ?? '').trim(),
  // Pi 会话条目存储后端：local=本地 JSONL / remote=Go /api/agent/internal/sessions/:id/entries
  sessionStorage: (process.env.SIDECAR_SESSION_STORAGE === 'remote' ? 'remote' : 'local') as 'local' | 'remote',
  // Pi 会话本地存储根目录
  piSessionsBase: process.env.PI_SESSIONS_BASE ?? '/app/data/pi-sessions',
} as const;

// ===== 运行时参数覆盖（Go BFF 把 UI 配置随 /chat 请求体 settings 下发）=====
// 优先级：请求体 > env（config.ts）> 内置默认。非法键值忽略并告警（不拒绝请求）。
// Go 侧全量下发键：未设置为 null（清除该键覆盖、回落 env/默认，「重置为默认」由此即时生效）；
// 每轮在分配并发槽位前应用设置。

export interface RuntimeSettings {
  max_concurrent_sessions?: number;
  agent_max_turns?: number;
  session_idle_ttl_ms?: number;
  stream_stall_ms?: number;
  k8s_mcp_enabled?: boolean;
  k8s_mcp_access?: 'readonly' | 'no-destructive' | 'full';
  builtin_tools_access?: 'full' | 'off';
  // ===== 模型与工具选项=====
  thinking_type?: 'adaptive' | 'enabled' | 'disabled';
  thinking_display?: 'summarized' | 'omitted';
  thinking_budget_tokens?: number;
  fallback_model?: string;
  max_retries?: number;
  enable_tool_search?: boolean;
  confirm_timeout_ms?: number;
  install_timeout_ms?: number;
  // ===== 旧版 Go 设置输入与 Pi 紧急熔断=====
  harness_engine?: 'claude' | 'pi';
  pi_disabled?: boolean;
  // ===== 单调递增设置版本（拒绝乱序/陈旧快照覆盖）=====
  settings_version?: number;
}

const runtimeOverrides: RuntimeSettings = {};
let appliedSettingsVersion = -1;
let piDisabledVersion = -1;

/**
 * Reset in-memory runtime overrides and monotonic version watermarks (tests only).
 */
export function resetRuntimeOverridesForTest(): void {
  for (const k of Object.keys(runtimeOverrides) as Array<keyof RuntimeSettings>) {
    delete runtimeOverrides[k];
  }
  appliedSettingsVersion = -1;
  piDisabledVersion = -1;
}

// applyRuntimeOverrides 校验并登记请求体 settings 中的合法键值
// - 旧版 Go 下发的 harness_engine 仅保留输入兼容，不参与路由。
// - 已激活的 pi_disabled: true 熔断绝不会被 null 或缺键静默清除，仅显式 pi_disabled: false 可解除。
export function applyRuntimeOverrides(raw: unknown): void {
  if (raw === undefined || raw === null) return;
  if (typeof raw !== 'object' || Array.isArray(raw)) {
    console.warn('[settings] /chat settings 必须是对象，已忽略:', typeof raw);
    return;
  }
  const s = raw as Record<string, unknown>;
  const warn = (key: string, val: unknown) => console.warn(`[settings] 忽略非法的 ${key}: ${JSON.stringify(val)}`);
  let incomingVer: number | undefined;
  if (s.settings_version !== undefined && s.settings_version !== null) {
    if (typeof s.settings_version === 'number' && Number.isFinite(s.settings_version) && s.settings_version >= 0) {
      incomingVer = s.settings_version;
    } else {
      warn('settings_version', s.settings_version);
    }
  }
  if (appliedSettingsVersion >= 0) {
    if (incomingVer === undefined) {
      warn(
        `settings_version (missing version while applied=${appliedSettingsVersion}; ignoring entire snapshot)`,
        s.settings_version,
      );
      return;
    }
    if (incomingVer < appliedSettingsVersion) {
      warn(
        `settings_version (stale ${incomingVer} < applied ${appliedSettingsVersion}; ignoring entire snapshot)`,
        incomingVer,
      );
      return;
    }
  }
  for (const k of [
    'max_concurrent_sessions',
    'agent_max_turns',
    'session_idle_ttl_ms',
    'stream_stall_ms',
    'thinking_budget_tokens',
    'confirm_timeout_ms',
    'install_timeout_ms',
  ] as const) {
    const v = s[k];
    if (v === undefined) continue;
    if (v === null) { delete runtimeOverrides[k]; continue; }
    if (typeof v === 'number' && Number.isFinite(v) && v > 0) runtimeOverrides[k] = v;
    else warn(k, v);
  }
  if (s.k8s_mcp_enabled !== undefined) {
    if (s.k8s_mcp_enabled === null) delete runtimeOverrides.k8s_mcp_enabled;
    else if (typeof s.k8s_mcp_enabled === 'boolean') runtimeOverrides.k8s_mcp_enabled = s.k8s_mcp_enabled;
    else warn('k8s_mcp_enabled', s.k8s_mcp_enabled);
  }
  if (s.k8s_mcp_access !== undefined) {
    if (s.k8s_mcp_access === null) delete runtimeOverrides.k8s_mcp_access;
    else if (s.k8s_mcp_access === 'readonly' || s.k8s_mcp_access === 'no-destructive' || s.k8s_mcp_access === 'full') runtimeOverrides.k8s_mcp_access = s.k8s_mcp_access;
    else warn('k8s_mcp_access', s.k8s_mcp_access);
  }
  if (s.builtin_tools_access !== undefined) {
    if (s.builtin_tools_access === null) delete runtimeOverrides.builtin_tools_access;
    else if (s.builtin_tools_access === 'full' || s.builtin_tools_access === 'off') runtimeOverrides.builtin_tools_access = s.builtin_tools_access;
    else warn('builtin_tools_access', s.builtin_tools_access);
  }
  if (s.thinking_type !== undefined) {
    if (s.thinking_type === null) delete runtimeOverrides.thinking_type;
    else if (s.thinking_type === 'adaptive' || s.thinking_type === 'enabled' || s.thinking_type === 'disabled') runtimeOverrides.thinking_type = s.thinking_type;
    else warn('thinking_type', s.thinking_type);
  }
  if (s.thinking_display !== undefined) {
    if (s.thinking_display === null) delete runtimeOverrides.thinking_display;
    else if (s.thinking_display === 'summarized' || s.thinking_display === 'omitted') runtimeOverrides.thinking_display = s.thinking_display;
    else warn('thinking_display', s.thinking_display);
  }
  if (s.fallback_model !== undefined) {
    if (s.fallback_model === null) delete runtimeOverrides.fallback_model;
    else if (typeof s.fallback_model === 'string') runtimeOverrides.fallback_model = s.fallback_model;
    else warn('fallback_model', s.fallback_model);
  }
  // max_retries 允许 0（不重试），不能走上面「必须 > 0」的数值循环
  if (s.max_retries !== undefined) {
    if (s.max_retries === null) delete runtimeOverrides.max_retries;
    else if (typeof s.max_retries === 'number' && Number.isInteger(s.max_retries) && s.max_retries >= 0) runtimeOverrides.max_retries = s.max_retries;
    else warn('max_retries', s.max_retries);
  }
  if (s.enable_tool_search !== undefined) {
    if (s.enable_tool_search === null) delete runtimeOverrides.enable_tool_search;
    else if (typeof s.enable_tool_search === 'boolean') runtimeOverrides.enable_tool_search = s.enable_tool_search;
    else warn('enable_tool_search', s.enable_tool_search);
  }
  if (s.pi_disabled !== undefined) {
    if (s.pi_disabled === null) {
      // Fail-closed breaker invariant: null/omitted NEVER clears an active pi_disabled === true breaker.
      if (runtimeOverrides.pi_disabled === true) {
        warn('pi_disabled (null cannot clear active breaker; explicit false required)', s.pi_disabled);
      } else {
        delete runtimeOverrides.pi_disabled;
      }
    } else if (typeof s.pi_disabled === 'boolean') {
      if (s.pi_disabled === true) {
        runtimeOverrides.pi_disabled = true;
        if (incomingVer !== undefined) {
          piDisabledVersion = Math.max(piDisabledVersion, incomingVer);
        }
      } else if (runtimeOverrides.pi_disabled === true) {
        const canClear =
          incomingVer !== undefined ? incomingVer > piDisabledVersion : piDisabledVersion < 0;
        if (canClear) {
          runtimeOverrides.pi_disabled = false;
        } else {
          warn(
            `pi_disabled (refusing to clear active breaker at version ${piDisabledVersion} with version ${String(incomingVer)})`,
            s.pi_disabled,
          );
        }
      } else {
        runtimeOverrides.pi_disabled = false;
      }
    } else warn('pi_disabled', s.pi_disabled);
  }
  if (incomingVer !== undefined && incomingVer > appliedSettingsVersion) {
    appliedSettingsVersion = incomingVer;
    runtimeOverrides.settings_version = incomingVer;
  }
}

// effectiveSettings 合并运行时覆盖与启动配置（override ?? config）
export function effectiveSettings() {
  return {
    maxConcurrentSessions: runtimeOverrides.max_concurrent_sessions ?? config.maxConcurrentSessions,
    maxTurns: runtimeOverrides.agent_max_turns ?? config.maxTurns,
    sessionIdleTtlMs: runtimeOverrides.session_idle_ttl_ms ?? config.sessionIdleTtlMs,
    streamStallMs: runtimeOverrides.stream_stall_ms ?? config.streamStallMs,
    k8sMcpEnabled: runtimeOverrides.k8s_mcp_enabled ?? config.k8sMcpEnabled,
    k8sMcpAccess: runtimeOverrides.k8s_mcp_access ?? config.k8sMcpAccess,
    builtinToolsAccess: runtimeOverrides.builtin_tools_access ?? config.builtinToolsAccess,
    // 模型与工具选项的内置默认值集中在此，与上面的运行时覆盖同一套「override ?? default」规则
    thinkingType: runtimeOverrides.thinking_type ?? 'adaptive',
    thinkingDisplay: runtimeOverrides.thinking_display ?? 'summarized',
    thinkingBudgetTokens: runtimeOverrides.thinking_budget_tokens,
    fallbackModel: runtimeOverrides.fallback_model ?? '',
    maxRetries: runtimeOverrides.max_retries ?? 2,
    enableToolSearch: runtimeOverrides.enable_tool_search ?? false,
    // 30 分钟：回合可在后台跑（Go broker 接管），切走后仍来得及确认
    confirmTimeoutMs: runtimeOverrides.confirm_timeout_ms ?? config.confirmTimeoutMs,
    installTimeoutMs: runtimeOverrides.install_timeout_ms ?? 10 * 60_000,
    piDisabled: runtimeOverrides.pi_disabled ?? false,
  };
}

// Sidecar 运行参数卡片：按「排查深度 / 响应与卡死保护 / 并发与排队保护」三组展示；留空或「默认」跟随内置默认值。
import { useCallback, useEffect, useState } from 'react'
import { getSidecarSettings, updateSidecarSettings } from '../../api/ai'
import type { SidecarSettings } from '../../api/ai'
import { Card, CardTitle, CdsButton, Loading } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { Switch } from '../../components/ui/switch'
import { useMessage } from '../../components/ui/use-message'
import { MONO } from '../../lib/format'
import { DEFAULT_OPT, fromOpt, toOpt } from './sidecarOpt'

const SIDECAR_DEFAULTS = {
  max_concurrent_sessions: 12,
  agent_max_turns: 150,
  session_idle_ttl_ms: 1800000,
  stream_stall_ms: 180000,
  k8s_mcp_enabled: false,
  k8s_mcp_access: 'readonly',
  builtin_tools_access: 'full',
  thinking_budget_tokens: 8192,
  max_retries: 2,
  confirm_timeout_ms: 1800000,
  install_timeout_ms: 600000,
  thinking_type: 'adaptive',
  thinking_display: 'summarized',
  enable_tool_search: true,
  auto_dream_enabled: false,
  pi_disabled: false,
  host_exec_tier0_policy: 'auto_approve',
  host_exec_require_non_root_for_normal_users: false,
} as const

const SIDECAR_NUM_KEYS = [
  'max_concurrent_sessions',
  'agent_max_turns',
  'session_idle_ttl_ms',
  'stream_stall_ms',
  'confirm_timeout_ms',
  'install_timeout_ms',
  'max_retries',
  'thinking_budget_tokens',
] as const

type SidecarNumKey = (typeof SIDECAR_NUM_KEYS)[number]

const SIDECAR_NUM_LABEL: Record<SidecarNumKey, string> = {
  agent_max_turns: '个人对话默认最大轮次',
  session_idle_ttl_ms: '会话空闲回收 TTL（毫秒）',
  thinking_budget_tokens: '固定思考预算上限（Tokens）',
  stream_stall_ms: '流式响应停滞超时（毫秒）',
  confirm_timeout_ms: '工具确认等待超时（毫秒）',
  install_timeout_ms: '技能安装硬超时（毫秒）',
  max_retries: '上游接口自动重试次数',
  max_concurrent_sessions: 'Sidecar 全局最大并发会话数',
}

function formatDurationHint(raw: string, fallbackMs: number): string {
  const n = raw.trim() ? Number(raw.trim()) : fallbackMs
  if (!Number.isFinite(n) || n <= 0) return ''
  if (n >= 60_000) {
    const mins = (n / 60_000).toFixed(n % 60_000 === 0 ? 0 : 1)
    return `约 ${mins} 分钟`
  }
  return `约 ${(n / 1000).toFixed(0)} 秒`
}

export function SidecarCard() {
  const message = useMessage()
  const [loaded, setLoaded] = useState(false)
  const [loadErr, setLoadErr] = useState('')
  const [saveErr, setSaveErr] = useState('')
  const [saving, setSaving] = useState(false)
  const [settings, setSettings] = useState<SidecarSettings>({})
  const [loadedPiDisabled, setLoadedPiDisabled] = useState(false)
  const [nums, setNums] = useState<Record<SidecarNumKey, string>>(() =>
    Object.fromEntries(SIDECAR_NUM_KEYS.map((k) => [k, ''])) as Record<SidecarNumKey, string>,
  )

  const applyLoadedSettings = useCallback((d?: SidecarSettings | null) => {
    const s = d ?? {}
    setSettings(s)
    setLoadedPiDisabled(Boolean(s.pi_disabled))
    setNums(
      Object.fromEntries(
        SIDECAR_NUM_KEYS.map((k) => [k, s[k] != null ? String(s[k]) : '']),
      ) as Record<SidecarNumKey, string>,
    )
    setLoadErr('')
    setLoaded(true)
  }, [])

  const reload = useCallback(() => {
    getSidecarSettings()
      .then((d) => applyLoadedSettings(d))
      .catch((e: Error) => {
        setLoadErr(e.message)
        setLoaded(true)
      })
  }, [applyLoadedSettings])
  useEffect(reload, [reload])

  const save = async () => {
    const body: SidecarSettings = {}
    for (const key of SIDECAR_NUM_KEYS) {
      const t = nums[key].trim()
      if (!t) continue
      if (!/^\d+$/.test(t)) {
        message.error(`${SIDECAR_NUM_LABEL[key]}需为非负整数`)
        return
      }
      body[key] = Number(t)
    }
    if (settings.k8s_mcp_enabled !== undefined) body.k8s_mcp_enabled = settings.k8s_mcp_enabled
    if (settings.k8s_mcp_access) body.k8s_mcp_access = settings.k8s_mcp_access
    if (settings.builtin_tools_access) body.builtin_tools_access = settings.builtin_tools_access
    if (settings.thinking_type) body.thinking_type = settings.thinking_type
    if (settings.thinking_display) body.thinking_display = settings.thinking_display
    if (settings.fallback_model?.trim()) body.fallback_model = settings.fallback_model.trim()
    if (settings.enable_tool_search !== undefined) body.enable_tool_search = settings.enable_tool_search
    if (settings.auto_memory_enabled !== undefined) body.auto_memory_enabled = settings.auto_memory_enabled
    if (settings.host_exec_tier0_policy) body.host_exec_tier0_policy = settings.host_exec_tier0_policy
    if (settings.host_exec_require_non_root_for_normal_users !== undefined) {
      body.host_exec_require_non_root_for_normal_users = settings.host_exec_require_non_root_for_normal_users
    }
    body.harness_engine = 'pi'
    if (settings.pi_disabled !== undefined) body.pi_disabled = settings.pi_disabled
    if (loadedPiDisabled && settings.pi_disabled === false) body.clear_pi_disabled = true
    if (typeof settings.settings_version === 'number') body.expected_version = settings.settings_version
    body.auto_dream_enabled = settings.auto_dream_enabled ?? SIDECAR_DEFAULTS.auto_dream_enabled
    setSaving(true)
    setSaveErr('')
    try {
      await updateSidecarSettings(body)
      const persisted = await getSidecarSettings()
      applyLoadedSettings(persisted)
      const mismatchPi =
        body.pi_disabled !== undefined && Boolean(persisted?.pi_disabled) !== body.pi_disabled
      const mismatchEngine =
        body.harness_engine !== undefined && persisted?.harness_engine !== body.harness_engine
      if (mismatchPi || mismatchEngine) {
        const warnText = '参数已提交，但服务端回读的引擎或熔断状态与提交值不一致，请确认当前版本兼容状态'
        setSaveErr(warnText)
        message.warning(warnText)
      } else {
        message.success('运行参数已保存并回读确认，下一轮对话生效')
      }
    } catch (e) {
      const errText = (e as Error).message || '保存或回读运行参数失败'
      setSaveErr(errText)
      message.error(errText)
    } finally {
      setSaving(false)
    }
  }

  const resetAll = async () => {
    const keepCircuitBreaker = loadedPiDisabled
    const body: SidecarSettings = {
      ...(settings.auto_memory_enabled !== undefined ? { auto_memory_enabled: settings.auto_memory_enabled } : {}),
      ...(typeof settings.settings_version === 'number' ? { expected_version: settings.settings_version } : {}),
      ...(keepCircuitBreaker ? { pi_disabled: true } : {}),
    }
    setSaving(true)
    setSaveErr('')
    try {
      await updateSidecarSettings(body)
      const persisted = await getSidecarSettings()
      applyLoadedSettings(persisted)
      if (keepCircuitBreaker) {
        message.warning('已重置常规参数；为防误放行，Pi 紧急熔断开关仍保持开启')
      } else {
        message.success('已重置为平台默认参数并回读确认')
      }
    } catch (e) {
      const errText = (e as Error).message || '重置运行参数失败'
      setSaveErr(errText)
      message.error(errText)
    } finally {
      setSaving(false)
    }
  }

  const switchRow = (
    label: string,
    checked: boolean,
    isSet: boolean,
    onToggle: (v: boolean) => void,
    onReset: () => void,
  ) => (
    <div className="flex items-center gap-1.5">
      <Switch size="sm" aria-label={label} checked={checked} onCheckedChange={onToggle} />
      <span style={{ fontSize: 12, fontWeight: 500, color: 'var(--cds-text-secondary)' }}>{label}</span>
      {isSet ? (
        <CdsButton variant="ghost" size="xxs" style={{ color: 'var(--cds-interact-text)' }} onClick={onReset}>
          重置
        </CdsButton>
      ) : (
        <Badge>默认</Badge>
      )}
    </div>
  )

  const fieldLabel: React.CSSProperties = {
    fontSize: 12,
    fontWeight: 500,
    color: 'var(--cds-text-secondary)',
    marginBottom: 5,
  }
  const fieldHint: React.CSSProperties = {
    fontSize: 11,
    color: 'var(--cds-text-tertiary)',
    marginTop: 4,
  }
  const groupCardStyle: React.CSSProperties = {
    background: 'var(--cds-surface-3)',
    borderRadius: 'var(--cds-radius)',
    padding: '14px 16px',
    marginBottom: 14,
  }
  const groupTitleStyle: React.CSSProperties = {
    fontSize: 13,
    fontWeight: 600,
    color: 'var(--cds-text-primary)',
    marginBottom: 2,
  }
  const groupDescStyle: React.CSSProperties = {
    fontSize: 12,
    color: 'var(--cds-text-tertiary)',
    marginBottom: 12,
  }

  return (
    <Card>
      <CardTitle>Sidecar 运行治理参数</CardTitle>
      <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: -8, marginBottom: 14 }}>
        按排查深度、响应卡死保护与并发排队保护三大域管控知微侧车；留空或「默认」表示跟随内置最佳实践
      </div>

      {loadErr ? (
        <Alert
          tone="error"
          showIcon
          title={loadErr}
          action={
            <CdsButton size="sm" onClick={reload}>
              重试
            </CdsButton>
          }
        />
      ) : !loaded ? (
        <Loading label="加载运行参数…" />
      ) : (
        <>
          {/* 分组 0：执行引擎与紧急熔断 */}
          <div style={groupCardStyle}>
            <div style={groupTitleStyle}>执行引擎与紧急熔断</div>
            <div style={groupDescStyle}>
              会话统一使用 Pi Agent。紧急禁用后，历史会话仍可查看。
            </div>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: 12, alignItems: 'end' }}>
              <div>
                <div style={fieldLabel}>执行引擎</div>
                <strong>Pi Agent</strong>
              </div>
              <div style={{ paddingBottom: 6 }}>
                {switchRow(
                  '紧急禁用 Pi 引擎',
                  settings.pi_disabled ?? SIDECAR_DEFAULTS.pi_disabled,
                  settings.pi_disabled !== undefined,
                  (v) => setSettings({ ...settings, pi_disabled: v }),
                  () => setSettings({ ...settings, pi_disabled: loadedPiDisabled ? false : undefined }),
                )}
              </div>
            </div>
            {settings.pi_disabled === true && (
              <div style={{ marginTop: 10 }}>
                <Alert
                  tone="warning"
                  showIcon
                  title="Pi 引擎紧急熔断已开启：新建与存量 Pi 回合将被拦截，历史会话保持只读；不会随参数重置自动解除。"
                />
              </div>
            )}
            {loadedPiDisabled && settings.pi_disabled === false && (
              <div style={{ marginTop: 10 }}>
                <Alert
                  tone="warning"
                  showIcon
                  title="已标记解除 Pi 引擎紧急熔断；点击「保存参数」后将显式提交 clear_pi_disabled 并恢复 Pi 会话。"
                />
              </div>
            )}
            {settings.harness_engine === 'claude' && (
              <div style={{ marginTop: 10 }}>
                <Alert
                  tone="info"
                  showIcon
                  title="旧设置中仍有 Claude SDK 过渡值。保存参数时将自动迁移为 Pi Agent。"
                />
              </div>
            )}
          </div>

          {/* 分组 1：排查深度 */}
          <div style={groupCardStyle}>
            <div style={groupTitleStyle}>1. 排查深度与思维链预算</div>
            <div style={groupDescStyle}>
              个人对话默认上限 150 轮（超限可平滑暂停并续接），无人值守告警自动分诊固定上限 60 轮
            </div>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(210px, 1fr))', gap: 12 }}>
              <div>
                <div style={fieldLabel}>{SIDECAR_NUM_LABEL.agent_max_turns}</div>
                <Input
                  aria-label={SIDECAR_NUM_LABEL.agent_max_turns}
                  style={{ fontFamily: MONO }}
                  value={nums.agent_max_turns}
                  placeholder={String(SIDECAR_DEFAULTS.agent_max_turns)}
                  onValueChange={(v) => setNums({ ...nums, agent_max_turns: v })}
                />
                <div style={fieldHint}>默认 150 轮；告警自动分诊固定 60 轮</div>
              </div>
              <div>
                <div style={fieldLabel}>{SIDECAR_NUM_LABEL.session_idle_ttl_ms}</div>
                <Input
                  aria-label={SIDECAR_NUM_LABEL.session_idle_ttl_ms}
                  style={{ fontFamily: MONO }}
                  value={nums.session_idle_ttl_ms}
                  placeholder={String(SIDECAR_DEFAULTS.session_idle_ttl_ms)}
                  onValueChange={(v) => setNums({ ...nums, session_idle_ttl_ms: v })}
                />
                <div style={fieldHint} className="tabular-nums">
                  默认 1800000 ms（{formatDurationHint(nums.session_idle_ttl_ms, SIDECAR_DEFAULTS.session_idle_ttl_ms)}）
                </div>
              </div>
              <div>
                <div style={fieldLabel}>思考模式</div>
                <Select
                  aria-label="思考模式"
                  value={toOpt(settings.thinking_type)}
                  options={[
                    { value: DEFAULT_OPT, label: '跟随默认（自适应）' },
                    { value: 'adaptive', label: '自适应（模型自行决定是否思考）' },
                    { value: 'enabled', label: '强制开启（使用固定思考预算）' },
                    { value: 'disabled', label: '关闭扩展思考' },
                  ]}
                  onValueChange={(v) => setSettings({ ...settings, thinking_type: fromOpt(v) as SidecarSettings['thinking_type'] })}
                />
              </div>
              <div>
                <div style={fieldLabel}>思考展示</div>
                <Select
                  aria-label="思考展示"
                  value={toOpt(settings.thinking_display)}
                  options={[
                    { value: DEFAULT_OPT, label: '跟随默认（回传思考摘要）' },
                    { value: 'summarized', label: '回传思考摘要' },
                    { value: 'omitted', label: '隐藏思考过程' },
                  ]}
                  onValueChange={(v) => setSettings({ ...settings, thinking_display: fromOpt(v) as SidecarSettings['thinking_display'] })}
                />
              </div>
              <div>
                <div style={fieldLabel}>{SIDECAR_NUM_LABEL.thinking_budget_tokens}</div>
                <Input
                  aria-label={SIDECAR_NUM_LABEL.thinking_budget_tokens}
                  style={{ fontFamily: MONO }}
                  value={nums.thinking_budget_tokens}
                  placeholder={String(SIDECAR_DEFAULTS.thinking_budget_tokens)}
                  onValueChange={(v) => setNums({ ...nums, thinking_budget_tokens: v })}
                />
                <div style={fieldHint}>仅思考模式设为「强制开启」时生效</div>
              </div>
            </div>
          </div>

          {/* 分组 2：响应与卡死保护 */}
          <div style={groupCardStyle}>
            <div style={groupTitleStyle}>2. 响应与卡死保护</div>
            <div style={groupDescStyle}>
              防止上游 SSE 假死或审批长期挂起占满工作槽位；工具执行本身（如长耗时命令）不计入流停滞时间
            </div>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(210px, 1fr))', gap: 12 }}>
              <div>
                <div style={fieldLabel}>{SIDECAR_NUM_LABEL.stream_stall_ms}</div>
                <Input
                  aria-label={SIDECAR_NUM_LABEL.stream_stall_ms}
                  style={{ fontFamily: MONO }}
                  value={nums.stream_stall_ms}
                  placeholder={String(SIDECAR_DEFAULTS.stream_stall_ms)}
                  onValueChange={(v) => setNums({ ...nums, stream_stall_ms: v })}
                />
                <div style={fieldHint} className="tabular-nums">
                  默认 180000 ms（{formatDurationHint(nums.stream_stall_ms, SIDECAR_DEFAULTS.stream_stall_ms)}）
                </div>
              </div>
              <div>
                <div style={fieldLabel}>{SIDECAR_NUM_LABEL.confirm_timeout_ms}</div>
                <Input
                  aria-label={SIDECAR_NUM_LABEL.confirm_timeout_ms}
                  style={{ fontFamily: MONO }}
                  value={nums.confirm_timeout_ms}
                  placeholder={String(SIDECAR_DEFAULTS.confirm_timeout_ms)}
                  onValueChange={(v) => setNums({ ...nums, confirm_timeout_ms: v })}
                />
                <div style={fieldHint} className="tabular-nums">
                  默认 1800000 ms（{formatDurationHint(nums.confirm_timeout_ms, SIDECAR_DEFAULTS.confirm_timeout_ms)}）
                </div>
              </div>
              <div>
                <div style={fieldLabel}>{SIDECAR_NUM_LABEL.install_timeout_ms}</div>
                <Input
                  aria-label={SIDECAR_NUM_LABEL.install_timeout_ms}
                  style={{ fontFamily: MONO }}
                  value={nums.install_timeout_ms}
                  placeholder={String(SIDECAR_DEFAULTS.install_timeout_ms)}
                  onValueChange={(v) => setNums({ ...nums, install_timeout_ms: v })}
                />
                <div style={fieldHint} className="tabular-nums">
                  默认 600000 ms（{formatDurationHint(nums.install_timeout_ms, SIDECAR_DEFAULTS.install_timeout_ms)}）
                </div>
              </div>
              <div>
                <div style={fieldLabel}>{SIDECAR_NUM_LABEL.max_retries}</div>
                <Input
                  aria-label={SIDECAR_NUM_LABEL.max_retries}
                  style={{ fontFamily: MONO }}
                  value={nums.max_retries}
                  placeholder={String(SIDECAR_DEFAULTS.max_retries)}
                  onValueChange={(v) => setNums({ ...nums, max_retries: v })}
                />
                <div style={fieldHint}>默认 2 次；建议保持较小值以便快速触发降级切换</div>
              </div>
              <div>
                <div style={fieldLabel}>全局回退模型标识（可选）</div>
                <Input
                  aria-label="全局回退模型标识"
                  style={{ fontFamily: MONO }}
                  value={settings.fallback_model ?? ''}
                  placeholder="留空表示按场景降级链或直接提示切换"
                  onValueChange={(v) => setSettings({ ...settings, fallback_model: v })}
                />
              </div>
            </div>
          </div>

          {/* 分组 3：并发与排队保护 + 工具能力开关 */}
          <div style={groupCardStyle}>
            <div style={groupTitleStyle}>3. 并发、排队保护与工具边界</div>
            <div style={groupDescStyle}>
              控制面默认保留单人 3 并发 + 最多 30s 排队等待，并与 Sidecar 全局并发池联动防止内存过载
            </div>
            <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: 12, marginBottom: 14 }}>
              <div>
                <div style={fieldLabel}>{SIDECAR_NUM_LABEL.max_concurrent_sessions}</div>
                <Input
                  aria-label={SIDECAR_NUM_LABEL.max_concurrent_sessions}
                  style={{ fontFamily: MONO }}
                  value={nums.max_concurrent_sessions}
                  placeholder={String(SIDECAR_DEFAULTS.max_concurrent_sessions)}
                  onValueChange={(v) => setNums({ ...nums, max_concurrent_sessions: v })}
                />
                <div style={fieldHint} className="tabular-nums">
                  默认 12 并发（每活跃子进程约占 1 GiB 内存）；单人默认上限 3 / 排队 30s
                </div>
              </div>
              <div>
                <div style={fieldLabel}>集群工具访问权限</div>
                <Select
                  aria-label="集群工具访问权限"
                  value={toOpt(settings.k8s_mcp_access)}
                  options={[
                    { value: DEFAULT_OPT, label: '跟随默认（只读权限）' },
                    { value: 'readonly', label: '只读权限' },
                    { value: 'no-destructive', label: '禁止破坏性操作' },
                    { value: 'full', label: '完整权限' },
                  ]}
                  onValueChange={(v) => setSettings({ ...settings, k8s_mcp_access: fromOpt(v) as SidecarSettings['k8s_mcp_access'] })}
                />
              </div>
            </div>

            <div className="flex flex-wrap items-center gap-5" style={{ marginBottom: 10 }}>
              {switchRow(
                '启用集群诊断工具',
                settings.k8s_mcp_enabled ?? SIDECAR_DEFAULTS.k8s_mcp_enabled,
                settings.k8s_mcp_enabled !== undefined,
                (v) => setSettings({ ...settings, k8s_mcp_enabled: v }),
                () => setSettings({ ...settings, k8s_mcp_enabled: undefined }),
              )}
              {switchRow(
                '启用内置工具完整权限',
                (settings.builtin_tools_access ?? SIDECAR_DEFAULTS.builtin_tools_access) === 'full',
                settings.builtin_tools_access !== undefined,
                (v) => setSettings({ ...settings, builtin_tools_access: v ? 'full' : 'off' }),
                () => setSettings({ ...settings, builtin_tools_access: undefined }),
              )}
              {switchRow(
                '启用 Tool Search 按需检索',
                settings.enable_tool_search ?? SIDECAR_DEFAULTS.enable_tool_search,
                settings.enable_tool_search !== undefined,
                (v) => setSettings({ ...settings, enable_tool_search: v }),
                () => setSettings({ ...settings, enable_tool_search: undefined }),
              )}
            </div>
            <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
              Tool Search 默认开启。Pi 按需加载已授权的工具，减少发送给模型的工具描述。
            </div>

            <div
              style={{
                marginTop: 12,
                paddingTop: 12,
                borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
              }}
            >
              <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                记忆与经验策略已迁至「经验与规范 / 记忆与经验」统一管理，支持按个人维度启停自动整理与自动提炼。
              </div>
            </div>

            <div
              style={{
                marginTop: 12,
                paddingTop: 12,
                borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
              }}
            >
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: 12, alignItems: 'end' }}>
                <div>
                  <div style={fieldLabel}>host_exec Tier 0 只读策略</div>
                  <Select
                    aria-label="host_exec Tier 0 只读策略"
                    value={toOpt(settings.host_exec_tier0_policy)}
                    options={[
                      { value: DEFAULT_OPT, label: '跟随默认（auto_approve · 自动放行）' },
                      { value: 'auto_approve', label: 'auto_approve（auto 模式免弹窗自动放行）' },
                      { value: 'session_once', label: 'session_once（每会话确认一次）' },
                      { value: 'always_ask', label: 'always_ask（每次确认）' },
                    ]}
                    onValueChange={(v) =>
                      setSettings({
                        ...settings,
                        host_exec_tier0_policy: fromOpt(v) as SidecarSettings['host_exec_tier0_policy'],
                      })
                    }
                  />
                </div>
                <div style={{ paddingBottom: 6 }}>
                  {switchRow(
                    '要求非超管用户使用非 root 凭据',
                    settings.host_exec_require_non_root_for_normal_users ??
                      SIDECAR_DEFAULTS.host_exec_require_non_root_for_normal_users,
                    settings.host_exec_require_non_root_for_normal_users !== undefined,
                    (v) => setSettings({ ...settings, host_exec_require_non_root_for_normal_users: v }),
                    () => setSettings({ ...settings, host_exec_require_non_root_for_normal_users: undefined }),
                  )}
                </div>
              </div>
              <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 6 }}>
                开启严格开关后，非超级管理员发起 host_exec 必须命中主机绑定的非 root 只读凭据（兼容存量 root 纳管主机默认关闭）。
              </div>
            </div>
          </div>

          {saveErr && (
            <div style={{ marginBottom: 12 }}>
              <Alert tone="warning" showIcon title={saveErr} />
            </div>
          )}

          <div className="flex gap-2">
            <CdsButton variant="primary" loading={saving} onClick={() => void save()}>
              保存参数
            </CdsButton>
            <CdsButton disabled={saving} onClick={() => void resetAll()}>
              重置为默认
            </CdsButton>
          </div>
        </>
      )}
    </Card>
  )
}

import { useId, useMemo } from 'react'
import type {
  MarketBundleHooksSpec,
  MarketClusterEnvHints,
  MarketDeployHooksInput,
  MarketFlywayHookInput,
  MarketHooksPreview,
  MarketNacosHookInput,
  MarketResolvedImage,
} from '../../api/market'
import { CdsButton, Mono, ReadonlyDisabled } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Combobox } from '../../components/ui/combobox'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { Input, PasswordInput } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { Select } from '../../components/ui/select'
import { Switch } from '../../components/ui/switch'
import { normalizeToolImageOptions } from '../../lib/marketModel'
import { tagColorToTone } from './marketTagTone'

export interface MarketHooksFormProps {
  spec: MarketBundleHooksSpec
  envHints: MarketClusterEnvHints | null
  value: MarketDeployHooksInput
  onChange: (next: MarketDeployHooksInput) => void
  cluster?: string
  namespace?: string
}

const labelCls = 'mb-1 block text-caption text-[var(--cds-text-secondary)]'
const cardCls = 'rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3.5 py-3'

export function MarketClusterCompatAlert({
  envHints,
  missingScs,
  targetScValue,
  onTargetScChange,
  onReplaceStorageClass,
  hasMismatchedRegistry,
  sourceRegistries,
  targetPullRegistry,
  onRewriteRegistry,
}: {
  envHints: MarketClusterEnvHints | null
  missingScs: string[]
  targetScValue: string
  onTargetScChange: (v: string) => void
  onReplaceStorageClass: () => void
  hasMismatchedRegistry: boolean
  sourceRegistries: string[]
  targetPullRegistry: string
  onRewriteRegistry: () => void
}) {
  const scId = useId()
  if (!envHints || (missingScs.length === 0 && !hasMismatchedRegistry)) return null
  return (
    <Alert
      tone="warning"
      showIcon
      title="检测到集群环境差异，可一键兼容替换"
      description={
        <div className="mt-1 flex flex-col gap-2">
          {missingScs.length > 0 && (
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-footnote">
                Values 引用了集群不存在的 StorageClass：<Mono>{missingScs.join(', ')}</Mono>（集群可用：{envHints.storage_classes.join(', ')}）
              </span>
              <div className="flex items-center gap-1.5">
                <Select
                  size="sm"
                  className="w-[190px]"
                  aria-label="目标 StorageClass"
                  id={scId}
                  value={targetScValue || null}
                  onValueChange={(v) => onTargetScChange(v ?? '')}
                  options={envHints.storage_classes.map((sc) => ({
                    value: sc,
                    label: sc === envHints.default_storage_class ? `${sc} (默认)` : sc,
                  }))}
                />
                <CdsButton size="xs" variant="tinted" disabled={!targetScValue || undefined} onClick={onReplaceStorageClass}>
                  一键替换 StorageClass
                </CdsButton>
              </div>
            </div>
          )}
          {hasMismatchedRegistry && (
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-footnote">
                检测到包内源仓库前缀 <Mono>{sourceRegistries.join(', ')}</Mono> 与目标集群拉取仓库 <Mono>{targetPullRegistry}</Mono> 不一致
              </span>
              <CdsButton size="xs" variant="tinted" onClick={onRewriteRegistry}>
                一键改写 Values 镜像仓库
              </CdsButton>
            </div>
          )}
        </div>
      }
    />
  )
}

const RESOLVED_IMAGE_COLS: DataColumn<MarketResolvedImage>[] = [
  {
    key: 'workload',
    title: '工作负载 / 容器',
    width: 210,
    render: (_, r) => (
      <Mono style={{ fontSize: 11 }}>
        {r.workload}/{r.container}
      </Mono>
    ),
  },
  {
    key: 'target_image',
    title: '解析后镜像地址',
    render: (_, r) => (
      <Mono style={{ fontSize: 11, color: r.rewritten ? 'var(--cds-interact-text)' : 'var(--cds-text-secondary)' }}>
        {r.target_image}
      </Mono>
    ),
  },
  {
    key: 'matched_by',
    title: '匹配策略',
    width: 110,
    render: (_, r) => <Tag tone={r.rewritten ? tagColorToTone('blue') : 'neutral'}>{r.matched_by}</Tag>,
  },
]

export function MarketPreviewHooksAndImages({
  hookPreview,
  resolvedImages,
}: {
  hookPreview?: MarketHooksPreview | null
  resolvedImages?: MarketResolvedImage[]
}) {
  const hasHooks = Boolean(
    hookPreview && (hookPreview.flyway_sql_count > 0 || hookPreview.nacos_config_count > 0),
  )
  const hasImages = Boolean(resolvedImages && resolvedImages.length > 0)
  if (!hasHooks && !hasImages) return null

  return (
    <div className="flex flex-col gap-2.5">
      {hasHooks && hookPreview && (
        <div className="rounded-[var(--cds-radius)] bg-[var(--cds-surface-3)] px-3 py-2.5">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-footnote font-semibold text-[var(--cds-text-primary)]">
              前置 Hooks 预检：
            </span>
            {hookPreview.flyway_sql_count > 0 && (
              <Tag tone={hookPreview.flyway_ready ? 'success' : 'warning'}>
                Flyway ({hookPreview.flyway_sql_count} 条 SQL ·{' '}
                {hookPreview.flyway_ready ? '参数就绪' : '待完善/已跳过'})
              </Tag>
            )}
            {hookPreview.nacos_config_count > 0 && (
              <Tag tone={tagColorToTone('cyan')}>
                Nacos ({hookPreview.nacos_config_count} 个配置 →{' '}
                {hookPreview.nacos_target_namespace || 'public'}/
                {hookPreview.nacos_target_group || 'DEFAULT_GROUP'})
              </Tag>
            )}
          </div>
          {(hookPreview.flyway_warnings.length > 0 || hookPreview.nacos_warnings.length > 0) && (
            <div className="mt-1.5 text-footnote text-[var(--cds-warning)]">
              {[...hookPreview.flyway_warnings, ...hookPreview.nacos_warnings].join('；')}
            </div>
          )}
        </div>
      )}
      {hasImages && resolvedImages && (
        <DataTable<MarketResolvedImage>
          size="small"
          tableLayout="fixed"
          columns={RESOLVED_IMAGE_COLS}
          data={resolvedImages}
          pagination={false}
          scroll={{ y: 180 }}
        />
      )}
    </div>
  )
}

export function MarketHooksForm({
  spec,
  envHints,
  value,
  onChange,
  cluster,
  namespace,
}: MarketHooksFormProps) {
  const uid = useId()
  const flywaySpec = spec.flyway
  const nacosSpec = spec.nacos

  const toolImageOptions = useMemo(
    () => normalizeToolImageOptions(envHints?.tool_images, flywaySpec?.tool_image_hint),
    [envHints?.tool_images, flywaySpec?.tool_image_hint],
  )

  const nacosServerOptions = useMemo(
    () => (envHints?.detected_nacos_servers ?? []).map((s) => ({ value: s, label: s })),
    [envHints?.detected_nacos_servers],
  )

  const flyway: MarketFlywayHookInput = value.flyway ?? {
    enabled: Boolean(flywaySpec?.enabled),
    db_host: '',
    db_port: 3306,
    db_name: flywaySpec?.default_database || '',
    db_user: 'root',
    db_password: '',
    tool_image: toolImageOptions[0]?.value || flywaySpec?.tool_image_hint || '',
  }

  const nacos: MarketNacosHookInput = value.nacos ?? {
    enabled: Boolean(nacosSpec?.enabled),
    servers: envHints?.detected_nacos_servers ?? [],
    namespace: nacosSpec?.default_namespace || 'public',
    group: nacosSpec?.default_group || 'DEFAULT_GROUP',
    username: 'nacos',
    password: '',
    overwrite_policy: 'skip_existing',
    db_host: '',
    db_port: 3306,
    db_name: flywaySpec?.default_database || '',
    db_user: '',
    db_password: '',
  }

  function updateFlyway(patch: Partial<MarketFlywayHookInput>) {
    onChange({ ...value, flyway: { ...flyway, ...patch } })
  }

  function updateNacos(patch: Partial<MarketNacosHookInput>) {
    onChange({ ...value, nacos: { ...nacos, ...patch } })
  }

  if (!flywaySpec?.enabled && !nacosSpec?.enabled) {
    return null
  }

  return (
    <ReadonlyDisabled perm="helm.write" cluster={cluster} namespace={namespace} scopeLevel="namespace">
      <div className="flex flex-col gap-2.5">
        {flywaySpec?.enabled && (
          <div className={cardCls}>
            <div className={`flex flex-wrap items-center justify-between gap-2 ${flyway.enabled ? 'mb-2.5' : ''}`}>
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-body font-semibold text-[var(--cds-text-primary)]">
                  前置 Hook · Flyway 数据库迁移
                </span>
                <Tag tone={tagColorToTone('blue')}>
                  <Mono>{flywaySpec.sql_count}</Mono> 条 SQL ({flywaySpec.dialect || 'mysql'})
                </Tag>
                {flywaySpec.has_upgrade_info && <Tag>upgradeInfo.json</Tag>}
              </div>
              <div className="flex items-center gap-1.5">
                <span id={`${uid}-fw-on`} className="text-footnote text-[var(--cds-text-secondary)]">执行数据库初始化</span>
                <Switch
                  size="sm"
                  aria-labelledby={`${uid}-fw-on`}
                  checked={flyway.enabled}
                  onCheckedChange={(checked) => updateFlyway({ enabled: checked })}
                />
              </div>
            </div>

            {flyway.enabled && (
              <div className="flex flex-col gap-2.5">
                <div className="flex flex-wrap items-start gap-2.5">
                  <div className="min-w-0 flex-[2_1_180px]">
                    <label htmlFor={`${uid}-fw-host`} className={labelCls}>数据库 Host</label>
                    <Input
                      id={`${uid}-fw-host`}
                      value={flyway.db_host}
                      disabled={!flyway.enabled || undefined}
                      onChange={(e) => updateFlyway({ db_host: e.target.value })}
                      placeholder="如 mysql.middle.svc.cluster.local 或 10.44.x.x"
                    />
                  </div>
                  <div className="min-w-0 flex-[1_1_100px]">
                    <label htmlFor={`${uid}-fw-port`} className={labelCls}>端口</label>
                    <NumberInput
                      id={`${uid}-fw-port`}
                      min={1}
                      max={65535}
                      value={flyway.db_port}
                      disabled={!flyway.enabled || undefined}
                      onChange={(v) => updateFlyway({ db_port: typeof v === 'number' ? v : 3306 })}
                    />
                  </div>
                  <div className="min-w-0 flex-[1_1_140px]">
                    <label htmlFor={`${uid}-fw-db`} className={labelCls}>库名 (DB Name)</label>
                    <Input
                      id={`${uid}-fw-db`}
                      value={flyway.db_name}
                      disabled={!flyway.enabled || undefined}
                      onChange={(e) => updateFlyway({ db_name: e.target.value })}
                      placeholder={flywaySpec.default_database || 'seata'}
                    />
                  </div>
                </div>

                <div className="flex flex-wrap items-start gap-2.5">
                  <div className="min-w-0 flex-[1_1_140px]">
                    <label htmlFor={`${uid}-fw-user`} className={labelCls}>用户名</label>
                    <Input
                      id={`${uid}-fw-user`}
                      value={flyway.db_user}
                      disabled={!flyway.enabled || undefined}
                      onChange={(e) => updateFlyway({ db_user: e.target.value })}
                      placeholder="root"
                    />
                  </div>
                  <div className="min-w-0 flex-[1_1_160px]">
                    <label htmlFor={`${uid}-fw-pwd`} className={labelCls}>密码 (仅一次性注入 Secret)</label>
                    <PasswordInput
                      id={`${uid}-fw-pwd`}
                      value={flyway.db_password}
                      disabled={!flyway.enabled || undefined}
                      onChange={(e) => updateFlyway({ db_password: e.target.value })}
                      placeholder="输入数据库密码"
                      autoComplete="new-password"
                      spellCheck={false}
                    />
                  </div>
                  <div className="min-w-0 flex-[2_1_220px]">
                    <label htmlFor={`${uid}-fw-img`} className={labelCls}>Flyway 工具镜像</label>
                    {/* shortcut: AutoComplete 的「键入即写入」语义靠 Input + 原生 datalist 保留（ui 里没有 freeSolo 的 Combobox）；候选弹层是浏览器原生样式，R5 或补原语后再换 */}
                    <Input
                      id={`${uid}-fw-img`}
                      list={`${uid}-fw-img-list`}
                      value={flyway.tool_image || ''}
                      disabled={!flyway.enabled || undefined}
                      onChange={(e) => updateFlyway({ tool_image: e.target.value })}
                      placeholder={flywaySpec.tool_image_hint || '选择已同步工具镜像或输入镜像引用'}
                      autoComplete="off"
                      spellCheck={false}
                    />
                    <datalist id={`${uid}-fw-img-list`}>
                      {toolImageOptions.map((o) => (
                        <option key={o.value} value={o.value} label={typeof o.label === 'string' ? o.label : undefined} />
                      ))}
                    </datalist>
                  </div>
                </div>
              </div>
            )}
          </div>
        )}

        {nacosSpec?.enabled && (
          <div className={cardCls}>
            <div className={`flex flex-wrap items-center justify-between gap-2 ${nacos.enabled ? 'mb-2.5' : ''}`}>
              <div className="flex flex-wrap items-center gap-2">
                <span className="text-body font-semibold text-[var(--cds-text-primary)]">
                  前置 Hook · Nacos 配置导入
                </span>
                <Tag tone={tagColorToTone('cyan')}>
                  <Mono>{nacosSpec.config_files.length}</Mono> 个配置文件
                </Tag>
              </div>
              <div className="flex items-center gap-1.5">
                <span id={`${uid}-nc-on`} className="text-footnote text-[var(--cds-text-secondary)]">导入 Nacos 配置</span>
                <Switch
                  size="sm"
                  aria-labelledby={`${uid}-nc-on`}
                  checked={nacos.enabled}
                  onCheckedChange={(checked) => updateNacos({ enabled: checked })}
                />
              </div>
            </div>

            {nacos.enabled && (
              <div className="flex flex-col gap-2.5">
                <div className="flex flex-wrap items-start gap-2.5">
                  <div className="min-w-0 flex-[2_1_240px]">
                    <label htmlFor={`${uid}-nc-servers`} className={labelCls}>Nacos 服务地址 (留空将自动探测集群内 Nacos)</label>
                    <Combobox
                      multiple
                      allowCreate
                      id={`${uid}-nc-servers`}
                      value={nacos.servers ?? []}
                      disabled={!nacos.enabled || undefined}
                      options={nacosServerOptions}
                      onValueChange={(vals) => updateNacos({ servers: vals.map(String) })}
                      placeholder="如 http://nacos-headless.middle.svc:8848"
                    />
                  </div>
                  <div className="min-w-0 flex-[1_1_130px]">
                    <label htmlFor={`${uid}-nc-ns`} className={labelCls}>Nacos 命名空间</label>
                    <Input
                      id={`${uid}-nc-ns`}
                      value={nacos.namespace ?? ''}
                      disabled={!nacos.enabled || undefined}
                      onChange={(e) => updateNacos({ namespace: e.target.value })}
                      placeholder={nacosSpec.default_namespace || 'public'}
                    />
                  </div>
                  <div className="min-w-0 flex-[1_1_130px]">
                    <label htmlFor={`${uid}-nc-group`} className={labelCls}>配置分组 (Group)</label>
                    <Input
                      id={`${uid}-nc-group`}
                      value={nacos.group ?? ''}
                      disabled={!nacos.enabled || undefined}
                      onChange={(e) => updateNacos({ group: e.target.value })}
                      placeholder={nacosSpec.default_group || 'DEFAULT_GROUP'}
                    />
                  </div>
                </div>

                <div className="flex flex-wrap items-start gap-2.5">
                  <div className="min-w-0 flex-[1_1_130px]">
                    <label htmlFor={`${uid}-nc-user`} className={labelCls}>Nacos 用户名 (可选)</label>
                    <Input
                      id={`${uid}-nc-user`}
                      value={nacos.username ?? ''}
                      disabled={!nacos.enabled || undefined}
                      onChange={(e) => updateNacos({ username: e.target.value })}
                      placeholder="nacos"
                    />
                  </div>
                  <div className="min-w-0 flex-[1_1_150px]">
                    <label htmlFor={`${uid}-nc-pwd`} className={labelCls}>Nacos 密码 (可选)</label>
                    <PasswordInput
                      id={`${uid}-nc-pwd`}
                      value={nacos.password ?? ''}
                      disabled={!nacos.enabled || undefined}
                      onChange={(e) => updateNacos({ password: e.target.value })}
                      placeholder="无鉴权可留空"
                      autoComplete="new-password"
                      spellCheck={false}
                    />
                  </div>
                  <div className="min-w-0 flex-[1_1_180px]">
                    <label htmlFor={`${uid}-nc-policy`} className={labelCls}>冲突策略</label>
                    <Select
                      id={`${uid}-nc-policy`}
                      value={nacos.overwrite_policy || 'skip_existing'}
                      disabled={!nacos.enabled || undefined}
                      onValueChange={(v) => updateNacos({ overwrite_policy: v ?? 'skip_existing' })}
                      options={[
                        { value: 'skip_existing', label: '跳过已存在配置 (skip_existing)' },
                        { value: 'overwrite', label: '覆盖已存在配置 (overwrite)' },
                      ]}
                    />
                  </div>
                </div>
              </div>
            )}
          </div>
        )}
      </div>
    </ReadonlyDisabled>
  )
}

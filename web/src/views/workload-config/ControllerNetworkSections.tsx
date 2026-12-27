import { Plus, X } from 'lucide-react'
import { CdsButton, Mono, SegmentedControl } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { Combobox } from '../../components/ui/combobox'
import { Input } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { useReadonly } from '../../components/ui/readonly-context'
import { Switch } from '../../components/ui/switch'
import { Text } from '../../components/ui/typography'
import { clearPortsHostPort, syncPortsOnEnableHostNetwork } from '../../lib/workloadPorts'
import type { HpaView } from '../../api/types'
import { C_BRAND, C_SUCCESS, DNS_POLICY_DEFS, TEXT_MUTED } from './constants'
import { ColsHead, EmptyHint, FieldLabel, Labeled, SandboxBlock } from './SharedPrimitives'
import type { Any, DnsPolicyType, Form, Kind } from './types'

// ============================ 模块 1：控制器策略 ============================
export function ControllerSection({
  form,
  kind,
  upd,
  listSet,
  hpaData,
  onNavigateTab,
  onOpenScale,
}: {
  form: Form
  kind: Kind
  upd: (p: Partial<Form>) => void
  listSet: <K extends keyof Form>(key: K, i: number, patch: Any) => void
  hpaData: HpaView | null
  onNavigateTab?: (tab: string) => void
  onOpenScale?: () => void
}) {
  const readonly = useReadonly()
  const isDs = kind === 'daemonset'
  const isSts = kind === 'statefulset'
  const strategyTypes = kind === 'deployment' ? ['RollingUpdate', 'Recreate'] : ['RollingUpdate', 'OnDelete']

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
      {/* 副本数与自动扩缩容摘要 */}
      {!isDs && (
        <SandboxBlock
          title="副本规模与弹性扩缩容 (Replicas & Scaling)"
          extra={
            onOpenScale ? (
              <CdsButton size="sm" variant="tinted" onClick={onOpenScale}>
                快速扩缩容弹窗
              </CdsButton>
            ) : undefined
          }
        >
          <div style={{ display: 'grid', gridTemplateColumns: kind === 'deployment' ? '220px 1fr' : '1fr', gap: 18, alignItems: 'center' }}>
            <div>
              <FieldLabel>期望副本数 (spec.replicas)</FieldLabel>
              <NumberInput
                aria-label="期望副本数 (spec.replicas)"
                min={0}
                step={1}
                precision={0}
                value={form.replicas}
                onChange={(v) => upd({ replicas: v ?? 0 })}
                className="w-[150px] font-mono"
              />
            </div>

            {kind === 'deployment' && (
              <div
                style={{
                  padding: '12px 14px',
                  borderRadius: 8,
                  background: 'var(--cds-surface-2)',
                  borderLeft: `2px solid ${hpaData?.exists ? C_SUCCESS : 'var(--cds-border-strong)'}`,
                }}
              >
                <div className="flex flex-wrap items-center justify-between gap-[10px]">
                  <div>
                    <div className="flex items-center gap-2">
                      <span style={{ fontSize: 13, fontWeight: 600 }}>水平自动伸缩 (HPA)</span>
                      <Badge tone={hpaData?.exists ? 'success' : 'neutral'}>{hpaData?.exists ? '已启用' : '未启用'}</Badge>
                    </div>
                    <div className="tabular-nums" style={{ fontSize: 12, color: TEXT_MUTED, marginTop: 4 }}>
                      {hpaData?.exists
                        ? `副本区间 ${hpaData.minReplicas} ~ ${hpaData.maxReplicas} · 目标 CPU ${hpaData.targetCpu}%（当前 ${hpaData.currentCpu}%）${hpaData.targetMemory > 0 ? ` · 目标内存 ${hpaData.targetMemory}%` : ''}`
                        : '可按 CPU / 内存目标利用率自动调整副本数，避免单页多套保存按钮冲突'}
                    </div>
                  </div>
                  {onNavigateTab && (
                    <CdsButton size="sm" variant="tinted" onClick={() => onNavigateTab('scaling')}>
                      前往「扩缩容」页签配置 →
                    </CdsButton>
                  )}
                </div>
              </div>
            )}
          </div>
        </SandboxBlock>
      )}

      {/* 更新策略 */}
      <SandboxBlock title={kind === 'deployment' ? '滚动更新策略 (spec.strategy)' : '更新策略 (spec.updateStrategy)'}>
        <div style={{ marginBottom: 14 }}>
          <FieldLabel>策略类型 (type)</FieldLabel>
          <SegmentedControl
            disabled={readonly || undefined}
            value={form.strategyType}
            onChange={(v) => upd({ strategyType: String(v) })}
            options={strategyTypes}
          />
        </div>

        {form.strategyType === 'RollingUpdate' ? (
          isSts ? (
            <div style={{ maxWidth: 280 }}>
              <Labeled label="分段更新序号阈值 (rollingUpdate.partition)">
                <Input
                  value={form.partition}
                  onChange={(e) => upd({ partition: e.target.value })}
                  placeholder="0（仅更新序号 >= partition 的 Pod）"
                  className="font-mono"
                />
              </Labeled>
            </div>
          ) : (
            <>
              <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 14 }}>
                <Labeled label="最大超额副本数 (maxSurge)">
                  <Input
                    value={form.maxSurge}
                    onChange={(e) => upd({ maxSurge: e.target.value })}
                    placeholder="25% 或整数"
                    className="font-mono"
                  />
                </Labeled>
                <Labeled label="最大不可用副本数 (maxUnavailable)">
                  <Input
                    value={form.maxUnavailable}
                    onChange={(e) => upd({ maxUnavailable: e.target.value })}
                    placeholder="25% 或 0"
                    className="font-mono"
                  />
                </Labeled>
              </div>
              <Text type="secondary" size="footnote" className="mt-2.5 block">
                滚动更新期间最多额外创建 <Mono>maxSurge</Mono> 个新 Pod，同时最多允许 <Mono>maxUnavailable</Mono> 个旧 Pod 不可用。
              </Text>
            </>
          )
        ) : (
          <Alert
            tone="info"
            showIcon
            title={
              form.strategyType === 'Recreate'
                ? 'Recreate：先终止全部旧版本 Pod，再创建新版本 Pod（发布期间会产生短暂服务中断，适用于独占锁/单挂载存储场景）。'
                : 'OnDelete：仅在手动删除旧 Pod 后，控制器才会按新模板重建对应副本。'
            }
          />
        )}
      </SandboxBlock>

      {/* 控制器运行级参数 */}
      <SandboxBlock title="控制器运行参数 (Rollout & History)">
        <div style={{ display: 'grid', gridTemplateColumns: kind === 'deployment' ? 'repeat(3, 1fr)' : 'repeat(2, 1fr)', gap: 14 }}>
          <Labeled label="最短就绪等待秒数 (minReadySeconds)">
            <Input
              value={form.minReadySeconds}
              onChange={(e) => upd({ minReadySeconds: e.target.value })}
              placeholder="0"
              className="font-mono"
            />
          </Labeled>
          <Labeled label="历史版本保留上限 (revisionHistoryLimit)">
            <Input
              value={form.revisionHistoryLimit}
              onChange={(e) => upd({ revisionHistoryLimit: e.target.value })}
              placeholder="10"
              className="font-mono"
            />
          </Labeled>
          {kind === 'deployment' && (
            <Labeled label="进度超时秒数 (progressDeadlineSeconds)">
              <Input
                value={form.progressDeadlineSeconds}
                onChange={(e) => upd({ progressDeadlineSeconds: e.target.value })}
                placeholder="600"
                className="font-mono"
              />
            </Labeled>
          )}
        </div>
      </SandboxBlock>

      {/* StatefulSet volumeClaimTemplates */}
      {isSts && (
        <SandboxBlock title="持久卷声明模板 (volumeClaimTemplates)">
          <Text type="secondary" size="footnote" className="mb-3 block">
            每个副本按 <Mono>&lt;模板名&gt;-&lt;statefulset&gt;-&lt;序号&gt;</Mono> 独立创建专属 PVC，删除 Pod 不会清理对应数据卷。
          </Text>
          {form.vct.map((v, i) => (
            <div
              key={i}
              style={{
                padding: '12px 14px',
                borderRadius: 8,
                background: 'var(--cds-surface-2)',
                marginBottom: 10,
              }}
            >
              <div className="flex items-center gap-2" style={{ marginBottom: 10 }}>
                <Mono style={{ fontSize: 13, fontWeight: 600 }}>{v.name}</Mono>
                {v.access && <Badge tone="interact">{v.access}</Badge>}
              </div>
              <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 12 }}>
                <Labeled label="申请容量 (storage)">
                  <Input value={v.size} onChange={(e) => listSet('vct', i, { size: e.target.value })} className="font-mono" />
                </Labeled>
                <Labeled label="存储类 (storageClassName)">
                  <Input value={v.sc} onChange={(e) => listSet('vct', i, { sc: e.target.value })} className="font-mono" />
                </Labeled>
              </div>
            </div>
          ))}
          {form.vct.length === 0 && <EmptyHint>未声明 volumeClaimTemplates</EmptyHint>}
        </SandboxBlock>
      )}
    </div>
  )
}

// ============================ 模块 2：网络与 DNS ============================
export function NetworkDnsSection({
  form,
  kind,
  upd,
  listSet,
  listAdd,
  listDel,
}: {
  form: Form
  kind: Kind
  upd: (p: Partial<Form>) => void
  listSet: <K extends keyof Form>(key: K, i: number, patch: Any) => void
  listAdd: <K extends keyof Form>(key: K, item: Any) => void
  listDel: <K extends keyof Form>(key: K, i: number) => void
}) {
  const readonly = useReadonly()
  // 切换主机网络时的双向防呆联动（DNS 策略 + 容器端口 hostPort 同步/清除）
  function onToggleHostNetwork(checked: boolean) {
    const hadHostPort = form.containers.some((c) => c.ports.some((p) => p.hostPortEnabled || Boolean(p.hostPort)))
    const rewroteLegacyHostPort =
      checked &&
      form.containers.some((c) => c.ports.some((p) => p.hostPortEnabled && p.hostPort !== p.port.trim()))
    const nextContainers = checked
      ? syncPortsOnEnableHostNetwork(form.containers)
      : clearPortsHostPort(form.containers)

    if (checked && form.dnsPolicy === 'ClusterFirst') {
      upd({
        hostNetwork: true,
        containers: nextContainers,
        dnsPolicy: 'ClusterFirstWithHostNet',
        dnsPolicyAutoHint: `开启 hostNetwork 时已自动将 DNS 策略联动切换为 ClusterFirstWithHostNet，以确保 Pod 仍能解析集群内 Service 域名${rewroteLegacyHostPort ? '；同时按 Kubernetes 规范将存量 hostPort 对齐为容器端口' : ''}。`,
      })
    } else if (!checked && form.dnsPolicy === 'ClusterFirstWithHostNet') {
      upd({
        hostNetwork: false,
        containers: nextContainers,
        dnsPolicy: 'ClusterFirst',
        dnsPolicyAutoHint: `关闭 hostNetwork 时已自动将 DNS 策略恢复为默认的 ClusterFirst${hadHostPort ? '，并同步清除各容器端口的宿主机端口 (hostPort) 配置' : ''}。`,
      })
    } else {
      upd({
        hostNetwork: checked,
        containers: nextContainers,
        dnsPolicyAutoHint: !checked && hadHostPort
          ? '关闭 hostNetwork 时已自动清除各容器端口的宿主机端口 (hostPort) 配置。'
          : rewroteLegacyHostPort
            ? '开启 hostNetwork 时已按 Kubernetes 规范将存量宿主机端口 (hostPort) 对齐为容器端口。'
            : '',
      })
    }
  }

  function onChangeDnsPolicy(next: DnsPolicyType) {
    upd({
      dnsPolicy: next,
      dnsPolicyAutoHint: '',
      ...(next === 'None' ? { dnsConfigExpanded: true } : {}),
    })
  }

  const showDnsConfig = form.dnsPolicy === 'None' || form.dnsConfigExpanded
  const multiReplicaPortRisk = form.hostNetwork && (kind === 'daemonset' || form.replicas > 1)
  const hostNetClusterFirstRisk = form.hostNetwork && form.dnsPolicy === 'ClusterFirst'

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
      {/* 主机网络 (hostNetwork) */}
      <SandboxBlock title="主机网络模式 (spec.template.spec.hostNetwork)">
        <div className="flex flex-wrap items-center justify-between gap-4">
          <div style={{ flex: 1, minWidth: 240 }}>
            <div className="flex items-center gap-[10px]">
              <span style={{ fontSize: 13, fontWeight: 600 }}>启用主机网络 (hostNetwork)</span>
              <Badge tone={form.hostNetwork ? 'warning' : 'neutral'}>
                {form.hostNetwork ? '已开启 (共享宿主机网络)' : '已关闭 (标准 CNI Pod 网络)'}
              </Badge>
            </div>
            <div style={{ fontSize: 12, color: TEXT_MUTED, marginTop: 4, lineHeight: 1.6 }}>
              开启后 Pod 将绕过 CNI 虚拟网卡，直接使用宿主机网络命名空间与节点 IP；可在「容器配置 → 容器端口声明」中按需开启宿主机端口 (<Mono>hostPort = containerPort</Mono>) 声明。
            </div>
          </div>
          <Switch aria-label="启用主机网络 (hostNetwork)" checked={form.hostNetwork} onCheckedChange={onToggleHostNetwork} />
        </div>

        {multiReplicaPortRisk && (
          <Alert
            className="mt-3"
            tone="warning"
            showIcon
            title={
              kind === 'daemonset'
                ? 'DaemonSet 开启 hostNetwork：每个节点上的 Pod 将直接占用宿主机对应容器端口，请确保宿主机端口未被其他进程占用。'
                : `当前期望副本数为 ${form.replicas}（> 1）：开启 hostNetwork 后若多个副本被调度到同一节点，将因争抢宿主机同一端口而启动失败（建议搭配节点反亲和或固定单副本）。`
            }
          />
        )}
      </SandboxBlock>

      {/* DNS 策略 (dnsPolicy) */}
      <SandboxBlock title="DNS 解析策略 (spec.template.spec.dnsPolicy)">
        <div style={{ display: 'grid', gridTemplateColumns: 'repeat(2, minmax(0, 1fr))', gap: 10 }}>
          {DNS_POLICY_DEFS.map((item) => {
            const active = form.dnsPolicy === item.value
            return (
              <div
                key={item.value}
                onClick={readonly ? undefined : () => onChangeDnsPolicy(item.value)}
                aria-disabled={readonly || undefined}
                style={{
                  padding: '12px 14px',
                  borderRadius: 8,
                  background: active ? 'var(--cds-tint-brand)' : 'var(--cds-surface-2)',
                  boxShadow: active ? `inset 0 0 0 1px ${C_BRAND}` : 'var(--cds-sandbox-shadow)',
                  cursor: 'pointer',
                  transition: 'background 140ms var(--cds-ease-swift), box-shadow 140ms var(--cds-ease-swift)',
                }}
              >
                <div className="flex items-center justify-between gap-2">
                  <Mono style={{ fontSize: 13, fontWeight: 600, color: active ? C_BRAND : 'var(--cds-text-primary)' }}>
                    {item.label}
                  </Mono>
                  {item.value === 'ClusterFirstWithHostNet' && form.hostNetwork && (
                    <Badge tone="success" size="sm">
                      主机网络推荐
                    </Badge>
                  )}
                  {item.value === 'ClusterFirst' && !form.hostNetwork && (
                    <Badge tone="info" size="sm">
                      默认推荐
                    </Badge>
                  )}
                </div>
                <div style={{ fontSize: 12, color: TEXT_MUTED, marginTop: 6, lineHeight: 1.55 }}>{item.desc}</div>
              </div>
            )
          })}
        </div>

        {form.dnsPolicyAutoHint && (
          <Alert className="mt-3" tone="info" showIcon title={form.dnsPolicyAutoHint} />
        )}

        {hostNetClusterFirstRisk && (
          <Alert
            className="mt-3"
            tone="error"
            showIcon
            title="风险提示：开启 hostNetwork 时选择 ClusterFirst 会被 Kubernetes 自动回退为宿主机默认 DNS（Default），导致 Pod 无法解析集群内任何 Service 域名！"
            action={
              <CdsButton size="sm" variant="danger" onClick={() => onChangeDnsPolicy('ClusterFirstWithHostNet')}>
                切换为 ClusterFirstWithHostNet
              </CdsButton>
            }
          />
        )}
      </SandboxBlock>

      {/* 自定义 DNS 配置 (dnsConfig) */}
      <SandboxBlock
        title="自定义 DNS 配置 (spec.template.spec.dnsConfig)"
        extra={
          form.dnsPolicy !== 'None' ? (
            <div className="flex items-center gap-2">
              <span style={{ fontSize: 12, color: TEXT_MUTED }}>展开高级 DNS 参数</span>
              <Switch
                size="sm"
                aria-label="展开高级 DNS 参数"
                checked={form.dnsConfigExpanded}
                onCheckedChange={(v) => upd({ dnsConfigExpanded: v })}
              />
            </div>
          ) : (
            <Badge tone="warning">dnsPolicy=None 必填项</Badge>
          )
        }
      >
        {!showDnsConfig ? (
          <Text type="secondary" size="footnote">
            当前使用 <Mono>{form.dnsPolicy}</Mono> 标准解析参数。如需追加额外 Nameserver、搜索域或 <Mono>ndots</Mono> 选项，可开启右上角开关。
          </Text>
        ) : (
          <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
            <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 14 }}>
              <Labeled label="DNS 服务器地址列表 (nameservers，回车添加多条 IP)">
                <Combobox
                  multiple
                  allowCreate
                  value={form.dnsNameservers}
                  onValueChange={(vals) => upd({ dnsNameservers: vals.map(String) })}
                  placeholder="输入 IP 回车，如 10.96.0.10 或 223.5.5.5"
                  className="font-mono"
                  tokenSeparators={[',', ' ']}
                />
              </Labeled>
              <Labeled label="DNS 搜索域列表 (searches，回车添加多个域)">
                <Combobox
                  multiple
                  allowCreate
                  value={form.dnsSearches}
                  onValueChange={(vals) => upd({ dnsSearches: vals.map(String) })}
                  placeholder="如 default.svc.cluster.local"
                  className="font-mono"
                  tokenSeparators={[',', ' ']}
                />
              </Labeled>
            </div>

            <div>
              <div className="flex items-center justify-between" style={{ marginBottom: 8 }}>
                <FieldLabel style={{ marginBottom: 0 }}>解析器选项 (dnsConfig.options，如 ndots / timeout / attempts)</FieldLabel>
                <CdsButton
                  size="sm"
                  variant="tinted"
                  icon={<Plus size="1em" />}
                  onClick={() => listAdd('dnsOptions', { name: 'ndots', value: '2' })}
                >
                  添加 Option
                </CdsButton>
              </div>
              {form.dnsOptions.length > 0 && (
                <>
                  <ColsHead cols={['OPTION NAME', 'VALUE（可选）', '']} grid="1fr 1fr 28px" />
                  {form.dnsOptions.map((opt, i) => (
                    <div
                      key={i}
                      style={{
                        display: 'grid',
                        gridTemplateColumns: '1fr 1fr 28px',
                        gap: 8,
                        marginBottom: 8,
                        alignItems: 'center',
                      }}
                    >
                      <Input
                        aria-label={`解析器选项 ${i + 1} 名称`}
                        value={opt.name}
                        onChange={(e) => listSet('dnsOptions', i, { name: e.target.value })}
                        placeholder="如 ndots 或 single-request-reopen"
                        className="font-mono"
                      />
                      <Input
                        aria-label={`解析器选项 ${i + 1} 值`}
                        value={opt.value}
                        onChange={(e) => listSet('dnsOptions', i, { value: e.target.value })}
                        placeholder="如 2（无值选项留空）"
                        className="font-mono"
                      />
                      <CdsButton aria-label="移除该解析器选项" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('dnsOptions', i)} />
                    </div>
                  ))}
                </>
              )}
              {form.dnsOptions.length === 0 && <EmptyHint>未配置自定义 DNS Option</EmptyHint>}
            </div>
          </div>
        )}
      </SandboxBlock>

      {/* 主机别名 (hostAliases / /etc/hosts) */}
      <SandboxBlock
        title="Pod 主机别名映射 (hostAliases · /etc/hosts)"
        extra={
          <CdsButton
            size="sm"
            variant="tinted"
            icon={<Plus size="1em" />}
            onClick={() => listAdd('hostAliases', { ip: '', hostnames: '' })}
          >
            添加主机映射
          </CdsButton>
        }
      >
        <Text type="secondary" size="footnote" className="mb-2.5 block">
          向 Pod 容器内 <Mono>/etc/hosts</Mono> 注入静态域名解析记录（常用于外部私有域名或中间件固定 IP 映射）。
        </Text>
        {form.hostAliases.length > 0 ? (
          <>
            <ColsHead cols={['IP 地址', '绑定主机名列表 (HOSTNAMES，多个域名用逗号或空格分隔)', '']} grid="200px 1fr 28px" />
            {form.hostAliases.map((row, i) => (
              <div
                key={i}
                style={{
                  display: 'grid',
                  gridTemplateColumns: '200px 1fr 28px',
                  gap: 8,
                  marginBottom: 8,
                  alignItems: 'center',
                }}
              >
                <Input
                  aria-label={`主机别名 ${i + 1} IP 地址`}
                  value={row.ip}
                  onChange={(e) => listSet('hostAliases', i, { ip: e.target.value })}
                  placeholder="如 192.168.1.100"
                  className="font-mono"
                />
                <Input
                  aria-label={`主机别名 ${i + 1} 主机名列表`}
                  value={row.hostnames}
                  onChange={(e) => listSet('hostAliases', i, { hostnames: e.target.value })}
                  placeholder="如 api.internal.local, db.internal.local"
                  className="font-mono"
                />
                <CdsButton aria-label="移除该主机别名" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('hostAliases', i)} />
              </div>
            ))}
          </>
        ) : (
          <EmptyHint>未配置 hostAliases 静态域名映射</EmptyHint>
        )}
      </SandboxBlock>
    </div>
  )
}

import { useEffect, useRef } from 'react'
import { Plus, X, Zap } from 'lucide-react'
import { CdsButton, Mono, SegmentedControl } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { FieldError } from '../../components/ui/field'
import { Input } from '../../components/ui/input'
import { useReadonly } from '../../components/ui/readonly-context'
import { Select } from '../../components/ui/select'
import { Separator } from '../../components/ui/separator'
import { Switch } from '../../components/ui/switch'
import { Textarea } from '../../components/ui/textarea'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { isNativeSidecar } from '../../lib/pod'
import {
  createEmptyPortRow,
  parseValidPortNumber,
  togglePortHostPort,
  updatePortContainerPort,
} from '../../lib/workloadPorts'
import {
  BG_SANDBOX,
  C_BRAND,
  C_WARNING,
  MONO_FONT,
  RESOURCE_PRESETS,
  TEXT_MUTED,
  TEXT_SECONDARY,
} from './constants'
import { EnvEditor, EnvFromEditor, LifecycleEditor, ProbesEditor, VolumesEditor } from './ContainerEditors'
import { ColsHead, EmptyHint, Labeled, SandboxBlock } from './SharedPrimitives'
import type { Any, ContainerForm, ContainerListKey, Form, Kind } from './types'

const PROTOCOL_OPTIONS = ['TCP', 'UDP', 'SCTP'].map((x) => ({ value: x, label: x }))

/** 端口校验错误：显示在端口列表下方，出现时滚入视野（seq 变化即重新挂载，重复点保存也会再次滚动） */
function PortError({ message }: { message: string }) {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    ref.current?.scrollIntoView({ block: 'nearest' })
  }, [])
  return (
    <div ref={ref}>
      <FieldError className="mt-2.5">{message}</FieldError>
    </div>
  )
}

// ============================ 模块 4：容器配置 ============================
export function ContainersSection({
  form,
  kind,
  isNarrow,
  curC,
  safeIdx,
  setActiveContainerIdx,
  onJumpNetwork,
  updC,
  cListSet,
  cListAdd,
  cListDel,
  listDel,
  portError,
}: {
  form: Form
  kind: Kind
  isNarrow: boolean
  curC: ContainerForm
  safeIdx: number
  setActiveContainerIdx: (idx: number) => void
  onJumpNetwork: () => void
  updC: (patch: Partial<ContainerForm>) => void
  cListSet: <K extends ContainerListKey>(key: K, i: number, patch: Any) => void
  cListAdd: <K extends ContainerListKey>(key: K, item: Any) => void
  cListDel: <K extends ContainerListKey>(key: K, i: number) => void
  listDel: <K extends keyof Form>(key: K, i: number) => void
  /** 保存 / 预览 Diff 前的端口校验结果（文案来自 validateWorkloadPorts，原样显示）；表单一改即消失 */
  portError: { message: string; seq: number } | null
}) {
  const readonly = useReadonly()
  const portGrid = isNarrow ? '1fr 104px 92px 164px 28px' : '1.2fr 128px 104px 196px 28px'
  const hasEnabledHostPort = curC.ports.some((p) => p.hostPortEnabled)
  const hostPortMultiReplicaRisk = form.hostNetwork && hasEnabledHostPort && (kind === 'daemonset' || form.replicas > 1)
  const sidecarCount = form.containers.filter((c) => c.isInit && isNativeSidecar(c)).length
  const initOnlyCount = form.containers.filter((c) => c.isInit && !isNativeSidecar(c)).length
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
      {/* 粘性容器切换器 */}
      <div
        style={{
          position: 'sticky',
          top: 12,
          zIndex: 8,
          padding: '10px 14px',
          borderRadius: 8,
          background: BG_SANDBOX,
          boxShadow: 'var(--cds-sandbox-shadow)',
          display: 'flex',
          alignItems: 'center',
          justifyContent: 'space-between',
          flexWrap: 'wrap',
          gap: 10,
        }}
      >
        <div className="flex flex-wrap items-center gap-[10px]">
          <span style={{ fontSize: 12, fontWeight: 600, color: TEXT_MUTED }}>当前编辑容器：</span>
          <SegmentedControl<number>
            value={safeIdx}
            onChange={(v) => setActiveContainerIdx(Number(v))}
            options={form.containers.map((c, idx) => ({
              value: idx,
              label: (
                <span className="inline-flex items-center gap-1.5">
                  <span style={{ fontFamily: MONO_FONT, fontWeight: 600 }}>{c.name}</span>
                  {c.isInit ? (
                    isNativeSidecar(c) ? (
                      <Badge tone="info" size="sm">
                        sidecar
                      </Badge>
                    ) : (
                      <Badge tone="warning" size="sm">
                        initContainer
                      </Badge>
                    )
                  ) : (
                    <Badge tone="info" size="sm">
                      container
                    </Badge>
                  )}
                </span>
              ),
            }))}
          />
        </div>
        <Mono style={{ fontSize: 11, color: TEXT_MUTED }}>
          共 {form.containers.filter((c) => !c.isInit).length} 个业务容器 ·{' '}
          {sidecarCount > 0 ? `${sidecarCount} 个常驻 Sidecar · ` : ''}
          {initOnlyCount} 个 Init 容器
        </Mono>
      </div>

      {/* 镜像与拉取策略 */}
      <SandboxBlock title={`容器镜像与拉取策略 (${curC.name})`}>
        <div
          style={{
            display: 'grid',
            gridTemplateColumns: curC.isInit && !isNarrow ? '1fr auto auto' : '1fr auto',
            gap: 16,
            alignItems: 'end',
          }}
        >
          <Labeled label="容器镜像地址 (image)">
            <Input
              value={curC.image}
              onChange={(e) => updC({ image: e.target.value })}
              placeholder="registry.example.com/ns/app:tag"
              className="font-mono"
            />
          </Labeled>
          {curC.isInit && (
            <Labeled label="运行模式 (restartPolicy)">
              <SegmentedControl<'oneshot' | 'sidecar'>
                disabled={readonly || undefined}
                value={isNativeSidecar(curC) ? 'sidecar' : 'oneshot'}
                onChange={(v) => updC({ restartPolicy: v === 'sidecar' ? 'Always' : undefined })}
                options={[
                  { value: 'oneshot', label: '一次性初始化' },
                  { value: 'sidecar', label: '常驻 Sidecar (Always)' },
                ]}
              />
            </Labeled>
          )}
          <Labeled label="拉取策略 (imagePullPolicy)">
            <SegmentedControl
              disabled={readonly || undefined}
              value={curC.pullPolicy}
              onChange={(v) => updC({ pullPolicy: String(v) })}
              options={['Always', 'IfNotPresent', 'Never']}
            />
          </Labeled>
        </div>
      </SandboxBlock>

      {/* 资源配额（带快捷规格胶囊，中性标题色） */}
      <SandboxBlock
        title="计算资源配额 (resources.requests & limits)"
        extra={
          <div className="flex flex-wrap items-center gap-1.5">
            <span style={{ fontSize: 11, color: TEXT_MUTED }}>
              <Zap size="1em" className="mr-1 inline align-[-0.125em]" />
              快捷规格：
            </span>
            {RESOURCE_PRESETS.map((preset) => {
              const matched =
                curC.reqCpu === preset.reqCpu &&
                curC.reqMem === preset.reqMem &&
                curC.limCpu === preset.limCpu &&
                curC.limMem === preset.limMem
              return (
                <button
                  key={preset.label}
                  type="button"
                  disabled={readonly || undefined}
                  onClick={() => {
                    if (readonly) return
                    updC({
                      reqCpu: preset.reqCpu,
                      reqMem: preset.reqMem,
                      limCpu: preset.limCpu,
                      limMem: preset.limMem,
                    })
                  }}
                  className="tabular-nums"
                  style={{
                    height: 24,
                    padding: '0 9px',
                    borderRadius: 6,
                    border: 'none',
                    background: matched ? 'var(--cds-tint-brand)' : 'var(--cds-surface-3)',
                    color: matched ? C_BRAND : TEXT_SECONDARY,
                    fontFamily: MONO_FONT,
                    fontSize: 11,
                    fontWeight: matched ? 600 : 500,
                    cursor: readonly ? 'not-allowed' : 'pointer',
                    opacity: readonly ? 0.5 : 1,
                  }}
                >
                  {preset.label}
                </button>
              )
            })}
          </div>
        }
      >
        <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 18 }}>
          <div>
            <div style={{ fontSize: 11, fontWeight: 600, color: TEXT_MUTED, letterSpacing: '0.04em', marginBottom: 8 }}>
              REQUESTS 保底请求
            </div>
            <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 10 }}>
              <Labeled label="CPU 请求 (requests.cpu)">
                <Input
                  value={curC.reqCpu}
                  onChange={(e) => updC({ reqCpu: e.target.value })}
                  placeholder="如 250m"
                  className="font-mono"
                />
              </Labeled>
              <Labeled label="内存请求 (requests.memory)">
                <Input
                  value={curC.reqMem}
                  onChange={(e) => updC({ reqMem: e.target.value })}
                  placeholder="如 512Mi"
                  className="font-mono"
                />
              </Labeled>
            </div>
          </div>
          <div>
            <div style={{ fontSize: 11, fontWeight: 600, color: TEXT_MUTED, letterSpacing: '0.04em', marginBottom: 8 }}>
              LIMITS 硬性上限
            </div>
            <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 10 }}>
              <Labeled label="CPU 上限 (limits.cpu)">
                <Input
                  value={curC.limCpu}
                  onChange={(e) => updC({ limCpu: e.target.value })}
                  placeholder="如 1"
                  className="font-mono"
                />
              </Labeled>
              <Labeled label="内存上限 (limits.memory)">
                <Input
                  value={curC.limMem}
                  onChange={(e) => updC({ limMem: e.target.value })}
                  placeholder="如 1Gi"
                  className="font-mono"
                />
              </Labeled>
            </div>
          </div>
        </div>
      </SandboxBlock>

      {/* 启动命令与参数 */}
      <SandboxBlock title="启动命令与参数 (command & args)">
        <div style={{ display: 'grid', gridTemplateColumns: isNarrow ? '1fr' : '1fr 1fr', gap: 14 }}>
          <div>
            <div style={{ fontSize: 11, fontWeight: 600, color: TEXT_MUTED, letterSpacing: '0.04em', marginBottom: 6 }}>
              COMMAND（覆盖镜像 ENTRYPOINT，每行一个参数）
            </div>
            <Textarea
              aria-label="COMMAND（覆盖镜像 ENTRYPOINT，每行一个参数）"
              spellCheck={false}
              value={curC.command}
              onChange={(e) => updC({ command: e.target.value, rawCommand: undefined })}
              placeholder="留空使用镜像默认 ENTRYPOINT"
              rows={3}
              className="font-mono leading-[1.6]"
            />
          </div>
          <div>
            <div style={{ fontSize: 11, fontWeight: 600, color: TEXT_MUTED, letterSpacing: '0.04em', marginBottom: 6 }}>
              ARGS（覆盖镜像 CMD，每行一个参数）
            </div>
            <Textarea
              aria-label="ARGS（覆盖镜像 CMD，每行一个参数）"
              spellCheck={false}
              value={curC.args}
              onChange={(e) => updC({ args: e.target.value, rawArgs: undefined })}
              placeholder="留空使用镜像默认参数"
              rows={3}
              className="font-mono leading-[1.6]"
            />
          </div>
        </div>
      </SandboxBlock>

      {/* 容器端口声明（含 hostNetwork 前提下的 hostPort = containerPort 同步锁定） */}
      <SandboxBlock
        title={
          <div className="flex flex-wrap items-center gap-2">
            <span>容器端口声明 (ports)</span>
            <Badge tone={form.hostNetwork ? 'warning' : 'neutral'} size="sm">
              {form.hostNetwork ? 'hostNetwork 已开启 · 可启用 hostPort' : 'hostNetwork 未开启'}
            </Badge>
          </div>
        }
        extra={
          <div className="flex flex-wrap items-center gap-2">
            {!form.hostNetwork && (
              <CdsButton size="sm" variant="ghost" onClick={onJumpNetwork}>
                去开启主机网络
              </CdsButton>
            )}
            <CdsButton
              size="sm"
              variant="tinted"
              icon={<Plus size="1em" />}
              onClick={() => cListAdd('ports', createEmptyPortRow())}
            >
              添加端口
            </CdsButton>
          </div>
        }
      >
        {curC.ports.length > 0 ? (
          <>
            <ColsHead cols={['PORT NAME', 'CONTAINER PORT', 'PROTOCOL', 'HOST PORT (宿主机端口)', '']} grid={portGrid} />
            {curC.ports.map((p, i) => {
              const validCp = parseValidPortNumber(p.port)
              const validHp = parseValidPortNumber(p.hostPort)
              const switchDisabled = (!form.hostNetwork || validCp == null) && !p.hostPortEnabled
              const tooltipTitle = !form.hostNetwork && !p.hostPortEnabled
                ? '需先在「网络与 DNS」开启主机网络 (hostNetwork)'
                : form.hostNetwork && validCp == null && !p.hostPortEnabled
                  ? '请先填写有效的容器端口 (1-65535)'
                  : form.hostNetwork
                    ? '开启后按 Kubernetes 规范自动锁定 hostPort = containerPort'
                    : '当前为存量非主机网络 hostPort，点击可关闭移除'

              return (
                <div
                  key={i}
                  style={{
                    display: 'grid',
                    gridTemplateColumns: portGrid,
                    gap: 8,
                    marginBottom: 8,
                    alignItems: 'center',
                  }}
                >
                  <Input
                    aria-label={`端口 ${i + 1} 名称`}
                    value={p.name}
                    onChange={(e) => cListSet('ports', i, { name: e.target.value })}
                    placeholder="如 http"
                    className="font-mono"
                  />
                  <Input
                    aria-label={`端口 ${i + 1} 容器端口`}
                    value={p.port}
                    onChange={(e) => cListSet('ports', i, updatePortContainerPort(p, e.target.value, form.hostNetwork))}
                    placeholder="8080"
                    className="font-mono tabular-nums"
                  />
                  <Select
                    aria-label={`端口 ${i + 1} 协议`}
                    value={p.protocol}
                    onValueChange={(v) => v != null && cListSet('ports', i, { protocol: v })}
                    options={PROTOCOL_OPTIONS}
                  />
                  <div
                    className="flex items-center gap-2"
                    style={{
                      height: 32,
                      padding: '0 10px',
                      borderRadius: 6,
                      background: 'var(--cds-surface-2)',
                      minWidth: 0,
                    }}
                  >
                    <SimpleTooltip title={tooltipTitle}>
                      <span style={{ display: 'inline-flex', alignItems: 'center', flexShrink: 0 }}>
                        <Switch
                          size="sm"
                          aria-label={`端口 ${i + 1} 启用 hostPort`}
                          checked={p.hostPortEnabled}
                          disabled={switchDisabled || undefined}
                          onCheckedChange={(checked) => cListSet('ports', i, togglePortHostPort(p, checked))}
                        />
                      </span>
                    </SimpleTooltip>
                    {p.hostPortEnabled ? (
                      form.hostNetwork ? (
                        <Mono
                          style={{
                            fontSize: 12,
                            color: validCp != null ? C_WARNING : TEXT_MUTED,
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            whiteSpace: 'nowrap',
                          }}
                        >
                          {validCp != null ? `= ${validCp}` : '待填合法端口'}
                        </Mono>
                      ) : (
                        <Mono
                          style={{
                            fontSize: 12,
                            color: C_WARNING,
                            overflow: 'hidden',
                            textOverflow: 'ellipsis',
                            whiteSpace: 'nowrap',
                          }}
                        >
                          {validHp != null ? `存量 :${validHp}` : '端口非法'}
                        </Mono>
                      )
                    ) : (
                      <span
                        style={{
                          fontSize: 12,
                          color: TEXT_MUTED,
                          overflow: 'hidden',
                          textOverflow: 'ellipsis',
                          whiteSpace: 'nowrap',
                        }}
                      >
                        {form.hostNetwork ? (validCp != null ? '未开启' : '待填容器端口') : '需主机网络'}
                      </span>
                    )}
                  </div>
                  <CdsButton aria-label="移除该容器端口" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => cListDel('ports', i)} />
                </div>
              )
            })}
            {portError && <PortError key={portError.seq} message={portError.message} />}
            {!form.hostNetwork && (
              <div style={{ fontSize: 12, color: TEXT_MUTED, marginTop: 6, lineHeight: 1.55 }}>
                宿主机端口 (<Mono>hostPort</Mono>) 需以开启主机网络 (<Mono>hostNetwork</Mono>) 为前提；开启后将按 Kubernetes 规范同步锁定 <Mono>hostPort = containerPort</Mono>，关闭主机网络时自动清除。
              </div>
            )}
            {hostPortMultiReplicaRisk && (
              <Alert
                className="mt-2.5"
                tone="warning"
                showIcon
                title={
                  kind === 'daemonset'
                    ? 'DaemonSet 已启用宿主机端口 (hostPort)：每个节点上的 Pod 将声明占用该宿主机端口，请确认各节点该端口未被其他进程占用。'
                    : `当前期望副本数为 ${form.replicas}（> 1）且启用了 hostPort：调度器禁止将相同宿主机端口的多个副本调度到同一节点，节点数不足时多余副本将保持 Pending。`
                }
              />
            )}
          </>
        ) : (
          <>
            <EmptyHint>
              未声明容器端口
              {!form.hostNetwork ? '（如需暴露宿主机端口 hostPort，请先在「网络与 DNS」开启 hostNetwork）' : ''}
            </EmptyHint>
            {portError && <PortError key={portError.seq} message={portError.message} />}
          </>
        )}
      </SandboxBlock>

      {/* 环境变量 Env & envFrom */}
      <SandboxBlock
        title={`环境变量 (env · ${curC.env.length} 项 / envFrom · ${curC.envFrom.length} 项)`}
        extra={
          <CdsButton
            size="sm"
            variant="tinted"
            icon={<Plus size="1em" />}
            onClick={() => cListAdd('env', { name: '', type: 'value', value: '', refName: '', refKey: '' })}
          >
            添加环境变量
          </CdsButton>
        }
      >
        <EnvEditor curC={curC} cListSet={cListSet} cListDel={cListDel} />
        <Separator className="my-3.5" />
        <EnvFromEditor curC={curC} cListSet={cListSet} cListAdd={cListAdd} cListDel={cListDel} />
      </SandboxBlock>

      {/* 健康检查探针（业务主容器与常驻原生 Sidecar 支持） */}
      {(!curC.isInit || curC.restartPolicy === 'Always') && (
        <SandboxBlock title="健康检查探针 (startupProbe / livenessProbe / readinessProbe)">
          <ProbesEditor curC={curC} updC={updC} />
        </SandboxBlock>
      )}

      {/* 生命周期钩子（业务主容器与常驻原生 Sidecar 支持） */}
      {(!curC.isInit || curC.restartPolicy === 'Always') && (
        <SandboxBlock title="容器生命周期钩子 (lifecycle.postStart & preStop)">
          <LifecycleEditor curC={curC} updC={updC} />
        </SandboxBlock>
      )}

      {/* 存储卷与挂载 */}
      <SandboxBlock
        title="存储卷与挂载路径 (volumeMounts & Pod volumes)"
        extra={
          <CdsButton
            size="sm"
            variant="tinted"
            icon={<Plus size="1em" />}
            onClick={() => cListAdd('mounts', { name: '', path: '', subPath: '', readOnly: false })}
          >
            添加容器挂载
          </CdsButton>
        }
      >
        <VolumesEditor form={form} curC={curC} cListSet={cListSet} cListDel={cListDel} listDel={listDel} />
      </SandboxBlock>
    </div>
  )
}

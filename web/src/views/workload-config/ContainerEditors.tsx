import { Plus, X } from 'lucide-react'
import { CdsButton, SegmentedControl } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { useReadonly } from '../../components/ui/readonly-context'
import { Select } from '../../components/ui/select'
import { Separator } from '../../components/ui/separator'
import { Textarea } from '../../components/ui/textarea'
import {
  C_BRAND,
  ENV_TYPE_OPTIONS,
  LIFECYCLE_OPTIONS,
  PROBE_MODE_OPTIONS,
  TEXT_MUTED,
} from './constants'
import { ColsHead, EmptyHint, FieldLabel, Labeled } from './SharedPrimitives'
import type {
  Any,
  ContainerForm,
  ContainerListKey,
  EnvType,
  Form,
  LifecycleHookRow,
  LifecycleMode,
  ProbeMode,
  ProbeRow,
} from './types'

const SCHEME_OPTIONS = [
  { value: 'HTTP', label: 'HTTP' },
  { value: 'HTTPS', label: 'HTTPS' },
] as const

export function EnvEditor({
  curC,
  cListSet,
  cListDel,
}: {
  curC: ContainerForm
  cListSet: <K extends ContainerListKey>(key: K, i: number, patch: Any) => void
  cListDel: <K extends ContainerListKey>(key: K, i: number) => void
}) {
  if (curC.env.length === 0) {
    return <EmptyHint>未配置环境变量</EmptyHint>
  }
  return (
    <>
      <ColsHead cols={['变量名 (NAME)', '来源类型 (SOURCE)', '变量值 / 引用对象与键名', '']} grid="1fr 172px 1.6fr 28px" />
      {curC.env.map((e, i) => {
        const isRef = e.type === 'configMapKeyRef' || e.type === 'secretKeyRef'
        return (
          <div
            key={i}
            style={{
              display: 'grid',
              gridTemplateColumns: '1fr 172px 1.6fr 28px',
              gap: 8,
              marginBottom: 8,
              alignItems: 'center',
            }}
          >
            <Input
              aria-label={`环境变量 ${i + 1} 变量名`}
              value={e.name}
              onChange={(ev) => cListSet('env', i, { name: ev.target.value })}
              placeholder="如 SPRING_PROFILES_ACTIVE"
              className="font-mono"
            />
            <Select<EnvType>
              aria-label={`环境变量 ${i + 1} 来源类型`}
              value={e.type}
              onValueChange={(v) => v != null && cListSet('env', i, { type: v })}
              options={ENV_TYPE_OPTIONS}
            />
            {isRef ? (
              <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: 6 }}>
                <Input
                  aria-label={`环境变量 ${i + 1} 引用对象名称`}
                  value={e.refName}
                  onChange={(ev) => cListSet('env', i, { refName: ev.target.value })}
                  placeholder={e.type === 'secretKeyRef' ? 'Secret 名称' : 'ConfigMap 名称'}
                  className="font-mono"
                />
                <Input
                  aria-label={`环境变量 ${i + 1} 引用键名`}
                  value={e.refKey}
                  onChange={(ev) => cListSet('env', i, { refKey: ev.target.value })}
                  placeholder="键名 key"
                  className="font-mono"
                />
              </div>
            ) : (
              <Input
                aria-label={`环境变量 ${i + 1} 变量值`}
                value={e.value}
                onChange={(ev) => cListSet('env', i, { value: ev.target.value })}
                placeholder={e.type === 'fieldRef' ? '如 status.podIP 或 metadata.namespace' : '变量值'}
                className="font-mono"
              />
            )}
            <CdsButton aria-label="移除该环境变量" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => cListDel('env', i)} />
          </div>
        )
      })}
    </>
  )
}

export function EnvFromEditor({
  curC,
  cListSet,
  cListAdd,
  cListDel,
}: {
  curC: ContainerForm
  cListSet: <K extends ContainerListKey>(key: K, i: number, patch: Any) => void
  cListAdd: <K extends ContainerListKey>(key: K, item: Any) => void
  cListDel: <K extends ContainerListKey>(key: K, i: number) => void
}) {
  return (
    <div>
      <div className="flex flex-wrap items-center justify-between gap-2" style={{ marginBottom: 8 }}>
        <FieldLabel style={{ marginBottom: 0 }}>批量环境变量注入 (envFrom · 注入整个 ConfigMap 或 Secret)</FieldLabel>
        <div className="flex items-center gap-2">
          <CdsButton size="sm" variant="tinted" icon={<Plus size="1em" />} onClick={() => cListAdd('envFrom', { kind: 'ConfigMap', name: '', prefix: '' })}>
            引用 ConfigMap
          </CdsButton>
          <CdsButton size="sm" variant="tinted" icon={<Plus size="1em" />} onClick={() => cListAdd('envFrom', { kind: 'Secret', name: '', prefix: '' })}>
            引用 Secret
          </CdsButton>
        </div>
      </div>
      {curC.envFrom.map((f, i) => (
        <div
          key={i}
          style={{
            display: 'grid',
            gridTemplateColumns: '96px 1.4fr 1fr 28px',
            gap: 8,
            alignItems: 'center',
            marginBottom: 8,
          }}
        >
          <Badge tone={f.kind === 'Secret' ? 'neutral' : 'info'} className="justify-center">
            {f.kind}
          </Badge>
          <Input
            aria-label={`批量注入 ${i + 1} ${f.kind} 名称`}
            value={f.name}
            onChange={(e) => cListSet('envFrom', i, { name: e.target.value })}
            placeholder={`${f.kind} 名称`}
            className="font-mono"
          />
          <Input
            aria-label={`批量注入 ${i + 1} 变量名前缀`}
            value={f.prefix}
            onChange={(e) => cListSet('envFrom', i, { prefix: e.target.value })}
            placeholder="变量名前缀 prefix（可选）"
            className="font-mono"
          />
          <CdsButton aria-label="移除该批量注入源" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => cListDel('envFrom', i)} />
        </div>
      ))}
      {curC.envFrom.length === 0 && <EmptyHint>未配置 envFrom 批量引用</EmptyHint>}
    </div>
  )
}

export function ProbesEditor({ curC, updC }: { curC: ContainerForm; updC: (patch: Partial<ContainerForm>) => void }) {
  const readonly = useReadonly()
  const blocks: { key: 'startup' | 'liveness' | 'readiness'; title: string; hint: string }[] = [
    { key: 'startup', title: 'startupProbe 启动探针', hint: '保护慢启动应用，成功前抑制存活探针' },
    { key: 'liveness', title: 'livenessProbe 存活探针', hint: '连续失败达到阈值时重启容器' },
    { key: 'readiness', title: 'readinessProbe 就绪探针', hint: '连续失败时从 Service Endpoints 摘除流量' },
  ]
  const setP = (key: 'startup' | 'liveness' | 'readiness', patch: Partial<ProbeRow>) =>
    updC({ [key]: { ...curC[key], ...patch, touched: true } })

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      {blocks.map((b) => {
        const p = curC[b.key]
        const active = p.mode !== 'none'
        return (
          <div
            key={b.key}
            style={{
              padding: '13px 15px',
              borderRadius: 8,
              background: 'var(--cds-surface-2)',
              borderLeft: `2px solid ${active ? C_BRAND : 'var(--cds-border-strong)'}`,
            }}
          >
            <div className="flex flex-wrap items-center justify-between gap-[10px]" style={{ marginBottom: active ? 12 : 0 }}>
              <div className="flex items-center gap-2">
                <span style={{ fontSize: 13, fontWeight: 600 }}>{b.title}</span>
                <span style={{ fontSize: 11, color: TEXT_MUTED }}>{b.hint}</span>
              </div>
              <SegmentedControl<ProbeMode>
                size="sm"
                disabled={readonly || undefined}
                value={p.mode}
                onChange={(v) => setP(b.key, { mode: v })}
                options={PROBE_MODE_OPTIONS}
              />
            </div>

            {p.mode === 'httpGet' && (
              <div style={{ display: 'grid', gridTemplateColumns: '110px 2fr 1fr', gap: 10, marginBottom: 10 }}>
                <Labeled label="协议 (scheme)">
                  <Select<'HTTP' | 'HTTPS'>
                    value={p.scheme}
                    onValueChange={(v) => v != null && setP(b.key, { scheme: v })}
                    options={SCHEME_OPTIONS}
                  />
                </Labeled>
                <Labeled label="探测路径 (path)">
                  <Input
                    value={p.path}
                    onChange={(e) => setP(b.key, { path: e.target.value })}
                    placeholder="/healthz"
                    className="font-mono"
                  />
                </Labeled>
                <Labeled label="端口 (port)">
                  <Input
                    value={p.port}
                    onChange={(e) => setP(b.key, { port: e.target.value })}
                    placeholder="8080"
                    className="font-mono"
                  />
                </Labeled>
              </div>
            )}

            {p.mode === 'tcpSocket' && (
              <div style={{ marginBottom: 10, maxWidth: 240 }}>
                <Labeled label="TCP 探测端口 (port)">
                  <Input
                    value={p.port}
                    onChange={(e) => setP(b.key, { port: e.target.value })}
                    placeholder="3306"
                    className="font-mono"
                  />
                </Labeled>
              </div>
            )}

            {p.mode === 'exec' && (
              <div style={{ marginBottom: 10 }}>
                <Labeled label="探测命令 (exec.command，每行一个参数)">
                  <Textarea
                    rows={2}
                    spellCheck={false}
                    value={p.command}
                    onChange={(e) => setP(b.key, { command: e.target.value })}
                    placeholder={'/bin/sh\n-c\ncat /tmp/healthy'}
                    className="font-mono"
                  />
                </Labeled>
              </div>
            )}

            {p.mode === 'grpc' && (
              <div style={{ display: 'grid', gridTemplateColumns: '1fr 2fr', gap: 10, marginBottom: 10 }}>
                <Labeled label="gRPC 端口 (port)">
                  <Input
                    value={p.port}
                    onChange={(e) => setP(b.key, { port: e.target.value })}
                    placeholder="9090"
                    className="font-mono"
                  />
                </Labeled>
                <Labeled label="服务名 (service，可选)">
                  <Input
                    value={p.service}
                    onChange={(e) => setP(b.key, { service: e.target.value })}
                    placeholder="留空探测默认服务"
                    className="font-mono"
                  />
                </Labeled>
              </div>
            )}

            {active && (
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(5, 1fr)', gap: 10 }}>
                <Labeled label="初始延迟 delay(s)">
                  <Input value={p.delay} onChange={(e) => setP(b.key, { delay: e.target.value })} placeholder="5" className="font-mono" />
                </Labeled>
                <Labeled label="间隔 period(s)">
                  <Input value={p.period} onChange={(e) => setP(b.key, { period: e.target.value })} placeholder="10" className="font-mono" />
                </Labeled>
                <Labeled label="超时 timeout(s)">
                  <Input value={p.timeout} onChange={(e) => setP(b.key, { timeout: e.target.value })} placeholder="1" className="font-mono" />
                </Labeled>
                <Labeled label="失败阈值 failure">
                  <Input value={p.threshold} onChange={(e) => setP(b.key, { threshold: e.target.value })} placeholder="3" className="font-mono" />
                </Labeled>
                <Labeled label="成功阈值 success">
                  <Input value={p.successThreshold} onChange={(e) => setP(b.key, { successThreshold: e.target.value })} placeholder="1" className="font-mono" />
                </Labeled>
              </div>
            )}
          </div>
        )
      })}
    </div>
  )
}

export function LifecycleEditor({ curC, updC }: { curC: ContainerForm; updC: (patch: Partial<ContainerForm>) => void }) {
  const readonly = useReadonly()
  const hooks: { key: 'postStart' | 'preStop'; title: string; hint: string }[] = [
    { key: 'postStart', title: 'postStart 启动后钩子', hint: '容器创建后立即异步执行' },
    { key: 'preStop', title: 'preStop 终止前钩子', hint: '收到 SIGTERM 前执行优雅排空脚本或请求' },
  ]
  const setHook = (key: 'postStart' | 'preStop', patch: Partial<LifecycleHookRow>) =>
    updC({ [key]: { ...curC[key], ...patch }, lifecycleTouched: true })

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
      {hooks.map((h) => {
        const val = curC[h.key]
        const active = val.mode !== 'none'
        return (
          <div
            key={h.key}
            style={{
              padding: '13px 15px',
              borderRadius: 8,
              background: 'var(--cds-surface-2)',
              borderLeft: `2px solid ${active ? C_BRAND : 'var(--cds-border-strong)'}`,
            }}
          >
            <div className="flex flex-wrap items-center justify-between gap-[10px]" style={{ marginBottom: active ? 12 : 0 }}>
              <div className="flex items-center gap-2">
                <span style={{ fontSize: 13, fontWeight: 600 }}>{h.title}</span>
                <span style={{ fontSize: 11, color: TEXT_MUTED }}>{h.hint}</span>
              </div>
              <SegmentedControl<LifecycleMode>
                size="sm"
                disabled={readonly || undefined}
                value={val.mode}
                onChange={(v) => setHook(h.key, { mode: v })}
                options={LIFECYCLE_OPTIONS}
              />
            </div>

            {val.mode === 'exec' && (
              <Labeled label="执行命令 (exec.command，每行一个参数)">
                <Textarea
                  rows={2}
                  spellCheck={false}
                  value={val.command}
                  onChange={(e) => setHook(h.key, { command: e.target.value })}
                  placeholder={'/bin/sh\n-c\nsleep 5'}
                  className="font-mono"
                />
              </Labeled>
            )}

            {val.mode === 'httpGet' && (
              <div style={{ display: 'grid', gridTemplateColumns: '110px 2fr 1fr', gap: 10 }}>
                <Labeled label="协议 (scheme)">
                  <Select<'HTTP' | 'HTTPS'>
                    value={val.scheme}
                    onValueChange={(v) => v != null && setHook(h.key, { scheme: v })}
                    options={SCHEME_OPTIONS}
                  />
                </Labeled>
                <Labeled label="请求路径 (path)">
                  <Input
                    value={val.path}
                    onChange={(e) => setHook(h.key, { path: e.target.value })}
                    placeholder="/shutdown"
                    className="font-mono"
                  />
                </Labeled>
                <Labeled label="端口 (port)">
                  <Input
                    value={val.port}
                    onChange={(e) => setHook(h.key, { port: e.target.value })}
                    placeholder="8080"
                    className="font-mono"
                  />
                </Labeled>
              </div>
            )}

            {val.mode === 'tcpSocket' && (
              <div style={{ maxWidth: 240 }}>
                <Labeled label="TCP 端口 (port)">
                  <Input
                    value={val.port}
                    onChange={(e) => setHook(h.key, { port: e.target.value })}
                    placeholder="8080"
                    className="font-mono"
                  />
                </Labeled>
              </div>
            )}
          </div>
        )
      })}
    </div>
  )
}

export function VolumesEditor({
  form,
  curC,
  cListSet,
  cListDel,
  listDel,
}: {
  form: Form
  curC: ContainerForm
  cListSet: <K extends ContainerListKey>(key: K, i: number, patch: Any) => void
  cListDel: <K extends ContainerListKey>(key: K, i: number) => void
  listDel: <K extends keyof Form>(key: K, i: number) => void
}) {
  const readonly = useReadonly()
  return (
    <>
      <FieldLabel>容器挂载点 (volumeMounts · {curC.name})</FieldLabel>
      {curC.mounts.length > 0 ? (
        <>
          <ColsHead cols={['VOLUME NAME', 'MOUNT PATH', 'SUBPATH（可选）', '读写', '']} grid="1fr 1.3fr 1fr auto 28px" />
          {curC.mounts.map((m, i) => (
            <div
              key={i}
              style={{
                display: 'grid',
                gridTemplateColumns: '1fr 1.3fr 1fr auto 28px',
                gap: 8,
                marginBottom: 8,
                alignItems: 'center',
              }}
            >
              <Input
                aria-label={`挂载 ${i + 1} 卷名`}
                value={m.name}
                onChange={(e) => cListSet('mounts', i, { name: e.target.value })}
                placeholder="卷名"
                className="font-mono"
              />
              <Input
                aria-label={`挂载 ${i + 1} 挂载路径`}
                value={m.path}
                onChange={(e) => cListSet('mounts', i, { path: e.target.value })}
                placeholder="/etc/config"
                className="font-mono"
              />
              <Input
                aria-label={`挂载 ${i + 1} 子路径`}
                value={m.subPath}
                onChange={(e) => cListSet('mounts', i, { subPath: e.target.value })}
                placeholder="子路径 subPath"
                className="font-mono"
              />
              <Badge
                tone={m.readOnly ? 'warning' : 'success'}
                title="点击切换只读/读写"
                pressed={m.readOnly}
                onClick={readonly ? undefined : () => cListSet('mounts', i, { readOnly: !m.readOnly })}
                className="justify-center"
              >
                {m.readOnly ? 'RO' : 'RW'}
              </Badge>
              <CdsButton aria-label="移除该容器挂载" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => cListDel('mounts', i)} />
            </div>
          ))}
        </>
      ) : (
        <EmptyHint>当前容器未声明挂载点</EmptyHint>
      )}

      <Separator className="my-3.5" />

      <FieldLabel>Pod 级存储卷声明 (spec.template.spec.volumes)</FieldLabel>
      {form.volumes.map((v, i) => (
        <div
          key={i}
          style={{
            display: 'flex',
            alignItems: 'center',
            gap: 10,
            background: 'var(--cds-surface-2)',
            borderRadius: 8,
            padding: '10px 13px',
            marginBottom: 8,
          }}
        >
          <Badge>{v.type}</Badge>
          <div style={{ flex: 1, minWidth: 0 }}>
            <div className="font-mono" style={{ fontSize: 13, fontWeight: 600 }}>{v.name}</div>
            <div className="font-mono" style={{ fontSize: 11, color: TEXT_MUTED }}>{v.source}</div>
          </div>
          <CdsButton aria-label="移除该 Pod 存储卷" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('volumes', i)} />
        </div>
      ))}
      {form.volumes.length === 0 && <EmptyHint>未声明 Pod 存储卷</EmptyHint>}
    </>
  )
}

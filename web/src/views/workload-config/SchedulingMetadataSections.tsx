import { useMemo } from 'react'
import { Lock, Plus, X } from 'lucide-react'
import { CdsButton, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Combobox } from '../../components/ui/combobox'
import { Input } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { Separator } from '../../components/ui/separator'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { Text } from '../../components/ui/typography'
import type { NodeDetail, SecretInfo } from '../../api/types'
import {
  EFFECTS,
  nodeMeta,
  nodeStatusColor,
  nodeStatusLabel,
  OPS,
  TEXT_MUTED,
  TEXT_SECONDARY,
  TOL_OPS,
} from './constants'
import { ColsHead, EmptyHint, FieldLabel, Labeled, SandboxBlock } from './SharedPrimitives'
import type { Any, Form } from './types'

const OP_OPTIONS = OPS.map((o) => ({ value: o, label: o }))
const TOL_OP_OPTIONS = TOL_OPS.map((o) => ({ value: o, label: o }))
const EFFECT_OPTIONS = EFFECTS.map((o) => ({ value: o, label: o || '（全部 Effect）' }))

// ============================ 模块 3：调度与运行时 ============================
export function SchedulingSection({
  form,
  upd,
  listSet,
  listAdd,
  listDel,
  nodes,
  secrets,
}: {
  form: Form
  upd: (p: Partial<Form>) => void
  listSet: <K extends keyof Form>(key: K, i: number, patch: Any) => void
  listAdd: <K extends keyof Form>(key: K, item: Any) => void
  listDel: <K extends keyof Form>(key: K, i: number) => void
  nodes: NodeDetail[]
  secrets: SecretInfo[]
}) {
  // 镜像拉取 Secret 候选：优先展示 dockerconfigjson 类型
  // shortcut: Combobox 的 label 只支持字符串，旧版下拉里的 Secret 类型标签改为「类型可被搜索」，ui/combobox 支持 ReactNode label 后再补回
  const secretOptions = useMemo(() => {
    const sorted = secrets.toSorted((a, b) => {
      const aDocker = a.type?.includes('docker') ? 0 : 1
      const bDocker = b.type?.includes('docker') ? 0 : 1
      return aDocker - bDocker || a.name.localeCompare(b.name)
    })
    return sorted.map((s) => ({ value: s.name, label: s.name, keywords: s.type || 'Opaque' }))
  }, [secrets])

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
      {/* 运行时与镜像凭证 */}
      <SandboxBlock title="Pod 运行时与镜像拉取凭证 (Runtime & PullSecrets)">
        <div style={{ display: 'grid', gridTemplateColumns: '240px 1fr', gap: 16, alignItems: 'start' }}>
          <Labeled label="优雅终止宽限期 (terminationGracePeriodSeconds)">
            <Input
              value={form.terminationGracePeriodSeconds}
              onChange={(e) => upd({ terminationGracePeriodSeconds: e.target.value })}
              placeholder="默认 30 秒"
              suffix={<span style={{ fontSize: 11, color: TEXT_MUTED }}>秒</span>}
              className="font-mono"
            />
          </Labeled>
          <Labeled label="镜像拉取凭证 (imagePullSecrets，可下拉选择或直接输入 Secret 名)">
            <Combobox
              multiple
              allowCreate
              value={form.pullSecrets}
              onValueChange={(vals) => upd({ pullSecrets: vals.map(String) })}
              options={secretOptions}
              placeholder="选择当前命名空间 Secret 或输入名称后回车"
              className="font-mono"
            />
          </Labeled>
        </div>
      </SandboxBlock>

      {/* 指定节点与 NodeSelector */}
      <SandboxBlock
        title="指定节点与标签选择器 (nodeName & nodeSelector)"
        extra={
          <CdsButton size="sm" variant="tinted" icon={<Plus size="1em" />} onClick={() => listAdd('nodeSelector', { key: '', val: '' })}>
            添加 nodeSelector
          </CdsButton>
        }
      >
        <FieldLabel>固定节点绑定 (spec.template.spec.nodeName)</FieldLabel>
        <NodePicker value={form.nodeName} nodes={nodes} onChange={(name) => upd({ nodeName: name })} />

        <Separator className="my-3.5" />

        <FieldLabel>节点标签选择器 (nodeSelector · 键值需全部精确匹配)</FieldLabel>
        {form.nodeSelector.length > 0 ? (
          <>
            <ColsHead cols={['LABEL KEY', 'LABEL VALUE', '']} grid="1fr 1fr 28px" />
            {form.nodeSelector.map((n, i) => (
              <div
                key={i}
                style={{ display: 'grid', gridTemplateColumns: '1fr 1fr 28px', gap: 8, marginBottom: 8, alignItems: 'center' }}
              >
                <Input
                  aria-label={`节点选择器 ${i + 1} 标签键`}
                  value={n.key}
                  onChange={(e) => listSet('nodeSelector', i, { key: e.target.value })}
                  placeholder="如 kubernetes.io/os"
                  className="font-mono"
                />
                <Input
                  aria-label={`节点选择器 ${i + 1} 标签值`}
                  value={n.val}
                  onChange={(e) => listSet('nodeSelector', i, { val: e.target.value })}
                  placeholder="如 linux"
                  className="font-mono"
                />
                <CdsButton aria-label="移除该节点选择器标签" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('nodeSelector', i)} />
              </div>
            ))}
          </>
        ) : (
          <EmptyHint>未配置 nodeSelector</EmptyHint>
        )}
      </SandboxBlock>

      {/* 节点亲和性 (nodeAffinity) */}
      <SandboxBlock
        title="节点亲和性 (nodeAffinity)"
        extra={
          <span style={{ fontSize: 11, color: TEXT_MUTED }}>
            {form.affinityTouched ? '已修改（保存时更新）' : '未改动时原样保留原始复杂条件'}
          </span>
        }
      >
        {/* 硬亲和 */}
        <div style={{ marginBottom: 16 }}>
          <div className="flex items-center justify-between" style={{ marginBottom: 8 }}>
            <div className="flex items-center gap-2">
              <Badge tone="error">硬亲和 Required</Badge>
              <span style={{ fontSize: 12, color: TEXT_SECONDARY }}>调度时必须满足的节点标签表达式</span>
            </div>
            <CdsButton
              size="sm"
              variant="tinted"
              icon={<Plus size="1em" />}
              onClick={() => listAdd('affHard', { termIdx: 0, key: '', op: 'In', values: '' })}
            >
              添加硬亲和规则
            </CdsButton>
          </div>
          {form.affHard.length > 0 ? (
            <>
              <ColsHead cols={['KEY', 'OPERATOR', 'VALUES（逗号分隔）', '']} grid="1.4fr 120px 1.4fr 28px" />
              {form.affHard.map((r, i) => (
                <div
                  key={i}
                  style={{
                    display: 'grid',
                    gridTemplateColumns: '1.4fr 120px 1.4fr 28px',
                    gap: 8,
                    marginBottom: 8,
                    alignItems: 'center',
                  }}
                >
                  <Input
                    aria-label={`硬亲和规则 ${i + 1} 标签键`}
                    value={r.key}
                    onChange={(e) => listSet('affHard', i, { key: e.target.value })}
                    placeholder="如 kubernetes.io/hostname"
                    className="font-mono"
                  />
                  <Select
                    aria-label={`硬亲和规则 ${i + 1} 操作符`}
                    value={r.op}
                    onValueChange={(v) => v != null && listSet('affHard', i, { op: v })}
                    options={OP_OPTIONS}
                  />
                  <Input
                    aria-label={`硬亲和规则 ${i + 1} 值`}
                    value={r.values}
                    disabled={(r.op === 'Exists' || r.op === 'DoesNotExist') || undefined}
                    onChange={(e) => listSet('affHard', i, { values: e.target.value })}
                    placeholder={r.op === 'Exists' || r.op === 'DoesNotExist' ? '无需填写值' : '多个值用逗号分隔'}
                    className="font-mono"
                  />
                  <CdsButton aria-label="移除该必需节点标签表达式" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('affHard', i)} />
                </div>
              ))}
            </>
          ) : (
            <EmptyHint>未配置硬亲和规则</EmptyHint>
          )}
        </div>

        <Separator className="my-3" />

        {/* 软亲和 */}
        <div>
          <div className="flex items-center justify-between" style={{ marginBottom: 8 }}>
            <div className="flex items-center gap-2">
              <Badge tone="info">软亲和 Preferred</Badge>
              <span style={{ fontSize: 12, color: TEXT_SECONDARY }}>按权重 (1-100) 优先选择的节点标签规则</span>
            </div>
            <CdsButton
              size="sm"
              variant="tinted"
              icon={<Plus size="1em" />}
              onClick={() => {
                const nextTermIdx = form.affSoft.reduce((m, r) => Math.max(m, (r.termIdx ?? 0) + 1), 1000)
                listAdd('affSoft', { termIdx: nextTermIdx, weight: '10', key: '', op: 'In', values: '' })
              }}
            >
              添加软亲和规则
            </CdsButton>
          </div>
          {form.affSoft.length > 0 ? (
            <>
              <ColsHead cols={['WEIGHT', 'KEY', 'OPERATOR', 'VALUES（逗号分隔）', '']} grid="80px 1.3fr 120px 1.2fr 28px" />
              {form.affSoft.map((r, i) => (
                <div
                  key={i}
                  style={{
                    display: 'grid',
                    gridTemplateColumns: '80px 1.3fr 120px 1.2fr 28px',
                    gap: 8,
                    marginBottom: 8,
                    alignItems: 'center',
                  }}
                >
                  <Input
                    aria-label={`软亲和规则 ${i + 1} 权重`}
                    value={r.weight}
                    onChange={(e) => {
                      const nextWeight = e.target.value
                      upd({
                        affinityTouched: true,
                        affSoft: form.affSoft.map((row, idx) =>
                          idx === i || (r.termIdx != null && row.termIdx === r.termIdx)
                            ? { ...row, weight: nextWeight }
                            : row,
                        ),
                      })
                    }}
                    className="font-mono tabular-nums text-center"
                  />
                  <Input
                    aria-label={`软亲和规则 ${i + 1} 标签键`}
                    value={r.key}
                    onChange={(e) => listSet('affSoft', i, { key: e.target.value })}
                    placeholder="标签键"
                    className="font-mono"
                  />
                  <Select
                    aria-label={`软亲和规则 ${i + 1} 操作符`}
                    value={r.op}
                    onValueChange={(v) => v != null && listSet('affSoft', i, { op: v })}
                    options={OP_OPTIONS}
                  />
                  <Input
                    aria-label={`软亲和规则 ${i + 1} 值`}
                    value={r.values}
                    disabled={(r.op === 'Exists' || r.op === 'DoesNotExist') || undefined}
                    onChange={(e) => listSet('affSoft', i, { values: e.target.value })}
                    placeholder="逗号分隔"
                    className="font-mono"
                  />
                  <CdsButton aria-label="移除该权重标签规则" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('affSoft', i)} />
                </div>
              ))}
            </>
          ) : (
            <EmptyHint>未配置软亲和规则</EmptyHint>
          )}
        </div>
      </SandboxBlock>

      {/* 污点容忍 (tolerations) */}
      <SandboxBlock
        title="节点污点容忍 (tolerations)"
        extra={
          <CdsButton
            size="sm"
            variant="tinted"
            icon={<Plus size="1em" />}
            onClick={() => listAdd('tolerations', { key: '', op: 'Equal', value: '', effect: 'NoSchedule', tolerationSeconds: '' })}
          >
            添加污点容忍
          </CdsButton>
        }
      >
        {form.tolerations.length > 0 ? (
          <>
            <ColsHead cols={['TAINT KEY', 'OPERATOR', 'VALUE', 'EFFECT', '驱逐宽限(s)', '']} grid="1.3fr 96px 1fr 140px 90px 28px" />
            {form.tolerations.map((t, i) => {
              const isExists = t.op === 'Exists'
              return (
                <div
                  key={i}
                  style={{
                    display: 'grid',
                    gridTemplateColumns: '1.3fr 96px 1fr 140px 90px 28px',
                    gap: 8,
                    marginBottom: 8,
                    alignItems: 'center',
                  }}
                >
                  <Input
                    aria-label={`污点容忍 ${i + 1} 污点键`}
                    value={t.key}
                    onChange={(e) => listSet('tolerations', i, { key: e.target.value })}
                    placeholder="留空匹配全部键"
                    className="font-mono"
                  />
                  <Select
                    aria-label={`污点容忍 ${i + 1} 操作符`}
                    value={t.op}
                    onValueChange={(v) => v != null && listSet('tolerations', i, { op: v })}
                    options={TOL_OP_OPTIONS}
                  />
                  <Input
                    aria-label={`污点容忍 ${i + 1} 值`}
                    value={isExists ? '' : t.value}
                    disabled={isExists || undefined}
                    onChange={(e) => listSet('tolerations', i, { value: e.target.value })}
                    placeholder={isExists ? 'Exists 时留空' : 'value'}
                    className="font-mono"
                  />
                  <Select
                    aria-label={`污点容忍 ${i + 1} Effect`}
                    value={t.effect}
                    onValueChange={(v) => v != null && listSet('tolerations', i, { effect: v })}
                    options={EFFECT_OPTIONS}
                  />
                  <Input
                    aria-label={`污点容忍 ${i + 1} 驱逐宽限秒数`}
                    value={t.tolerationSeconds}
                    onChange={(e) => listSet('tolerations', i, { tolerationSeconds: e.target.value })}
                    placeholder="可选"
                    className="font-mono"
                  />
                  <CdsButton aria-label="移除该污点容忍" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('tolerations', i)} />
                </div>
              )
            })}
          </>
        ) : (
          <EmptyHint>未配置污点容忍</EmptyHint>
        )}
      </SandboxBlock>
    </div>
  )
}

function NodePicker({ value, nodes, onChange }: { value: string; nodes: NodeDetail[]; onChange: (name: string) => void }) {
  // shortcut: Combobox 的 label 只支持字符串，下拉里没有节点状态 / 可用区 / 污点，改为在右侧显示已选节点的这些信息；ui/combobox 支持 ReactNode label 后再补回
  const options = useMemo(
    () => [
      { value: '', label: '自动调度（推荐）', keywords: 'kube-scheduler 按亲和规则选节点' },
      ...nodes.map((n) => {
        const name = n.metadata?.name ?? ''
        return { value: name, label: name }
      }),
    ],
    [nodes],
  )
  const picked = nodes.find((n) => n.metadata?.name === value)
  const m = picked ? nodeMeta(picked) : null
  return (
    <div style={{ display: 'grid', gridTemplateColumns: 'minmax(0, 340px) 1fr', gap: 14, alignItems: 'center' }}>
      <Combobox
        aria-label="固定节点绑定 (spec.template.spec.nodeName)"
        value={value}
        onValueChange={(v) => v != null && onChange(String(v))}
        options={options}
        className="font-mono"
      />
      <div className="flex min-w-0 flex-col gap-1">
        {m && (
          <div className="flex min-w-0 items-center gap-2">
            <span style={{ width: 8, height: 8, borderRadius: '50%', background: nodeStatusColor(m.status), flex: 'none' }} />
            <Text type="secondary" size="caption" className="min-w-0 flex-1 truncate">
              {m.zone} · {m.spec} · {nodeStatusLabel(m.status)}
            </Text>
            {m.taint && <Badge tone="warning" size="sm">{m.taint}</Badge>}
          </div>
        )}
        <Text type="secondary" size="footnote">
          直接把 Pod 固定到指定节点（跳过调度器）；留空为自动调度。
        </Text>
      </div>
    </div>
  )
}

// ============================ 模块 5：标签与注解 ============================
export function MetadataSection({
  form,
  listSet,
  listAdd,
  listDel,
}: {
  form: Form
  listSet: <K extends keyof Form>(key: K, i: number, patch: Any) => void
  listAdd: <K extends keyof Form>(key: K, item: Any) => void
  listDel: <K extends keyof Form>(key: K, i: number) => void
}) {
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
      {/* Pod 模板级标签与注解 */}
      <SandboxBlock
        title="Pod 模板标签与注解 (spec.template.metadata)"
        extra={
          <div className="flex items-center gap-2">
            <CdsButton size="sm" variant="tinted" icon={<Plus size="1em" />} onClick={() => listAdd('podLabels', { key: '', val: '' })}>
              添加 Pod 标签
            </CdsButton>
            <CdsButton size="sm" variant="tinted" icon={<Plus size="1em" />} onClick={() => listAdd('podAnnotations', { key: '', val: '' })}>
              添加 Pod 注解
            </CdsButton>
          </div>
        }
      >
        <Text type="secondary" size="footnote" className="mb-2.5 block">
          直接作用于滚动重建出的 Pod 实例。其中与 <Mono>spec.selector.matchLabels</Mono> 匹配的标签键已自动锁定，防止破坏控制器关联。
        </Text>

        <FieldLabel>Pod 模板标签 (spec.template.metadata.labels)</FieldLabel>
        {form.podLabels.length > 0 ? (
          <>
            <ColsHead cols={['KEY', 'VALUE', '状态 / 操作']} grid="1fr 1fr 92px" />
            {form.podLabels.map((l, i) => {
              const isLocked = Boolean(l.locked)
              return (
                <div
                  key={i}
                  style={{
                    display: 'grid',
                    gridTemplateColumns: '1fr 1fr 92px',
                    gap: 8,
                    marginBottom: 8,
                    alignItems: 'center',
                  }}
                >
                  <Input
                    aria-label={`Pod 标签 ${i + 1} 键`}
                    value={l.key}
                    disabled={isLocked || undefined}
                    onChange={(e) => listSet('podLabels', i, { key: e.target.value })}
                    placeholder="标签键"
                    className="font-mono"
                  />
                  <Input
                    aria-label={`Pod 标签 ${i + 1} 值`}
                    value={l.val}
                    disabled={isLocked || undefined}
                    onChange={(e) => listSet('podLabels', i, { val: e.target.value })}
                    placeholder="标签值"
                    className="font-mono"
                  />
                  {isLocked ? (
                    <SimpleTooltip title="Kubernetes 约束：spec.selector.matchLabels 不可变，禁止修改或删除此标签">
                      <span className="inline-flex justify-center">
                        <Badge tone="warning" icon={<Lock size="1em" />}>
                          Selector
                        </Badge>
                      </span>
                    </SimpleTooltip>
                  ) : (
                    <CdsButton aria-label="移除该 Pod 标签" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('podLabels', i)} />
                  )}
                </div>
              )
            })}
          </>
        ) : (
          <EmptyHint>无 Pod 模板标签</EmptyHint>
        )}

        <Separator className="my-3.5" />

        <FieldLabel>Pod 模板注解 (spec.template.metadata.annotations)</FieldLabel>
        {form.podAnnotations.length > 0 ? (
          <>
            <ColsHead cols={['ANNOTATION KEY', 'ANNOTATION VALUE', '']} grid="1fr 1.3fr 28px" />
            {form.podAnnotations.map((a, i) => (
              <div
                key={i}
                style={{
                  display: 'grid',
                  gridTemplateColumns: '1fr 1.3fr 28px',
                  gap: 8,
                  marginBottom: 8,
                  alignItems: 'center',
                }}
              >
                <Input
                  aria-label={`Pod 注解 ${i + 1} 键`}
                  value={a.key}
                  onChange={(e) => listSet('podAnnotations', i, { key: e.target.value })}
                  placeholder="如 prometheus.io/scrape"
                  className="font-mono"
                />
                <Input
                  aria-label={`Pod 注解 ${i + 1} 值`}
                  value={a.val}
                  onChange={(e) => listSet('podAnnotations', i, { val: e.target.value })}
                  placeholder="注解值"
                  className="font-mono"
                />
                <CdsButton aria-label="移除该 Pod 注解" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('podAnnotations', i)} />
              </div>
            ))}
          </>
        ) : (
          <EmptyHint>无 Pod 模板注解</EmptyHint>
        )}
      </SandboxBlock>

      {/* 控制器级标签与注解 */}
      <SandboxBlock
        title="工作负载级标签与注解 (metadata.labels & annotations)"
        extra={
          <div className="flex items-center gap-2">
            <CdsButton size="sm" variant="tinted" icon={<Plus size="1em" />} onClick={() => listAdd('labels', { key: '', val: '' })}>
              添加控制器标签
            </CdsButton>
            <CdsButton size="sm" variant="tinted" icon={<Plus size="1em" />} onClick={() => listAdd('annotations', { key: '', val: '' })}>
              添加控制器注解
            </CdsButton>
          </div>
        }
      >
        <FieldLabel>工作负载标签 (metadata.labels)</FieldLabel>
        {form.labels.length > 0 ? (
          <>
            <ColsHead cols={['KEY', 'VALUE', '']} grid="1fr 1fr 28px" />
            {form.labels.map((l, i) => (
              <div
                key={i}
                style={{ display: 'grid', gridTemplateColumns: '1fr 1fr 28px', gap: 8, marginBottom: 8, alignItems: 'center' }}
              >
                <Input
                  aria-label={`工作负载标签 ${i + 1} 键`}
                  value={l.key}
                  onChange={(e) => listSet('labels', i, { key: e.target.value })}
                  placeholder="标签键"
                  className="font-mono"
                />
                <Input
                  aria-label={`工作负载标签 ${i + 1} 值`}
                  value={l.val}
                  onChange={(e) => listSet('labels', i, { val: e.target.value })}
                  placeholder="标签值"
                  className="font-mono"
                />
                <CdsButton aria-label="移除该控制器标签" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('labels', i)} />
              </div>
            ))}
          </>
        ) : (
          <EmptyHint>无工作负载标签</EmptyHint>
        )}

        <Separator className="my-3.5" />

        <FieldLabel>工作负载注解 (metadata.annotations)</FieldLabel>
        {form.annotations.length > 0 ? (
          <>
            <ColsHead cols={['ANNOTATION KEY', 'ANNOTATION VALUE', '']} grid="1fr 1.3fr 28px" />
            {form.annotations.map((a, i) => (
              <div
                key={i}
                style={{
                  display: 'grid',
                  gridTemplateColumns: '1fr 1.3fr 28px',
                  gap: 8,
                  marginBottom: 8,
                  alignItems: 'center',
                }}
              >
                <Input
                  aria-label={`工作负载注解 ${i + 1} 键`}
                  value={a.key}
                  onChange={(e) => listSet('annotations', i, { key: e.target.value })}
                  placeholder="注解键"
                  className="font-mono"
                />
                <Input
                  aria-label={`工作负载注解 ${i + 1} 值`}
                  value={a.val}
                  onChange={(e) => listSet('annotations', i, { val: e.target.value })}
                  placeholder="注解值"
                  className="font-mono"
                />
                <CdsButton aria-label="移除该控制器注解" size="icon" variant="ghost" icon={<X size="1em" />} onClick={() => listDel('annotations', i)} />
              </div>
            ))}
          </>
        ) : (
          <EmptyHint>无工作负载注解</EmptyHint>
        )}
      </SandboxBlock>
    </div>
  )
}

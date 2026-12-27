// 工作负载详情「配置」工作台 —— Open Claude UI (CDS 2.0)
// 架构：嵌于 WorkloadDetail 单一主 <Card> (--cds-surface-2) 壳体内，采用
// 「左侧 5 大 K8s 作用域导航 + 右侧结构化配置面板（--cds-surface-1 内凹槽）+ 统一未保存变更栏（含 YAML Diff 预览）」。
import { useEffect, useMemo, useState } from 'react'
import type { ReactNode } from 'react'
import { Crosshair, Diff, Globe, LayoutGrid, RotateCcw, Save, SlidersHorizontal, Tags } from 'lucide-react'
import { useApi } from '../hooks/useApi'
import { getAllNodes, getHpa, getSecrets } from '../api/k8s'
import { CdsButton, WriteOnly } from '../components/ui'
import { SimpleTooltip } from '../components/ui/tooltip'
import { YamlDiffModal } from '../components/YamlDiffModal'
import { validateWorkloadPorts } from '../lib/workloadPorts'
import type { HpaView, NodeDetail, SecretInfo } from '../api/types'
import { BG_SANDBOX, C_BRAND, C_SUCCESS, MONO_FONT, TEXT_MUTED, TEXT_SECONDARY } from './workload-config/constants'
import { ContainersSection } from './workload-config/ContainersSection'
import { ControllerSection, NetworkDnsSection } from './workload-config/ControllerNetworkSections'
import { buildYaml, initForm } from './workload-config/model'
import { MetadataSection, SchedulingSection } from './workload-config/SchedulingMetadataSections'
import type {
  Any,
  ContainerForm,
  ContainerListKey,
  DnsPolicyType,
  Form,
  LifecycleHookRow,
  LifecycleMode,
  ProbeMode,
  ProbeRow,
  SectionKey,
  WorkloadConfigProps,
} from './workload-config/types'

export type {
  ContainerForm,
  DnsPolicyType,
  LifecycleHookRow,
  LifecycleMode,
  ProbeMode,
  ProbeRow,
  WorkloadConfigProps,
}

export function WorkloadConfigTab({
  wl,
  kind,
  cluster,
  busy,
  onApplyYaml,
  onNavigateTab,
  onOpenScale,
}: WorkloadConfigProps) {
  const [form, setForm] = useState<Form>(() => initForm(wl, kind))
  const [activeSection, setActiveSection] = useState<SectionKey>('controller')
  const [activeContainerIdx, setActiveContainerIdx] = useState(0)
  const [diffOpen, setDiffOpen] = useState(false)
  // 端口校验错误：连同出错时的表单快照一起存，表单一改（form 换了引用）错误即不再显示
  const [portErr, setPortErr] = useState<{ message: string; seq: number; form: Form; containerIndex: number } | null>(null)
  const [isNarrow, setIsNarrow] = useState(() =>
    typeof window !== 'undefined' ? window.innerWidth < 960 : false,
  )

  useEffect(() => {
    const onResize = () => setIsNarrow(window.innerWidth < 960)
    window.addEventListener('resize', onResize)
    return () => window.removeEventListener('resize', onResize)
  }, [])

  const namespace = wl?.metadata?.namespace ?? ''
  const wlName = wl?.metadata?.name ?? ''
  const identityKey = `${cluster}/${kind}/${namespace}/${wlName}`

  const initialForm = useMemo(() => initForm(wl, kind), [wl, kind])
  const initialYaml = useMemo(() => buildYaml(wl, kind, initialForm), [wl, kind, initialForm])

  const [prevIdentityKey, setPrevIdentityKey] = useState(identityKey)
  const [baselineWl, setBaselineWl] = useState<Any>(wl)
  const [justSaved, setJustSaved] = useState(false)

  if (prevIdentityKey !== identityKey) {
    setPrevIdentityKey(identityKey)
    setBaselineWl(wl)
    setJustSaved(false)
    setForm(initialForm)
    setActiveContainerIdx(0)
  } else if (wl !== baselineWl) {
    const prevBaseForm = initForm(baselineWl, kind)
    const prevBaseYaml = buildYaml(baselineWl, kind, prevBaseForm)
    const curUserYaml = buildYaml(baselineWl, kind, form)
    const wasDirty = curUserYaml !== prevBaseYaml
    setBaselineWl(wl)
    if (!wasDirty || justSaved) {
      setForm(initialForm)
      if (justSaved) setJustSaved(false)
    }
  }

  const nextYaml = useMemo(() => buildYaml(wl, kind, form), [wl, kind, form])
  const isDirty = nextYaml !== initialYaml

  const safeIdx = Math.min(activeContainerIdx, Math.max(0, form.containers.length - 1))
  const curC = form.containers[safeIdx] ?? form.containers[0]

  const upd = (patch: Partial<Form>) => setForm((f) => ({ ...f, ...patch }))
  const updC = (patch: Partial<ContainerForm>) =>
    setForm((f) => ({
      ...f,
      containers: f.containers.map((c, idx) => (idx === safeIdx ? { ...c, ...patch } : c)),
    }))

  const validateBeforeSubmit = () => {
    const err = validateWorkloadPorts(form.containers, form.hostNetwork)
    if (err) {
      setPortErr((prev) => ({ message: err.message, seq: (prev?.seq ?? 0) + 1, form, containerIndex: err.containerIndex }))
      setActiveSection('containers')
      setActiveContainerIdx(err.containerIndex)
      return false
    }
    return true
  }

  const openDiff = () => {
    if (!validateBeforeSubmit()) return
    setDiffOpen(true)
  }

  const save = async () => {
    if (!validateBeforeSubmit()) return
    const ok = await onApplyYaml(nextYaml)
    if (ok !== false) setJustSaved(true)
  }

  const resetAll = () => {
    setForm(initForm(wl, kind))
    setBaselineWl(wl)
    setJustSaved(false)
  }

  const nodes = useApi(() => getAllNodes(cluster), [cluster], { resetKey: cluster })
  const nodeList = (nodes.data?.items ?? []) as NodeDetail[]

  const secrets = useApi(
    () => getSecrets({ cluster, namespace }, '', 1, 200),
    [cluster, namespace],
    { enabled: Boolean(namespace), resetKey: `${cluster}/${namespace}` },
  )
  const secretItems = useMemo(() => (secrets.data?.items ?? []) as SecretInfo[], [secrets.data])

  const hpa = useApi(
    () => getHpa(wlName, namespace, cluster),
    [wlName, namespace, cluster],
    { enabled: kind === 'deployment' && Boolean(wlName && namespace), resetKey: `${cluster}/${namespace}/${wlName}` },
  )
  const hpaData = hpa.data as HpaView | null

  // Pod 级列表编辑器
  function listSet<K extends keyof Form>(key: K, i: number, patch: Partial<Form[K] extends Array<infer T> ? T : never>) {
    setForm((f) => ({
      ...f,
      ...(key === 'affHard' || key === 'affSoft' ? { affinityTouched: true } : {}),
      ...(key === 'tolerations' ? { tolerationsTouched: true } : {}),
      [key]: (f[key] as Any[]).map((r, j) => (j === i ? { ...r, ...patch } : r)),
    }))
  }
  function listAdd<K extends keyof Form>(key: K, item: Any) {
    setForm((f) => ({
      ...f,
      ...(key === 'affHard' || key === 'affSoft' ? { affinityTouched: true } : {}),
      ...(key === 'tolerations' ? { tolerationsTouched: true } : {}),
      [key]: [...(f[key] as Any[]), item],
    }))
  }
  function listDel<K extends keyof Form>(key: K, i: number) {
    setForm((f) => ({
      ...f,
      ...(key === 'affHard' || key === 'affSoft' ? { affinityTouched: true } : {}),
      ...(key === 'tolerations' ? { tolerationsTouched: true } : {}),
      [key]: (f[key] as Any[]).filter((_, j) => j !== i),
    }))
  }

  // 当前容器级列表编辑器
  function cListSet<K extends ContainerListKey>(key: K, i: number, patch: Any) {
    setForm((f) => ({
      ...f,
      containers: f.containers.map((c, idx) =>
        idx === safeIdx ? { ...c, [key]: (c[key] as Any[]).map((r, j) => (j === i ? { ...r, ...patch } : r)) } : c,
      ),
    }))
  }
  function cListAdd<K extends ContainerListKey>(key: K, item: Any) {
    setForm((f) => ({
      ...f,
      containers: f.containers.map((c, idx) => (idx === safeIdx ? { ...c, [key]: [...(c[key] as Any[]), item] } : c)),
    }))
  }
  function cListDel<K extends ContainerListKey>(key: K, i: number) {
    setForm((f) => ({
      ...f,
      containers: f.containers.map((c, idx) =>
        idx === safeIdx ? { ...c, [key]: (c[key] as Any[]).filter((_, j) => j !== i) } : c,
      ),
    }))
  }

  // 各模块修改状态标记点计算
  const sectionDirty: Record<SectionKey, boolean> = useMemo(() => {
    const cDirty =
      form.replicas !== initialForm.replicas ||
      form.strategyType !== initialForm.strategyType ||
      form.maxSurge !== initialForm.maxSurge ||
      form.maxUnavailable !== initialForm.maxUnavailable ||
      form.partition !== initialForm.partition ||
      form.minReadySeconds !== initialForm.minReadySeconds ||
      form.revisionHistoryLimit !== initialForm.revisionHistoryLimit ||
      form.progressDeadlineSeconds !== initialForm.progressDeadlineSeconds ||
      JSON.stringify(form.vct) !== JSON.stringify(initialForm.vct)

    const nDirty =
      form.hostNetwork !== initialForm.hostNetwork ||
      form.dnsPolicy !== initialForm.dnsPolicy ||
      JSON.stringify(form.dnsNameservers) !== JSON.stringify(initialForm.dnsNameservers) ||
      JSON.stringify(form.dnsSearches) !== JSON.stringify(initialForm.dnsSearches) ||
      JSON.stringify(form.dnsOptions) !== JSON.stringify(initialForm.dnsOptions) ||
      JSON.stringify(form.hostAliases) !== JSON.stringify(initialForm.hostAliases)

    const sDirty =
      form.nodeName !== initialForm.nodeName ||
      form.terminationGracePeriodSeconds !== initialForm.terminationGracePeriodSeconds ||
      JSON.stringify(form.pullSecrets) !== JSON.stringify(initialForm.pullSecrets) ||
      JSON.stringify(form.nodeSelector) !== JSON.stringify(initialForm.nodeSelector) ||
      form.affinityTouched ||
      form.tolerationsTouched

    const cntDirty =
      JSON.stringify(form.containers) !== JSON.stringify(initialForm.containers) ||
      form.volumes.length !== initialForm.volumes.length

    const mDirty =
      JSON.stringify(form.labels) !== JSON.stringify(initialForm.labels) ||
      JSON.stringify(form.annotations) !== JSON.stringify(initialForm.annotations) ||
      JSON.stringify(form.podLabels) !== JSON.stringify(initialForm.podLabels) ||
      JSON.stringify(form.podAnnotations) !== JSON.stringify(initialForm.podAnnotations)

    return {
      controller: cDirty,
      network: nDirty,
      scheduling: sDirty,
      containers: cntDirty,
      metadata: mDirty,
    }
  }, [form, initialForm])

  const anySectionDirty = Object.values(sectionDirty).some(Boolean)
  const canReset = isDirty || anySectionDirty

  const navItems: { key: SectionKey; icon: ReactNode; title: string; subtitle: string }[] = [
    {
      key: 'controller',
      icon: <SlidersHorizontal size="1em" />,
      title: '控制器策略',
      subtitle:
        kind === 'daemonset'
          ? `DaemonSet · ${form.strategyType}`
          : `${form.replicas} 副本 · ${form.strategyType}`,
    },
    {
      key: 'network',
      icon: <Globe size="1em" />,
      title: '网络与 DNS',
      subtitle: `${form.hostNetwork ? 'hostNetwork' : 'Pod 网络'} · ${form.dnsPolicy}`,
    },
    {
      key: 'scheduling',
      icon: <Crosshair size="1em" />,
      title: '调度与运行时',
      subtitle: form.nodeName
        ? `固定 ${form.nodeName}`
        : `选择器 ${form.nodeSelector.length} · 容忍 ${form.tolerations.length}`,
    },
    {
      key: 'containers',
      icon: <LayoutGrid size="1em" />,
      title: '容器配置',
      subtitle: `${form.containers.length} 个容器 · ${form.volumes.length} 个卷`,
    },
    {
      key: 'metadata',
      icon: <Tags size="1em" />,
      title: '标签与注解',
      subtitle: `控制器 ${form.labels.length} · Pod 模板 ${form.podLabels.length}`,
    },
  ]

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      {/* 顶部工作台状态与操作栏 */}
      <div
        className="flex flex-wrap items-center justify-between gap-[12px]"
        style={{
          padding: '10px 14px',
          borderRadius: 8,
          background: isDirty ? 'var(--cds-tint-brand)' : BG_SANDBOX,
          boxShadow: 'var(--cds-sandbox-shadow)',
        }}
      >
        <div className="flex flex-wrap items-center gap-[10px]">
          <span
            style={{
              width: 8,
              height: 8,
              borderRadius: '50%',
              background: isDirty ? C_BRAND : C_SUCCESS,
              flexShrink: 0,
            }}
          />
          <span style={{ fontSize: 13, fontWeight: 600 }}>
            {isDirty ? '存在未保存的配置修改' : '当前配置与集群基线一致'}
          </span>
          <span style={{ fontSize: 12, color: TEXT_MUTED }}>
            {isDirty
              ? '建议先点击「预览 YAML Diff」核对变更行，再应用到集群触发滚动更新'
              : '切换 5 大作用域修改控制器、主机网络/DNS、调度亲和、容器规格与标签'}
          </span>
        </div>
        <WriteOnly>
          <div className="flex items-center gap-2">
            <CdsButton size="sm" variant="secondary" icon={<RotateCcw size="1em" />} disabled={(!canReset || busy) || undefined} onClick={resetAll}>
              重置修改
            </CdsButton>
            <CdsButton size="sm" variant="secondary" icon={<Diff size="1em" />} disabled={!isDirty || undefined} onClick={openDiff}>
              预览 YAML Diff
            </CdsButton>
            {/* 有未保存修改时底部粘性栏的「应用变更」是唯一 primary，这里降为 tinted（同视口单 CTA） */}
            <CdsButton size="sm" variant={isDirty ? 'tinted' : 'primary'} icon={<Save size="1em" />} disabled={(!isDirty || busy) || undefined} loading={busy} onClick={save}>
              保存并应用
            </CdsButton>
          </div>
        </WriteOnly>
      </div>

      {/* 主从工作台：宽屏左侧 216px 5 大 K8s 作用域导航，窄屏 <960px 自动降级为顶部横向胶囊切换 */}
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: isNarrow ? 'minmax(0, 1fr)' : '216px minmax(0, 1fr)',
          gap: isNarrow ? 14 : 20,
          alignItems: 'start',
        }}
      >
        {/* 作用域导航（宽屏左侧粘性导航 / 窄屏顶部横向胶囊） */}
        <div
          role="tablist"
          aria-label="配置作用域导航"
          style={{
            background: BG_SANDBOX,
            borderRadius: 10,
            padding: 6,
            boxShadow: 'var(--cds-sandbox-shadow)',
            display: 'flex',
            flexDirection: isNarrow ? 'row' : 'column',
            flexWrap: isNarrow ? 'wrap' : 'nowrap',
            gap: 4,
            position: isNarrow ? 'static' : 'sticky',
            top: isNarrow ? undefined : 12,
          }}
        >
          {!isNarrow && (
            <div
              style={{
                fontSize: 11,
                fontWeight: 600,
                color: TEXT_MUTED,
                padding: '6px 10px 4px',
                letterSpacing: '0.04em',
              }}
            >
              K8S 配置作用域
            </div>
          )}
          {navItems.map((item) => {
            const active = activeSection === item.key
            const dirty = sectionDirty[item.key]
            return (
              <button
                key={item.key}
                type="button"
                role="tab"
                aria-selected={active}
                onClick={() => setActiveSection(item.key)}
                style={{
                  display: 'flex',
                  alignItems: isNarrow ? 'center' : 'flex-start',
                  gap: isNarrow ? 7 : 10,
                  width: isNarrow ? 'auto' : '100%',
                  flex: isNarrow ? '1 1 auto' : undefined,
                  justifyContent: isNarrow ? 'center' : undefined,
                  textAlign: 'left',
                  padding: isNarrow ? '7px 12px' : '9px 10px',
                  borderRadius: 8,
                  border: 'none',
                  background: active ? 'var(--cds-surface-3)' : 'transparent',
                  boxShadow: active ? 'var(--cds-sandbox-shadow)' : undefined,
                  color: active ? 'var(--cds-text-primary)' : TEXT_SECONDARY,
                  cursor: 'pointer',
                  transition: 'background 140ms var(--cds-ease-swift), color 140ms var(--cds-ease-swift)',
                }}
              >
                <span
                  style={{
                    fontSize: 14,
                    color: active ? C_BRAND : TEXT_MUTED,
                    marginTop: isNarrow ? 0 : 2,
                    flexShrink: 0,
                  }}
                >
                  {item.icon}
                </span>
                <div style={{ flex: isNarrow ? 'none' : 1, minWidth: 0 }}>
                  <div className="flex items-center justify-between gap-1.5">
                    <span style={{ fontSize: 13, fontWeight: active ? 600 : 500, whiteSpace: 'nowrap' }}>{item.title}</span>
                    {dirty && (
                      <SimpleTooltip title="该模块有未保存的修改">
                        <span
                          style={{
                            width: 6,
                            height: 6,
                            borderRadius: '50%',
                            background: C_BRAND,
                            flexShrink: 0,
                          }}
                        />
                      </SimpleTooltip>
                    )}
                  </div>
                  {!isNarrow && (
                    <div
                      className="tabular-nums"
                      style={{
                        fontSize: 11,
                        color: TEXT_MUTED,
                        fontFamily: MONO_FONT,
                        marginTop: 2,
                        whiteSpace: 'nowrap',
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                      }}
                    >
                      {item.subtitle}
                    </div>
                  )}
                </div>
              </button>
            )
          })}
        </div>

        {/* 右侧配置主面板 */}
        <div style={{ minWidth: 0, display: 'flex', flexDirection: 'column', gap: 16 }}>
          {activeSection === 'controller' && (
            <ControllerSection
              form={form}
              kind={kind}
              upd={upd}
              listSet={listSet}
              hpaData={hpaData}
              onNavigateTab={onNavigateTab}
              onOpenScale={onOpenScale}
            />
          )}

          {activeSection === 'network' && (
            <NetworkDnsSection form={form} kind={kind} upd={upd} listSet={listSet} listAdd={listAdd} listDel={listDel} />
          )}

          {activeSection === 'scheduling' && (
            <SchedulingSection
              form={form}
              upd={upd}
              listSet={listSet}
              listAdd={listAdd}
              listDel={listDel}
              nodes={nodeList}
              secrets={secretItems}
            />
          )}

          {activeSection === 'containers' && (
            <ContainersSection
              form={form}
              kind={kind}
              isNarrow={isNarrow}
              curC={curC}
              safeIdx={safeIdx}
              setActiveContainerIdx={setActiveContainerIdx}
              onJumpNetwork={() => setActiveSection('network')}
              updC={updC}
              cListSet={cListSet}
              cListAdd={cListAdd}
              cListDel={cListDel}
              listDel={listDel}
              portError={portErr && portErr.form === form && portErr.containerIndex === safeIdx ? { message: portErr.message, seq: portErr.seq } : null}
            />
          )}

          {activeSection === 'metadata' && (
            <MetadataSection
              form={form}
              listSet={listSet}
              listAdd={listAdd}
              listDel={listDel}
            />
          )}
        </div>
      </div>

      {/* 底部粘性未保存变更栏（当滚动至底部且有修改时提供就地提交入口） */}
      {isDirty && (
        <WriteOnly>
          <div
            className="flex flex-wrap items-center justify-between gap-[12px]"
            style={{
              position: 'sticky',
              bottom: 12,
              zIndex: 10,
              padding: '10px 16px',
              borderRadius: 10,
              background: 'var(--cds-surface-popover)',
              boxShadow: 'var(--cds-shadow-popover)',
            }}
          >
            <div className="flex items-center gap-2">
              <span style={{ width: 8, height: 8, borderRadius: '50%', background: C_BRAND }} />
              <span style={{ fontSize: 13, fontWeight: 600 }}>已修改工作负载配置（尚未提交到集群）</span>
            </div>
            <div className="flex items-center gap-2">
              <CdsButton size="sm" variant="secondary" onClick={resetAll} disabled={busy || undefined}>
                重置修改
              </CdsButton>
              <CdsButton size="sm" variant="secondary" icon={<Diff size="1em" />} onClick={openDiff}>
                预览 YAML Diff
              </CdsButton>
              <CdsButton size="sm" variant="primary" icon={<Save size="1em" />} loading={busy} onClick={save}>
                应用变更
              </CdsButton>
            </div>
          </div>
        </WriteOnly>
      )}

      {/* YAML Diff 预览弹窗 */}
      <YamlDiffModal
        open={diffOpen}
        title={`审查配置变更 Diff · ${wlName}`}
        filename={`${wlName || kind}.yaml`}
        oldYaml={initialYaml}
        newYaml={nextYaml}
        confirmLabel="确认并应用变更"
        confirmLoading={busy}
        onClose={() => setDiffOpen(false)}
        onConfirm={() => {
          setDiffOpen(false)
          save()
        }}
      />
    </div>
  )
}

// 新建 Deployment —— 结构化表单创建（POST /api/k8s/deployment/create，对应后端 service.DeployCreate）。
// 后端语义（service/deployment.go CreateDeployment，表单文案据此写实）：
// · label 同一份写入 Deployment/Pod 标签与 spec.selector.matchLabels；
// · cpu/memory 为 K8s quantity 字符串，同一值同时写入 resources.requests 与 limits（非法值后端 MustParse 会 panic，前端必须校验）；
// · 健康检查开启时生成 readiness + liveness 两个 HTTP 探针，探测端口 = 容器端口。
// 表单：react-hook-form + zod（校验规则见 lib/createDeploymentSchema.ts），错误显示在字段下方并经 aria-describedby 关联。
import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactElement } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import type { FieldPath } from 'react-hook-form'
import { Code, Plus, Trash2 } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { createDeployment, getNamespaces } from '../api/k8s'
import { Card, CardTitle, CdsButton, Mono, PageHeader } from '../components/ui'
import { WizardExpandable } from '../components/motion/WizardExpandable'
import { Alert } from '../components/ui/alert'
import { Breadcrumb } from '../components/ui/breadcrumb'
import { Combobox } from '../components/ui/combobox'
import { FieldError } from '../components/ui/field'
import { Form, FormField, useZodForm, type FormFieldProps } from '../components/ui/form'
import { Input } from '../components/ui/input'
import { NumberInput } from '../components/ui/number-input'
import { Select } from '../components/ui/select'
import { Switch } from '../components/ui/switch'
import { SimpleTooltip } from '../components/ui/tooltip'
import { Text } from '../components/ui/typography'
import { useMessage } from '../components/ui/use-message'
import { createDeploymentSchema, type CreateDeploymentValues } from '../lib/createDeploymentSchema'
import { parseValidPortNumber } from '../lib/workloadPorts'

type FieldName = FieldPath<CreateDeploymentValues>
// FormField 的 T 无法由 props 推断；固定成本页的表单类型，让 field.value / name 带类型
const DeploymentField = FormField as <N extends FieldName>(props: FormFieldProps<CreateDeploymentValues, N>) => ReactElement

const RESOURCE_PRESETS = [
  { label: '0.5C / 1Gi', cpu: '500m', memory: '1Gi' },
  { label: '1C / 2Gi', cpu: '1000m', memory: '2Gi' },
  { label: '2C / 4Gi', cpu: '2000m', memory: '4Gi' },
  { label: '4C / 8Gi', cpu: '4000m', memory: '8Gi' },
]

const DNS_POLICY_OPTIONS = [
  { value: 'ClusterFirst', label: 'ClusterFirst · 优先使用集群 CoreDNS（非 hostNetwork 默认）' },
  { value: 'ClusterFirstWithHostNet', label: 'ClusterFirstWithHostNet · 开启主机网络时仍走集群 CoreDNS（推荐）' },
  { value: 'Default', label: 'Default · 继承宿主机节点 /etc/resolv.conf' },
  { value: 'None', label: 'None · 忽略默认 DNS（创建后可在配置页补充 dnsConfig）' },
]

export function CreateDeployment() {
  const { cluster, namespace } = useApp()
  const navigate = useNavigate()
  const message = useMessage()
  const labelsErrorId = useId()
  const formRef = useRef<HTMLDivElement>(null)

  const [appTouched, setAppTouched] = useState(false)
  const [busy, setBusy] = useState(false)

  const form = useZodForm(createDeploymentSchema, {
    // 与迁移前一致：只在点「创建」时校验，离开字段不报错；提交后由 reValidateMode: 'onChange' 随输入重校验
    mode: 'onSubmit',
    defaultValues: {
      name: '',
      ns: namespace,
      replicas: '1',
      image: '',
      containerPort: '',
      cpu: '',
      memory: '',
      hostNetwork: false,
      hostPort: false,
      dnsPolicy: 'ClusterFirst',
      hc: false,
      hcPath: '/healthz',
      labels: [{ k: 'app', v: '' }],
    },
    // 首个错误字段的聚焦由下方 effect 统一处理（NumberInput / Combobox / Select 没有 ref 出口，RHF 的默认聚焦会跳过它们）
    shouldFocusError: false,
  })
  const { name, replicas, containerPort, cpu, memory, hostNetwork, hostPort, dnsPolicy, hc, labels } = form.watch()
  const { isSubmitted, submitCount } = form.formState
  // labels 整体的错误：整表提交时 RHF 放在 errors.labels.root（labels.N.* 已挂载，视为字段数组），单独 trigger('labels') 时放在 errors.labels 本身
  const labelsError = form.formState.errors.labels?.root?.message ?? form.formState.errors.labels?.message

  // 已提交过一次后，联动修改字段要即时重新校验，才能清掉旧错误
  const setField = (field: FieldName, value: string | boolean) =>
    form.setValue(field, value as never, { shouldDirty: true, shouldValidate: isSubmitted })

  const nsList = useApi(() => getNamespaces(cluster), [cluster], {
    resetKey: cluster,
  })
  const nsNames = (nsList.data?.items ?? [])
    .map((n) => n.metadata?.name ?? '')
    .filter(Boolean)
  const nsOptions = nsNames.map((v) => ({ value: v, label: v }))

  // 顶栏命名空间晚到/切换或仅授权特定命名空间时，无 'default' 则回落至首个已授权命名空间
  const fallbackNs = nsNames.includes('default') ? 'default' : (nsNames[0] ?? '')
  const defaultNs = namespace || fallbackNs
  const prevDefaultNs = useRef(defaultNs)
  // layout effect：在绘制前同步，用户看不到命名空间为空的中间帧（与 CreateService 一致）
  const nsKey = nsNames.join('\n')
  useLayoutEffect(() => {
    if (prevDefaultNs.current === defaultNs) return
    prevDefaultNs.current = defaultNs
    const cur = form.getValues('ns')
    if (!cur || (nsNames.length > 0 && !nsNames.includes(cur))) {
      form.setValue('ns', defaultNs, { shouldDirty: true })
    }
    // nsNames 每次渲染都是新数组，用 nsKey（内容）当依赖
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [defaultNs, nsKey, form])

  // 标签的三条规则落在 labels 整体上；提交过一次后，任何一行改动都要重新校验整体（单行 setValue 只会刷新该行自己的错误）
  const labelsKey = JSON.stringify(labels)
  useEffect(() => {
    if (isSubmitted) void form.trigger('labels')
  }, [labelsKey, isSubmitted, form])

  // 提交校验失败：聚焦第一个出错的控件（aria-invalid 由 FormField 注入）
  useEffect(() => {
    if (submitCount > 0) formRef.current?.querySelector<HTMLElement>(':is(input, button, textarea)[aria-invalid="true"]')?.focus()
  }, [submitCount])

  // 名称联动：app 标签值未被手动改过时跟随名称
  function onNameChange(v: string) {
    if (appTouched) return
    form.getValues('labels').forEach((r, i) => {
      if (r.k === 'app') setField(`labels.${i}.v`, v)
    })
  }

  function onToggleHostNetwork(checked: boolean) {
    setField('hostNetwork', checked)
    if (!checked) {
      setField('hostPort', false)
    }
    if (checked && dnsPolicy === 'ClusterFirst') {
      setField('dnsPolicy', 'ClusterFirstWithHostNet')
    } else if (!checked && dnsPolicy === 'ClusterFirstWithHostNet') {
      setField('dnsPolicy', 'ClusterFirst')
    }
  }

  async function onSubmit(v: CreateDeploymentValues) {
    // 守卫：请求在途、以及创建成功后等待跳转的 800ms 内都不再提交（回车是新增的提交入口）；失败才放开
    if (busy) return
    setBusy(true)
    try {
      const label: Record<string, string> = {}
      for (const l of v.labels) if (l.k.trim()) label[l.k.trim()] = l.v.trim()
      await createDeployment(
        {
          name: v.name.trim(),
          namespace: v.ns,
          replicas: Number(v.replicas),
          image: v.image.trim(),
          label,
          cpu: v.cpu.trim(),
          memory: v.memory.trim(),
          container_port: Number(v.containerPort),
          health_check: v.hc,
          health_path: v.hc ? v.hcPath.trim() : '',
          host_network: v.hostNetwork,
          host_port: v.hostNetwork && v.hostPort && parseValidPortNumber(v.containerPort) != null,
          dns_policy: v.dnsPolicy,
        },
        cluster,
      )
      message.success(`Deployment「${v.name.trim()}」创建成功`)
      setTimeout(() => navigate('/workloads/deployments'), 800)
    } catch (e) {
      setBusy(false)
      message.error((e as Error).message)
    }
  }

  const presetActive = (p: (typeof RESOURCE_PRESETS)[number]) => cpu.trim() === p.cpu && memory.trim() === p.memory
  const anyPresetActive = RESOURCE_PRESETS.some(presetActive)
  const isCustom = Boolean(cpu.trim() || memory.trim()) && !anyPresetActive
  const validContainerPort = parseValidPortNumber(containerPort)
  const hostPortSwitchDisabled = !hostNetwork || (!hostPort && validContainerPort == null)
  const hostPortTooltip = !hostNetwork
    ? '需先开启主机网络 (hostNetwork)'
    : !hostPort && validContainerPort == null
      ? '请先在上方填写有效的容器端口 (1-65535)'
      : '开启后按 Kubernetes 规范同步写入 hostPort = 容器端口'

  return (
    <div className="cds-page-enter" ref={formRef}>
      {/* 面包屑返回 */}
      <Breadcrumb
        className="mb-3.5"
        items={[
          {
            label: '工作负载列表',
            render: (label) => (
              <Link to="/workloads/deployments" className="cds-link">
                {label}
              </Link>
            ),
          },
          { label: '新建 Deployment' },
        ]}
      />

      <PageHeader
        title="新建 Deployment"
        right={
          <CdsButton icon={<Code className="size-[1em]" />} onClick={() => navigate('/resources/create?kind=deployment')}>
            切换至 YAML 创建
          </CdsButton>
        }
      />

      <div className="mb-3.5">
        <WizardExpandable
          compact
          allowFreeJump
          defaultStep={0}
          steps={[
            { id: 'basic', title: '基本与配额' },
            { id: 'container', title: '容器与网络' },
            { id: 'labels', title: '标签与提交' },
          ]}
        />
      </div>

      <Form form={form} onSubmit={onSubmit}>
        <Card>
          <CardTitle
            extra={
              <div className="flex flex-wrap items-center gap-1.5">
                <Text size="footnote" type="tertiary">快捷配额规格：</Text>
                {RESOURCE_PRESETS.map((p) => (
                  <CdsButton
                    key={p.label}
                    size="sm"
                    variant={presetActive(p) ? 'primary' : 'secondary'}
                    onClick={() => {
                      setField('cpu', p.cpu)
                      setField('memory', p.memory)
                    }}
                  >
                    <Mono style={{ fontSize: 'var(--cds-font-size-caption)' }}>{p.label}</Mono>
                  </CdsButton>
                ))}
                <CdsButton
                  size="sm"
                  variant={isCustom ? 'primary' : 'secondary'}
                  onClick={() => {
                    if (anyPresetActive) {
                      setField('cpu', '')
                      setField('memory', '')
                    }
                  }}
                >
                  <span>自定义配额</span>
                </CdsButton>
              </div>
            }
          >
            基本信息与资源配额
          </CardTitle>
          <div className="mb-3.5 flex flex-wrap items-start gap-3.5">
            <DeploymentField
              name="name"
              label="名称"
              required
              className="w-auto flex-[1_1_220px]"
              render={({ field, controlProps }) => (
                <Input
                  {...controlProps}
                  name={field.name}
                  value={field.value as string}
                  onValueChange={(v) => {
                    field.onChange(v)
                    onNameChange(v)
                  }}
                  onBlur={field.onBlur}
                  placeholder="如 my-app"
                />
              )}
            />
            <DeploymentField
              name="ns"
              label="命名空间"
              required
              className="w-auto min-w-[220px]"
              render={({ field, controlProps }) => (
                <Combobox
                  {...controlProps}
                  options={nsOptions}
                  value={(field.value as string) || null}
                  onValueChange={(v) => field.onChange(v == null ? '' : String(v))}
                  placeholder="选择命名空间"
                />
              )}
            />
            <DeploymentField
              name="replicas"
              label="副本数"
              required
              className="w-[130px] flex-none"
              render={({ field, controlProps }) => (
                <NumberInput
                  {...controlProps}
                  className="tabular-nums"
                  min={1}
                  value={field.value === '' ? null : Number(field.value)}
                  onChange={(v) => field.onChange(v == null ? '' : String(v))}
                  onBlur={field.onBlur}
                />
              )}
            />
          </div>
          <div className="flex flex-wrap items-start gap-3.5">
            <DeploymentField
              name="image"
              label="镜像"
              required
              className="w-auto flex-[1_1_260px]"
              render={({ field, controlProps }) => (
                <Input
                  {...controlProps}
                  name={field.name}
                  value={field.value as string}
                  onValueChange={field.onChange}
                  onBlur={field.onBlur}
                  placeholder="完整镜像地址，如 registry.example.com/app/nginx:1.25"
                />
              )}
            />
            <DeploymentField
              name="containerPort"
              label="容器端口"
              required
              className="w-[140px] flex-none"
              render={({ field, controlProps }) => (
                <NumberInput
                  {...controlProps}
                  className="tabular-nums"
                  min={1}
                  max={65535}
                  placeholder="如 8080"
                  value={field.value === '' ? null : Number(field.value)}
                  onChange={(v) => field.onChange(v == null ? '' : String(v))}
                  onBlur={field.onBlur}
                />
              )}
            />
            <DeploymentField
              name="cpu"
              label="CPU（requests = limits）"
              required
              className="w-48 flex-none"
              render={({ field, controlProps }) => (
                <Input
                  {...controlProps}
                  name={field.name}
                  value={field.value as string}
                  onValueChange={field.onChange}
                  onBlur={field.onBlur}
                  placeholder="如 500m"
                />
              )}
            />
            <DeploymentField
              name="memory"
              label="内存（requests = limits）"
              required
              className="w-48 flex-none"
              render={({ field, controlProps }) => (
                <Input
                  {...controlProps}
                  name={field.name}
                  value={field.value as string}
                  onValueChange={field.onChange}
                  onBlur={field.onBlur}
                  placeholder="如 512Mi"
                />
              )}
            />
          </div>
          <Alert
            className="mt-3.5"
            tone="info"
            showIcon
            title="CPU / 内存为 K8s quantity 字符串（CPU 支持 m 毫核单位，内存支持 Ki/Mi/Gi 单位），后端将同一值同时写入容器的 resources.requests 与 resources.limits。"
          />
        </Card>

        <Card>
          <CardTitle>网络与 DNS 策略</CardTitle>
          <div className="flex flex-wrap items-end gap-[18px]">
            <DeploymentField
              name="hostNetwork"
              label="主机网络 (hostNetwork)"
              className="w-auto"
              render={({ field, controlProps }) => (
                <div className="flex h-[var(--cds-h-control)] items-center gap-2.5">
                  <Switch {...controlProps} checked={field.value as boolean} onCheckedChange={onToggleHostNetwork} />
                  <Text size="body" strong type={hostNetwork ? 'default' : 'secondary'}>
                    {hostNetwork ? '已开启（共享宿主机网络栈）' : '已关闭（独立 Pod 网络）'}
                  </Text>
                </div>
              )}
            />
            <DeploymentField
              name="hostPort"
              label="宿主机端口 (hostPort)"
              className="w-auto"
              render={({ field, controlProps }) => (
                <div className="flex h-[var(--cds-h-control)] items-center gap-2.5">
                  <SimpleTooltip title={hostPortTooltip}>
                    <span className="inline-flex items-center">
                      <Switch
                        {...controlProps}
                        checked={hostNetwork && (field.value as boolean)}
                        disabled={hostPortSwitchDisabled || undefined}
                        onCheckedChange={field.onChange}
                      />
                    </span>
                  </SimpleTooltip>
                  <Text size="body" strong type={hostNetwork && hostPort ? 'default' : 'secondary'}>
                    {!hostNetwork ? (
                      '需先开启主机网络'
                    ) : hostPort ? (
                      validContainerPort != null ? (
                        <>
                          已开启（同步声明 <Mono>= {validContainerPort}/TCP</Mono>）
                        </>
                      ) : (
                        '已开启（待填写有效容器端口）'
                      )
                    ) : validContainerPort == null ? (
                      '请先填写有效容器端口'
                    ) : (
                      '已关闭'
                    )}
                  </Text>
                </div>
              )}
            />
            <DeploymentField
              name="dnsPolicy"
              label="DNS 策略 (dnsPolicy)"
              className="w-auto flex-[1_1_320px]"
              render={({ field, controlProps }) => (
                <Select
                  {...controlProps}
                  options={DNS_POLICY_OPTIONS}
                  value={field.value as string}
                  onValueChange={(v) => field.onChange(v ?? 'ClusterFirst')}
                />
              )}
            />
          </div>
          {hostNetwork && Number(replicas) > 1 && (
            <Alert
              className="mt-3.5"
              tone="warning"
              showIcon
              title={
                hostPort
                  ? '多副本 + hostPort 调度约束提醒：开启宿主机端口且副本数 > 1 时，kube-scheduler 禁止多个副本调度到同一节点，若集群可用节点数少于副本数，多余 Pod 将保持 Pending。'
                  : '多副本 + hostNetwork 端口冲突提醒：开启主机网络且副本数 > 1 时，若多个 Pod 调度到同一台节点，监听相同宿主机端口会导致端口绑定冲突（建议创建后配置 Pod 反亲和或限制单节点单副本）。'
              }
            />
          )}
          {hostNetwork && dnsPolicy === 'ClusterFirst' && (
            <Alert
              className="mt-2.5"
              tone="warning"
              showIcon
              title="K8s 原生行为告警：开启 hostNetwork 时若保持 ClusterFirst，kubelet 将回退为宿主机的 /etc/resolv.conf，导致容器内无法解析集群内部 Service 域名！强烈建议切换为 ClusterFirstWithHostNet。"
              action={
                <CdsButton size="sm" variant="primary" onClick={() => setField('dnsPolicy', 'ClusterFirstWithHostNet')}>
                  切换为 ClusterFirstWithHostNet
                </CdsButton>
              }
            />
          )}
        </Card>

        <Card>
          <CardTitle>健康检查</CardTitle>
          <div className="flex flex-wrap items-center gap-[18px]">
            <DeploymentField
              name="hc"
              label="探针开关"
              className="w-auto"
              render={({ field, controlProps }) => (
                <div className="flex h-[var(--cds-h-control)] items-center gap-2.5">
                  <Switch {...controlProps} checked={field.value as boolean} onCheckedChange={field.onChange} />
                  <Text size="body" strong type={hc ? 'default' : 'secondary'}>{hc ? '已开启' : '已关闭'}</Text>
                </div>
              )}
            />
            {hc && (
              <DeploymentField
                name="hcPath"
                label="检查路径"
                required
                className="w-auto flex-[0_1_320px]"
                render={({ field, controlProps }) => (
                  <Input
                    {...controlProps}
                    name={field.name}
                    value={field.value as string}
                    onValueChange={field.onChange}
                    onBlur={field.onBlur}
                    placeholder="/healthz"
                  />
                )}
              />
            )}
          </div>
          {hc && (
            <Alert
              className="mt-3.5"
              tone="info"
              showIcon
              title="开启后将同时生成 readiness 与 liveness 两个 HTTP 探针：GET「检查路径」，目标端口为上方「容器端口」；readiness 初始延迟 5s、liveness 初始延迟 15s，超时均为 15s、间隔 5s。"
            />
          )}
        </Card>

        <Card>
          <CardTitle
            extra={
              <CdsButton
                size="sm"
                icon={<Plus className="size-[1em]" />}
                onClick={() => form.setValue('labels', [...labels, { k: '', v: '' }], { shouldDirty: true })}
              >
                添加标签
              </CdsButton>
            }
          >
            标签（Labels）
          </CardTitle>
          <Alert
            className="mb-3.5"
            tone="info"
            showIcon
            title={`标签将同时作为 selector 与 Pod 标签：后端将同一份 label 写入 spec.selector.matchLabels 与 Pod 模板标签，Service 可据此选中这些 Pod。已预填 app=${name.trim() || '<名称>'}，可按需修改。`}
          />
          {labels.map((l, i) => {
            // 标签的三条规则都落在 labels 整体上：有错误时，所有键值输入都标 aria-invalid 并指向同一条错误文字
            const labelAria = { 'aria-invalid': labelsError ? (true as const) : undefined, 'aria-describedby': labelsError ? labelsErrorId : undefined }
            return (
              <div key={i} className="mb-2.5 flex items-center gap-2.5">
                <DeploymentField
                  name={`labels.${i}.k`}
                  render={({ field, id }) => (
                    <Input
                      {...labelAria}
                      id={id}
                      name={field.name}
                      aria-label={`标签键 ${i + 1}`}
                      value={field.value as string}
                      onValueChange={field.onChange}
                      onBlur={field.onBlur}
                      status={labelsError ? 'error' : undefined}
                      placeholder="键，如 app"
                    />
                  )}
                />
                <Text className="flex-none" type="secondary" size="body">=</Text>
                <DeploymentField
                  name={`labels.${i}.v`}
                  render={({ field, id }) => (
                    <Input
                      {...labelAria}
                      id={id}
                      name={field.name}
                      aria-label={`标签值 ${i + 1}`}
                      value={field.value as string}
                      onValueChange={(v) => {
                        if (l.k === 'app') setAppTouched(true)
                        field.onChange(v)
                      }}
                      onBlur={field.onBlur}
                      status={labelsError ? 'error' : undefined}
                      placeholder="值，如 my-app"
                    />
                  )}
                />
                <CdsButton
                  aria-label={`删除第 ${i + 1} 行标签`}
                  className="flex-none"
                  icon={<Trash2 className="size-[1em]" />}
                  onClick={() =>
                    form.setValue(
                      'labels',
                      labels.filter((_, j) => j !== i),
                      { shouldDirty: true },
                    )
                  }
                  disabled={labels.length <= 1 || undefined}
                />
              </div>
            )
          })}
          <FieldError id={labelsErrorId}>{labelsError}</FieldError>
        </Card>

        <div className="flex justify-end gap-2.5">
          <CdsButton onClick={() => navigate('/workloads/deployments')} disabled={busy || undefined}>
            取消
          </CdsButton>
          <CdsButton variant="primary" type="submit" loading={busy}>
            {busy ? '创建中…' : '创建 Deployment'}
          </CdsButton>
        </div>
      </Form>
    </div>
  )
}

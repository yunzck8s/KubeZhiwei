// 新建 Service —— 结构化表单创建（POST /api/k8s/service/create，对应后端 service.ServiceCreate）。
// 后端语义（service/service.go CreateService，表单文案据此写实）：
// · label 同一份写入 Service 标签与 spec.selector —— selector 需匹配工作负载的 Pod 标签才有端点；
// · node_port 仅在 type=NodePort 且非 0 时生效，0/留空由集群自动分配（默认范围 30000-32767）；
// · port 为集群内访问端口，container_port 映射为 targetPort（指向容器端口）。
import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { ChevronLeft, Code, Plus, Trash2 } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { createService, getNamespaces } from '../api/k8s'
import { Card, CardTitle, CdsButton, PageHeader } from '../components/ui'
import { Alert } from '../components/ui/alert'
import { Combobox } from '../components/ui/combobox'
import { Form, FormField, useZodForm } from '../components/ui/form'
import { Input } from '../components/ui/input'
import { NumberInput } from '../components/ui/number-input'
import { Select } from '../components/ui/select'
import { useMessage } from '../components/ui/use-message'
import { FieldError } from '../components/ui/field'
import { createServiceSchema, type CreateServiceValues } from '../lib/createServiceModel'

const TYPE_OPTIONS = [
  { v: 'ClusterIP', label: 'ClusterIP（集群内访问）' },
  { v: 'NodePort', label: 'NodePort（节点端口暴露）' },
]

export function CreateService() {
  const { cluster, namespace } = useApp()
  const navigate = useNavigate()
  const message = useMessage()

  const labelsErrorId = useId()
  const formRef = useRef<HTMLDivElement>(null)
  const [appTouched, setAppTouched] = useState(false)
  const [busy, setBusy] = useState(false)

  // mode: 'onSubmit' —— 与迁移前一致：只在点「创建」时校验，提交后再随输入重新校验
  const form = useZodForm(createServiceSchema, {
    mode: 'onSubmit',
    // 首个错误字段的聚焦由下方 effect 统一处理（NumberInput / Combobox / Select 没有 ref 出口，RHF 的默认聚焦会跳过它们）
    shouldFocusError: false,
    defaultValues: {
      name: '',
      namespace,
      type: 'ClusterIP',
      port: null,
      containerPort: null,
      nodePort: null,
      labels: [{ k: 'app', v: '' }],
    },
  })
  const svcType = form.watch('type')
  const name = form.watch('name')

  const nsList = useApi(() => getNamespaces(cluster), [cluster], {
    resetKey: cluster,
  })
  const nsOptions = (nsList.data?.items ?? [])
    .map((n) => n.metadata?.name ?? '')
    .filter(Boolean)

  // 顶栏命名空间晚到/切换或仅授权特定命名空间时，无 'default' 则回落至首个已授权命名空间
  const fallbackNs = nsOptions.includes('default') ? 'default' : (nsOptions[0] ?? '')
  const defaultNs = namespace || fallbackNs
  // 迁移前在渲染期 setState；RHF 的 setValue 会通知其它订阅组件，渲染期调用会触发 React 警告，故改在绘制前的 layout effect 里同步（用户看不到中间帧）
  const prevDefaultNs = useRef(defaultNs)
  useLayoutEffect(() => {
    if (prevDefaultNs.current === defaultNs) return
    prevDefaultNs.current = defaultNs
    const cur = form.getValues('namespace')
    if (!cur || (nsOptions.length > 0 && !nsOptions.includes(cur))) {
      form.setValue('namespace', defaultNs)
    }
  }, [defaultNs, nsOptions, form])

  // 校验失败：只在字段内红字提示，并聚焦第一个出错的控件（aria-invalid 由 FormField 注入）；toast 只留给接口失败（DESIGN §3「表单与校验」）
  const { submitCount, isSubmitted } = form.formState
  useEffect(() => {
    if (submitCount > 0) formRef.current?.querySelector<HTMLElement>(':is(input, button, textarea)[aria-invalid="true"]')?.focus()
  }, [submitCount])
  // labels 整体的错误：整表提交时 RHF 放在 errors.labels（schema 的 path 是 ['labels']），数组字段的整体错误也可能在 .root
  const labelsError = form.formState.errors.labels?.root?.message ?? form.formState.errors.labels?.message
  const labels = form.watch('labels')
  // 已提交过一次后，每次改动都重新校验 labels，才能清掉旧错误
  const setLabels = (next: CreateServiceValues['labels']) => form.setValue('labels', next, { shouldDirty: true, shouldValidate: isSubmitted })

  // 名称联动：app 标签值未被手动改过时跟随名称（工作负载常用 app=<名称>，便于直接选中）
  function onNameChange(v: string, setName: (v: string) => void) {
    setName(v)
    if (!appTouched) {
      form.setValue(
        'labels',
        form.getValues('labels').map((r) => (r.k === 'app' ? { ...r, v } : r)),
      )
    }
  }

  async function onSubmit(values: CreateServiceValues) {
    if (busy) return
    setBusy(true)
    try {
      const label: Record<string, string> = {}
      for (const l of values.labels) if (l.k.trim()) label[l.k.trim()] = l.v.trim()
      await createService(
        {
          name: values.name.trim(),
          namespace: values.namespace,
          type: values.type,
          port: Number(values.port),
          container_port: Number(values.containerPort),
          node_port: values.type === 'NodePort' && values.nodePort !== null ? Number(values.nodePort) : 0,
          label,
        },
        cluster,
      )
      message.success(`Service「${values.name.trim()}」创建成功`)
      setTimeout(() => navigate('/services/services'), 800)
    } catch (e) {
      // 成功后不放开 busy：等待跳转的 800ms 内回车不能再次提交；失败才放开
      setBusy(false)
      message.error((e as Error).message)
    }
  }

  return (
    <div className="cds-page-enter" ref={formRef}>
      {/* 面包屑返回：.cds-link 未分层，压得过 antd 注入的 a 规则；颜色经 --cds-link-color 传入 */}
      <Link to="/services/services" className="cds-link mb-[14px] inline-flex items-center gap-1.5 text-body [--cds-link-color:var(--cds-interact-text)] [--cds-link-hover-color:var(--cds-interact-hover)]">
        <ChevronLeft className="size-3.5" /> 服务列表
      </Link>

      <PageHeader
        title="新建 Service"
        right={
          <CdsButton icon={<Code className="size-3.5" />} onClick={() => navigate('/resources/create?kind=service')}>
            切换至 YAML 创建
          </CdsButton>
        }
      />

      <Form form={form} onSubmit={onSubmit} className="gap-0">
        <Card style={{ marginBottom: 16 }}>
          <CardTitle>基本信息</CardTitle>
          <div className="flex flex-wrap items-start gap-[14px]">
            <FormField
              name="name"
              label="名称"
              required
              className="mb-[14px] min-w-[220px] flex-[1_1_220px] basis-[220px] w-auto"
              render={({ field, controlProps }) => (
                <Input
                  {...controlProps}
                  name={field.name}
                  ref={field.ref}
                  value={field.value}
                  onChange={(e) => onNameChange(e.target.value, field.onChange)}
                  onBlur={field.onBlur}
                  placeholder="如 my-app"
                />
              )}
            />
            <FormField
              name="namespace"
              label="命名空间"
              required
              className="mb-[14px] w-[220px] shrink-0"
              render={({ field, controlProps }) => (
                <Combobox
                  {...controlProps}
                  options={nsOptions.map((v) => ({ value: v, label: v }))}
                  value={field.value || null}
                  onValueChange={(v) => field.onChange(v == null ? '' : String(v))}
                  placeholder="选择命名空间"
                />
              )}
            />
            <FormField
              name="type"
              label="类型"
              required
              className="mb-[14px] w-[230px] shrink-0"
              render={({ field, controlProps }) => (
                <Select
                  {...controlProps}
                  options={TYPE_OPTIONS.map((o) => ({ value: o.v, label: o.label }))}
                  value={field.value}
                  onValueChange={(v) => field.onChange(v ?? 'ClusterIP')}
                />
              )}
            />
          </div>
          <div className="flex flex-wrap items-start gap-[14px]">
            <FormField
              name="port"
              label="服务端口 port"
              required
              className="w-auto"
              render={({ field, controlProps }) => (
                <NumberInput
                  {...controlProps}
                  name={field.name}
                  min={1}
                  max={65535}
                  value={field.value}
                  onChange={field.onChange}
                  onBlur={field.onBlur}
                  placeholder="如 80"
                  className="w-[140px]"
                />
              )}
            />
            <FormField
              name="containerPort"
              label="容器端口 container_port"
              required
              className="w-auto"
              render={({ field, controlProps }) => (
                <NumberInput
                  {...controlProps}
                  name={field.name}
                  min={1}
                  max={65535}
                  value={field.value}
                  onChange={field.onChange}
                  onBlur={field.onBlur}
                  placeholder="如 8080"
                  className="w-[170px]"
                />
              )}
            />
            {svcType === 'NodePort' && (
              <FormField
                name="nodePort"
                label="NodePort（留空自动分配）"
                className="w-auto"
                render={({ field, controlProps }) => (
                  <NumberInput
                    {...controlProps}
                    name={field.name}
                    min={30000}
                    max={32767}
                    value={field.value}
                    onChange={field.onChange}
                    onBlur={field.onBlur}
                    placeholder="30000-32767"
                    className="w-[160px]"
                  />
                )}
              />
            )}
          </div>
          <Alert
            tone="info"
            showIcon
            className="mt-[14px]"
            title={
              svcType === 'NodePort'
                ? '服务端口为集群内访问端口，容器端口为流量转发到的 targetPort；NodePort 留空（0）由集群自动分配，手动指定需在 30000-32767 范围内。'
                : '服务端口为集群内访问端口，容器端口为流量转发到的 targetPort（后端映射为 http 端口名的 TCP 端口）。'
            }
          />
        </Card>

        {/* labels 的三条规则落在整体上：错误文案放在卡片里（与 CreateDeployment 一致），所有键值输入标 aria-invalid 并指向同一条错误 */}
        <Card className="mb-4">
          <CardTitle
            extra={
              <CdsButton size="sm" icon={<Plus className="size-3.5" />} onClick={() => setLabels([...labels, { k: '', v: '' }])}>
                添加标签
              </CdsButton>
            }
          >
            标签（Labels / Selector）
          </CardTitle>
          <Alert
            tone="info"
            showIcon
            className="mb-[14px]"
            title={`标签将同时写入 Service 的 selector，用于选中后端 Pod —— 需与工作负载的 Pod 标签完全一致，否则 Service 没有可用端点。已预填 app=${name.trim() || '<名称>'}，请按目标工作负载的实际 Pod 标签调整。`}
          />
          {labels.map((l, i) => {
            const setRow = (patch: Partial<{ k: string; v: string }>) => {
              if (patch.v !== undefined && l.k === 'app') setAppTouched(true)
              setLabels(labels.map((r, j) => (j === i ? { ...r, ...patch } : r)))
            }
            const labelAria = { 'aria-invalid': labelsError ? (true as const) : undefined, 'aria-describedby': labelsError ? labelsErrorId : undefined }
            return (
              <div key={i} className="mb-2.5 flex items-center gap-2.5">
                <Input
                  {...labelAria}
                  aria-label={`标签键 ${i + 1}`}
                  status={labelsError ? 'error' : undefined}
                  value={l.k}
                  onChange={(e) => setRow({ k: e.target.value })}
                  placeholder="键，如 app"
                  className="min-w-0 flex-1"
                />
                <span className="shrink-0 font-semibold text-[var(--cds-text-tertiary)]">=</span>
                <Input
                  {...labelAria}
                  aria-label={`标签值 ${i + 1}`}
                  status={labelsError ? 'error' : undefined}
                  value={l.v}
                  onChange={(e) => setRow({ v: e.target.value })}
                  placeholder="值，如 my-app"
                  className="min-w-0 flex-1"
                />
                <CdsButton
                  aria-label={`删除第 ${i + 1} 行标签`}
                  size="icon"
                  icon={<Trash2 className="size-3.5" />}
                  onClick={() => setLabels(labels.filter((_, j) => j !== i))}
                  disabled={labels.length <= 1 || undefined}
                />
              </div>
            )
          })}
          <FieldError id={labelsErrorId}>{labelsError}</FieldError>
        </Card>

        <div className="flex justify-end gap-2.5">
          <CdsButton onClick={() => navigate('/services/services')} disabled={busy || undefined}>
            取消
          </CdsButton>
          <CdsButton type="submit" variant="primary" loading={busy}>
            {busy ? '创建中…' : '创建 Service'}
          </CdsButton>
        </div>
      </Form>
    </div>
  )
}

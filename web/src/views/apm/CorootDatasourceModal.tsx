import { useMemo, useState } from 'react'
import { CircleCheck, CircleX, Plug } from 'lucide-react'
import { testApmSettings, upsertApmSettings } from '../../api/coroot'
import type { ApmStatusResponse, UpsertApmDatasourcePayload } from '../../api/coroot'
import { CdsButton, ConfirmationDialog, SegmentedControl } from '../../components/ui'
import { Checkbox } from '../../components/ui/checkbox'
import { Field, FieldDescription, FieldError, FieldLabel } from '../../components/ui/field'
import { Input, PasswordInput } from '../../components/ui/input'
import { Select } from '../../components/ui/select'
import { Paragraph } from '../../components/ui/typography'
import type { ModalState } from './corootSettingsModel'

const LABEL_CLASS = 'text-footnote font-semibold text-[var(--cds-text-secondary)]'
const HINT_CLASS = 'text-caption leading-normal'
// font-mono 类压不过全局对 input 的字体声明，沿用迁移前的 fontFamily 令牌（与 Textarea 不同）
const MONO_INPUT_CLASS = 'text-footnote'
const MONO_INPUT_STYLE = { fontFamily: 'var(--font-anthropic-mono)' }
const CLUSTER_FIELD_ID = 'coroot-ds-cluster'
const CLUSTER_REQUIRED_MSG = '请选择或输入要覆盖的目标集群名称'

/** 新增 / 编辑 APM 数据源（全局默认或按集群覆盖）。保存与测试请求体与迁移前逐字相同。 */
export function ApmDatasourceModal({
  modal,
  clusterOptions,
  activeClusterName,
  onClose,
  onSaved,
}: {
  modal: ModalState
  clusterOptions: string[]
  activeClusterName: string
  onClose: () => void
  onSaved: () => void
}) {
  const existing = modal.existing
  const [scope, setScope] = useState<'default' | 'cluster'>(modal.initialScope)
  const [cluster, setCluster] = useState<string>(existing?.cluster || activeClusterName || clusterOptions[0] || '')
  const [clickhouseAddr, setClickhouseAddr] = useState<string>(existing?.clickhouseAddr || '')
  const [clickhouseDatabase, setClickhouseDatabase] = useState<string>(existing?.clickhouseDatabase || 'default')
  const [clickhouseUser, setClickhouseUser] = useState<string>(existing?.clickhouseUser || 'default')
  const [clickhousePassword, setClickhousePassword] = useState<string>('')
  const [clearPassword, setClearPassword] = useState<boolean>(false)
  const [metricsEndpoint, setMetricsEndpoint] = useState<string>(existing?.metricsEndpoint || '')

  const [testing, setTesting] = useState(false)
  const [saving, setSaving] = useState(false)
  const [formError, setFormError] = useState<string | null>(null)
  const [clusterError, setClusterError] = useState<string | null>(null)
  const [testResult, setTestResult] = useState<ApmStatusResponse | null>(null)

  const selectClusterOpts = useMemo(() => {
    const merged = Array.from(new Set([activeClusterName, ...clusterOptions, cluster].map((s) => s.trim()).filter(Boolean)))
    return merged.map((c) => ({ value: c, label: c }))
  }, [activeClusterName, clusterOptions, cluster])

  const buildPayload = (): UpsertApmDatasourcePayload => ({
    scope,
    cluster: scope === 'cluster' ? cluster.trim() : undefined,
    clickhouseAddr: clickhouseAddr.trim(),
    clickhouseDatabase: clickhouseDatabase.trim(),
    clickhouseUser: clickhouseUser.trim(),
    clickhousePassword: clearPassword ? '' : clickhousePassword,
    clearPassword,
    metricsEndpoint: metricsEndpoint.trim(),
  })

  /** 校验：按集群覆盖必须有目标集群。错误显示在该字段下面并聚焦它，不弹 toast。 */
  const validate = (): boolean => {
    if (scope === 'cluster' && !cluster.trim()) {
      setClusterError(CLUSTER_REQUIRED_MSG)
      requestAnimationFrame(() => document.getElementById(CLUSTER_FIELD_ID)?.focus())
      return false
    }
    setClusterError(null)
    return true
  }

  const handleTest = async () => {
    if (!validate()) return
    setTesting(true)
    setFormError(null)
    setTestResult(null)
    try {
      const targetCluster = scope === 'cluster' ? cluster.trim() : activeClusterName || clusterOptions[0] || ''
      const res = await testApmSettings({
        ...buildPayload(),
        targetCluster,
      })
      setTestResult(res)
    } catch (e) {
      setFormError((e as Error).message)
    } finally {
      setTesting(false)
    }
  }

  const handleSave = async () => {
    if (!validate()) return
    setSaving(true)
    setFormError(null)
    try {
      await upsertApmSettings(buildPayload(), activeClusterName || undefined)
      onSaved()
      onClose()
    } catch (e) {
      setFormError((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  const clearTest = () => setTestResult(null)

  return (
    <ConfirmationDialog
      open
      size="md"
      title={
        modal.mode === 'edit'
          ? scope === 'cluster'
            ? `编辑集群 APM 数据源覆盖 · ${existing?.cluster || cluster}`
            : '编辑全局默认 APM 数据源'
          : scope === 'cluster'
            ? '添加集群 APM 数据源覆盖'
            : '配置全局默认 APM 数据源'
      }
      onClose={onClose}
      footer={
        <div className="flex w-full flex-wrap items-center justify-between gap-2">
          <CdsButton
            size="sm"
            variant="secondary"
            icon={<Plug size={14} aria-hidden="true" />}
            loading={testing}
            disabled={saving || undefined}
            onClick={handleTest}
          >
            测试连通性
          </CdsButton>
          <div className="flex items-center gap-2">
            <CdsButton size="sm" variant="ghost" disabled={saving || undefined} onClick={onClose}>
              取消
            </CdsButton>
            <CdsButton size="sm" variant="primary" loading={saving} onClick={handleSave}>
              保存并写入 Secret
            </CdsButton>
          </div>
        </div>
      }
    >
      <Paragraph type="secondary" size="footnote" className="mb-3.5">
        KubeZhiwei 原生直连 VictoriaMetrics / Prometheus 与 ClickHouse（无需部署 Coroot Server）。配置将持久化至 K8s Secret 并热更新生效。
      </Paragraph>

      <div className="flex flex-col gap-3.5">
        {modal.mode === 'create' && (
          <div className="flex flex-col gap-1.5">
            <div className={LABEL_CLASS}>作用范围</div>
            <SegmentedControl<'default' | 'cluster'>
              aria-label="作用范围"
              size="sm"
              value={scope}
              onChange={(next) => {
                setScope(next)
                setTestResult(null)
                setFormError(null)
                setClusterError(null)
              }}
              options={[
                { value: 'default', label: '全局默认（所有集群通用）' },
                { value: 'cluster', label: '按集群单独覆盖' },
              ]}
            />
          </div>
        )}

        {scope === 'cluster' && (
          <Field invalid={clusterError !== null}>
            <FieldLabel htmlFor={CLUSTER_FIELD_ID} className={LABEL_CLASS}>
              目标集群
            </FieldLabel>
            {selectClusterOpts.length > 0 ? (
              <Select
                id={CLUSTER_FIELD_ID}
                value={cluster || null}
                options={selectClusterOpts}
                disabled={modal.mode === 'edit' || undefined}
                status={clusterError ? 'error' : undefined}
                onValueChange={(v) => {
                  if (v === null) return
                  setCluster(v)
                  setClusterError(null)
                  clearTest()
                }}
                placeholder="选择目标 K8s 集群"
              />
            ) : (
              <Input
                id={CLUSTER_FIELD_ID}
                value={cluster}
                disabled={modal.mode === 'edit' || undefined}
                status={clusterError ? 'error' : undefined}
                onValueChange={(v) => {
                  setCluster(v)
                  setClusterError(null)
                }}
                placeholder="输入集群名，如 TST-1"
              />
            )}
            <FieldError>{clusterError}</FieldError>
            <FieldDescription className={HINT_CLASS}>留空字段将自动继承全局默认配置或集群内自动探测结果。</FieldDescription>
          </Field>
        )}

        <Field>
          <FieldLabel htmlFor="coroot-ds-addr" className={LABEL_CLASS}>
            ClickHouse Native TCP 地址 (clickhouseAddr)
          </FieldLabel>
          <Input
            id="coroot-ds-addr"
            value={clickhouseAddr}
            onValueChange={(v) => {
              setClickhouseAddr(v)
              clearTest()
            }}
            placeholder="如 10.0.0.11:9000 或 clickhouse.monitoring.svc:9000（留空自动探测）"
            className={MONO_INPUT_CLASS}
            style={MONO_INPUT_STYLE}
          />
          <FieldDescription className={HINT_CLASS}>
            用于查询与写入 :19191/v1/traces 采集的 OTLP 调用链及 :19191/v1/profiles 采集的 eBPF 调用栈。
          </FieldDescription>
        </Field>

        <div className="grid grid-cols-[repeat(auto-fit,minmax(170px,1fr))] gap-3">
          <Field>
            <FieldLabel htmlFor="coroot-ds-db" className={LABEL_CLASS}>
              ClickHouse 数据库 (Database)
            </FieldLabel>
            <Input
              id="coroot-ds-db"
              value={clickhouseDatabase}
              onValueChange={(v) => {
                setClickhouseDatabase(v)
                clearTest()
              }}
              placeholder="如 default 或 otel"
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="coroot-ds-user" className={LABEL_CLASS}>
              ClickHouse 用户名 (User)
            </FieldLabel>
            <Input
              id="coroot-ds-user"
              value={clickhouseUser}
              onValueChange={(v) => {
                setClickhouseUser(v)
                clearTest()
              }}
              placeholder="如 default"
              autoComplete="off"
            />
          </Field>
          <Field>
            <FieldLabel htmlFor="coroot-ds-pw" className={LABEL_CLASS}>
              ClickHouse 密码 (Password)
            </FieldLabel>
            <PasswordInput
              id="coroot-ds-pw"
              value={clickhousePassword}
              disabled={clearPassword || undefined}
              onValueChange={(v) => {
                setClickhousePassword(v)
                clearTest()
              }}
              placeholder={existing?.passwordSet ? '已加密保存，留空保持原密码' : '免密留空，或输入密码'}
              autoComplete="new-password"
            />
            {existing?.passwordSet && (
              <label className="flex w-fit items-center gap-2 text-footnote">
                <Checkbox
                  checked={clearPassword}
                  onCheckedChange={(checked) => {
                    setClearPassword(checked)
                    if (checked) setClickhousePassword('')
                    clearTest()
                  }}
                />
                清空已保存密码
              </label>
            )}
          </Field>
        </div>

        <Field>
          <FieldLabel htmlFor="coroot-ds-metrics" className={LABEL_CLASS}>
            自定义指标查询地址 (Metrics Endpoint，选填)
          </FieldLabel>
          <Input
            id="coroot-ds-metrics"
            value={metricsEndpoint}
            onValueChange={(v) => {
              setMetricsEndpoint(v)
              clearTest()
            }}
            placeholder="留空自动探测集群内 VictoriaMetrics / Prometheus 服务"
            className={MONO_INPUT_CLASS}
            style={MONO_INPUT_STYLE}
          />
        </Field>

        {testResult && (
          <div className="flex flex-col gap-1.5 rounded-cds bg-[var(--cds-surface-3)] px-3 py-2.5 text-footnote">
            <div className="flex items-center gap-2">
              {testResult.metricsReady ? (
                <CircleCheck size={14} aria-hidden="true" className="shrink-0 text-[var(--cds-success)]" />
              ) : (
                <CircleX size={14} aria-hidden="true" className="shrink-0 text-[var(--cds-error)]" />
              )}
              <span>
                指标引擎:{' '}
                {testResult.metricsReady
                  ? `已连通 (${testResult.metricsBackend || 'Prometheus/VM'} · ${testResult.nodeAgentNodes} 探针节点)`
                  : testResult.metricsError || '未连通'}
              </span>
            </div>
            <div className="flex items-center gap-2">
              {testResult.clickhouseReady ? (
                <CircleCheck size={14} aria-hidden="true" className="shrink-0 text-[var(--cds-success)]" />
              ) : (
                <CircleX size={14} aria-hidden="true" className="shrink-0 text-[var(--cds-error)]" />
              )}
              <span>
                ClickHouse:{' '}
                {testResult.clickhouseReady
                  ? `已连通 (${testResult.clickhouseAddr || 'Native'} / ${testResult.clickhouseDatabase || 'default'})`
                  : testResult.clickhouseError || '未连通'}
              </span>
            </div>
          </div>
        )}

        {formError && (
          <p role="alert" className="m-0 text-footnote text-[var(--cds-error)]">
            {formError}
          </p>
        )}
      </div>
    </ConfirmationDialog>
  )
}

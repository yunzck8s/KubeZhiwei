import { useMemo, useState } from 'react'
import { CircleAlert, CircleCheck, CircleX, Rocket } from 'lucide-react'
import { applyNginxGatewayConfig, previewNginxGatewayConfig } from '../../api/nginxGateway'
import type {
  NginxGatewayApplyResponse,
  NginxGatewayConfigSpec,
  NginxPreflightItem,
} from '../../api/nginxGateway'
import { useApi } from '../../hooks/useApi'
import {
  CdsButton,
  ErrorState,
  SegmentedControl,
  SkeletonBlock,
  StatusDot,
  StreamingDiffViewer,
  WriteOnly,
} from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge } from '../../components/ui/badge'
import { Checkbox } from '../../components/ui/checkbox'
import { DialogModal } from '../../components/ui/dialog'
import { useMessage } from '../../components/ui/use-message'

export interface ConfigPreviewModalProps {
  open: boolean
  onClose: () => void
  cluster: string
  namespace: string
  releaseName: string
  mode: 'structured' | 'raw_values'
  config?: NginxGatewayConfigSpec
  valuesYaml?: string
  expectedRevision?: number
  onApplied: (res: NginxGatewayApplyResponse) => void
}

type DiffTabKey = 'default_conf' | 'nginx_conf' | 'values' | 'manifest'

function checkStatusDot(status: string): 'ready' | 'warning' | 'error' {
  if (status === 'pass') return 'ready'
  if (status === 'warn') return 'warning'
  return 'error'
}

function checkStatusTag(status: string) {
  if (status === 'pass') return <Badge icon={<CircleCheck size="1em" />} tone="success">通过</Badge>
  if (status === 'warn') return <Badge icon={<CircleAlert size="1em" />} tone="warning">警告</Badge>
  return <Badge icon={<CircleX size="1em" />} tone="error">拦截</Badge>
}

export function ConfigPreviewModal({
  open,
  onClose,
  cluster,
  namespace,
  releaseName,
  mode,
  config,
  valuesYaml,
  expectedRevision,
  onApplied,
}: ConfigPreviewModalProps) {
  const message = useMessage()
  const [diffTab, setDiffTab] = useState<DiffTabKey>('default_conf')
  const [reloadDaemonset, setReloadDaemonset] = useState(true)
  const [applying, setApplying] = useState(false)

  const syncKey = `${open ? '1' : '0'}:${cluster}/${namespace}/${releaseName}:${mode}:${expectedRevision ?? 0}`
  const [prevSyncKey, setPrevSyncKey] = useState(syncKey)
  if (prevSyncKey !== syncKey) {
    setPrevSyncKey(syncKey)
    if (open) {
      setDiffTab(mode === 'raw_values' ? 'values' : 'default_conf')
      setReloadDaemonset(true)
    }
  }

  const previewApi = useApi(
    () =>
      previewNginxGatewayConfig({
        cluster: cluster || undefined,
        namespace,
        release_name: releaseName,
        mode,
        config: mode === 'structured' ? config : undefined,
        values_yaml: mode === 'raw_values' ? valuesYaml : undefined,
        expected_revision: expectedRevision,
      }),
    [cluster, namespace, releaseName, mode, config, valuesYaml, expectedRevision, open],
    {
      enabled: open && Boolean(namespace && releaseName),
      resetKey: syncKey,
    },
  )

  const allChecks: NginxPreflightItem[] = useMemo(() => {
    const data = previewApi.data
    if (!data) return []
    const items = [...(data.preflight_checks ?? [])]
    if (data.sandbox_nginx_test && !items.some((c) => c.name === data.sandbox_nginx_test?.name)) {
      items.push(data.sandbox_nginx_test)
    }
    return items
  }, [previewApi.data])

  const diffOptions = useMemo(() => {
    const opts: { value: DiffTabKey; label: string }[] = [
      { value: 'default_conf', label: 'conf.d/default.conf' },
      { value: 'nginx_conf', label: 'nginx.conf' },
      { value: 'values', label: 'values.yaml' },
    ]
    if (previewApi.data?.manifest_diff) {
      opts.push({ value: 'manifest', label: 'K8s Manifest' })
    }
    return opts
  }, [previewApi.data?.manifest_diff])

  const activeDiff = useMemo(() => {
    const data = previewApi.data
    if (!data) return { filename: 'conf.d/default.conf', language: 'nginx', rawDiff: '' }
    switch (diffTab) {
      case 'nginx_conf':
        return { filename: 'nginx.conf', language: 'nginx', rawDiff: data.nginx_conf_diff || '' }
      case 'values':
        return { filename: 'values.yaml', language: 'yaml', rawDiff: data.values_diff || '' }
      case 'manifest':
        return { filename: 'manifest.yaml', language: 'yaml', rawDiff: data.manifest_diff || '' }
      case 'default_conf':
      default:
        return { filename: 'conf.d/default.conf', language: 'nginx', rawDiff: data.default_conf_diff || '' }
    }
  }, [diffTab, previewApi.data])

  async function handleApply() {
    if (!previewApi.data?.can_apply) return
    setApplying(true)
    try {
      const res = await applyNginxGatewayConfig({
        cluster: cluster || undefined,
        namespace,
        release_name: releaseName,
        mode,
        config: mode === 'structured' ? config : undefined,
        values_yaml: mode === 'raw_values' ? valuesYaml : undefined,
        expected_revision: expectedRevision,
        reload_daemonset: reloadDaemonset,
      })
      if ((res.warnings ?? []).length > 0) {
        message.warning(`发布告警：${res.warnings!.join('；')}`)
      }
      message.success(
        res.reloaded
          ? `配置已应用（Revision #${res.revision}），已触发 DaemonSet 滚动更新`
          : `配置已应用（Revision #${res.revision}）`,
      )
      onApplied(res)
    } catch (e) {
      message.error((e as Error).message || '应用配置失败')
    } finally {
      setApplying(false)
    }
  }

  return (
    <DialogModal
      open={open}
      onCancel={() => { if (!applying) onClose() }}
      title={`配置预检与差异预览 · ${namespace}/${releaseName}`}
      width={1020}
      footer={
        <div className="flex w-full flex-wrap items-center justify-between gap-3">
          <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
            <label className="inline-flex items-center gap-2 text-body">
              <Checkbox
                checked={reloadDaemonset}
                onCheckedChange={setReloadDaemonset}
                disabled={applying}
              />
              应用后立即滚动重启 DaemonSet 使新配置与证书生效
            </label>
          </WriteOnly>
          <div className="ml-auto flex gap-2">
            <CdsButton onClick={onClose} disabled={applying}>
              取消
            </CdsButton>
            <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
              <CdsButton
                variant="primary"
                icon={<Rocket size="1em" />}
                loading={applying}
                disabled={!previewApi.data?.can_apply || previewApi.loading || undefined}
                onClick={handleApply}
              >
                确认应用并发布
              </CdsButton>
            </WriteOnly>
          </div>
        </div>
      }
    >
      {previewApi.loading && !previewApi.data ? (
        <SkeletonBlock rows={6} label="正在执行 Helm 渲染、端口冲突检查与 Pod 沙箱 nginx -t 校验…" />
      ) : previewApi.error && !previewApi.data ? (
        <ErrorState message={previewApi.error} retry={previewApi.retry} />
      ) : previewApi.data ? (
        <div className="flex flex-col gap-3">
          {(previewApi.data.drift_warnings ?? []).length > 0 && (
            <Alert
              tone="warning"
              showIcon
              title="检测到集群实时配置存在手工漂移"
              description={(previewApi.data.drift_warnings ?? []).join('；')}
            />
          )}

          {allChecks.length > 0 && (
            <div className="cds-subcard flex flex-col gap-2 px-3.5 py-2.5">
              <div className="flex items-center justify-between">
                <span className="text-footnote font-semibold text-ink">
                  预检项与沙箱 nginx -t 校验
                </span>
                {!previewApi.data.can_apply && (
                  <Badge tone="error">存在阻塞项，禁止应用</Badge>
                )}
              </div>
              <div className="flex flex-col gap-1.5">
                {allChecks.map((chk, idx) => (
                  <div key={`${chk.name}-${idx}`} className="flex flex-wrap items-center justify-between gap-2.5">
                    <div className="flex min-w-0 flex-1 items-center gap-2">
                      <StatusDot kind={checkStatusDot(chk.status)} />
                      <span className="text-footnote font-medium text-ink">
                        {chk.name}
                      </span>
                      <span className="text-footnote text-ink-secondary">
                        {chk.message}
                      </span>
                    </div>
                    {checkStatusTag(chk.status)}
                  </div>
                ))}
              </div>
            </div>
          )}

          <div className="flex flex-wrap items-center justify-between gap-2">
            <SegmentedControl<DiffTabKey>
              size="sm"
              value={diffTab}
              onChange={setDiffTab}
              options={diffOptions}
            />
            <span className="text-footnote text-ink-tertiary">
              应用模式：{mode === 'raw_values' ? '原始 values.yaml' : '结构化配置合并'}
            </span>
          </div>

          <StreamingDiffViewer
            filename={activeDiff.filename}
            language={activeDiff.language}
            rawDiff={activeDiff.rawDiff}
            maxHeight={420}
            style={{ boxShadow: 'none' }}
          />
        </div>
      ) : null}
    </DialogModal>
  )
}
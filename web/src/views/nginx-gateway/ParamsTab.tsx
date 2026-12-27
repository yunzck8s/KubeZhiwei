import { Suspense, lazy } from 'react'
import type { NginxGlobalParams } from '../../api/nginxGateway'
import { Card, CardTitle, CdsButton, ReadonlyDisabled, SegmentedControl, SkeletonBlock, WriteOnly } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Combobox } from '../../components/ui/combobox'
import { Input } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { Select } from '../../components/ui/select'
import { Switch } from '../../components/ui/switch'
import { Textarea } from '../../components/ui/textarea'
import { FieldRow, TwoCol } from './FieldRow'

const YamlEditor = lazy(() => import('../../components/YamlEditor'))

export interface ParamsTabProps {
  cluster: string
  namespace: string
  canWrite: boolean
  params: NginxGlobalParams
  valuesYaml: string
  defaultValuesYaml?: string
  editMode: 'visual' | 'raw'
  onEditModeChange: (mode: 'visual' | 'raw') => void
  rawDraft: string
  onRawDraftChange: (nextYaml: string) => void
  onChangeParams: (nextParams: NginxGlobalParams) => void
  onPreviewStructured: () => void
  onPreviewRawYaml: (rawValuesYaml: string) => void
  hasUnsavedChanges?: boolean
}

export function ParamsTab({
  cluster, namespace, canWrite, params, valuesYaml, editMode, onEditModeChange, rawDraft, onRawDraftChange, onChangeParams, onPreviewStructured, onPreviewRawYaml, hasUnsavedChanges,
}: ParamsTabProps) {
  const patch = <K extends keyof NginxGlobalParams>(key: K, val: NginxGlobalParams[K]) => {
    onChangeParams({ ...params, [key]: val })
  }
  const patchNested = <K extends 'worker' | 'client' | 'proxy' | 'gzip' | 'ssl' | 'open_file_cache' | 'access_log' | 'error_log' | 'resolver' | 'otel' | 'upstream_defaults' | 'resources_nginx'>(
    group: K, next: Partial<NonNullable<NginxGlobalParams[K]>>,
  ) => {
    onChangeParams({ ...params, [group]: { ...(params[group] ?? {}), ...next } })
  }

  const isWorkerAuto = String(params.worker?.processes ?? '').trim().toLowerCase() === 'auto'

  const num = (v: number | null, d: number) => v ?? d
  const lbl = 'flex items-center gap-1.5'

  return (
    <div className="flex flex-col gap-3">
      <Card pad="10px 16px">
        <div className="flex flex-wrap items-center justify-between gap-2.5">
          <SegmentedControl
            size="sm"
            value={editMode}
            onChange={onEditModeChange}
            options={[
              { value: 'visual', label: '可视化参数调优 (9 组)' },
              { value: 'raw', label: 'Raw Values YAML 编辑器' },
            ]}
          />
          <WriteOnly perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
            <div className="flex items-center gap-2">
              {editMode === 'raw' && (
                <CdsButton variant="tinted" disabled={rawDraft === valuesYaml || undefined} onClick={() => onRawDraftChange(valuesYaml)}>
                  还原为当前 Values
                </CdsButton>
              )}
              <CdsButton
                variant="primary"
                disabled={(editMode === 'visual' ? !hasUnsavedChanges : rawDraft === valuesYaml) || undefined}
                onClick={() => (editMode === 'visual' ? onPreviewStructured() : onPreviewRawYaml(rawDraft))}
              >
                {editMode === 'visual' ? '预览并应用参数' : '预览并应用 YAML'}
              </CdsButton>
            </div>
          </WriteOnly>
        </div>
      </Card>

      <ReadonlyDisabled perm="helm.write" scopeLevel="namespace" cluster={cluster} namespace={namespace}>
        {editMode === 'raw' ? (
          <Card pad="14px 16px">
            {hasUnsavedChanges && (
              <Alert
                tone="warning"
                showIcon
                className="mb-2.5"
                title="当前存在未提交的结构化配置修改，若通过 Raw YAML 模式应用将不会包含结构化草稿中的变更。"
              />
            )}
            <Alert tone="info" showIcon className="mb-3" title="Raw Values YAML 模式将全量透传 Helm values.yaml 并执行预检、沙盒 nginx -t 与逐行 Diff 预览后下发。" />
            <Suspense fallback={<SkeletonBlock rows={10} />}>
              <YamlEditor value={rawDraft} originalValue={valuesYaml} filename="values.yaml" readOnly={!canWrite} onChange={onRawDraftChange} height={520} />
            </Suspense>
          </Card>
        ) : (
          <div className="grid grid-cols-[repeat(auto-fit,minmax(430px,1fr))] gap-3.5">
            <Card>
              <CardTitle>Worker 与连接</CardTitle>
              <div className="flex flex-col gap-2.5">
                <Alert
                  tone={isWorkerAuto ? 'warning' : 'info'}
                  showIcon
                  title={
                    isWorkerAuto
                      ? '警告：DaemonSet / 容器环境中设置为 auto 会按宿主机全部物理核创建 Worker，极易引发内存与上下文切换膨胀，建议改为固定整数（如 2 或 4）。'
                      : '提示：容器环境下请为 worker_processes 指定明确整数，避免设置为 auto 读取宿主机总核数。'
                  }
                />
                <TwoCol>
                  <FieldRow label="worker_processes（建议固定整数）"><Input value={String(params.worker?.processes ?? '2')} onChange={(e) => patchNested('worker', { processes: e.target.value })} placeholder="2" /></FieldRow>
                  <FieldRow label="worker_connections"><NumberInput min={128} max={65535} value={params.worker?.connections ?? 4096} onChange={(v) => patchNested('worker', { connections: num(v, 4096) })} /></FieldRow>
                  <FieldRow label="worker_rlimit_nofile"><NumberInput min={1024} value={params.worker?.rlimit_nofile ?? 65535} onChange={(v) => patchNested('worker', { rlimit_nofile: num(v, 65535) })} /></FieldRow>
                  <FieldRow label="worker_shutdown_timeout"><Input value={params.worker?.shutdown_timeout ?? '30s'} onChange={(e) => patchNested('worker', { shutdown_timeout: e.target.value })} /></FieldRow>
                  <FieldRow label="健康检查端口 (healthPort)"><NumberInput min={1} max={65535} value={params.health_port} onChange={(v) => patch('health_port', num(v, 8080))} /></FieldRow>
                  <FieldRow label="Service 暴露类型">
                    <Select value={params.service_type || 'NodePort'} onValueChange={(v) => { if (v) patch('service_type', v) }} options={[{ value: 'NodePort', label: 'NodePort' }, { value: 'LoadBalancer', label: 'LoadBalancer' }, { value: 'ClusterIP', label: 'ClusterIP' }]} />
                  </FieldRow>
                </TwoCol>
              </div>
            </Card>

            <Card>
              <CardTitle>客户端连接与包体</CardTitle>
              <TwoCol>
                <FieldRow label="client_max_body_size"><Input value={params.client?.max_body_size ?? '100m'} onChange={(e) => patchNested('client', { max_body_size: e.target.value })} /></FieldRow>
                <FieldRow label="client_header_buffer_size"><Input value={params.client?.header_buffer_size ?? '4k'} onChange={(e) => patchNested('client', { header_buffer_size: e.target.value })} /></FieldRow>
                <FieldRow label="large_client_header_buffers"><Input value={params.client?.large_client_header_buffers ?? '4 16k'} onChange={(e) => patchNested('client', { large_client_header_buffers: e.target.value })} /></FieldRow>
                <FieldRow label="client_body_timeout"><Input value={params.client?.body_timeout ?? '60s'} onChange={(e) => patchNested('client', { body_timeout: e.target.value })} /></FieldRow>
                <FieldRow label="client_header_timeout"><Input value={params.client?.header_timeout ?? '60s'} onChange={(e) => patchNested('client', { header_timeout: e.target.value })} /></FieldRow>
                <FieldRow label="keepalive_timeout"><Input value={params.client?.keepalive_timeout ?? '65s'} onChange={(e) => patchNested('client', { keepalive_timeout: e.target.value })} /></FieldRow>
                <FieldRow label="keepalive_requests"><NumberInput min={1} value={params.client?.keepalive_requests ?? 1000} onChange={(v) => patchNested('client', { keepalive_requests: num(v, 1000) })} /></FieldRow>
              </TwoCol>
            </Card>

            <Card>
              <CardTitle extra={<label className={lbl}><span className="text-footnote text-ink-secondary">proxy_buffering</span><Switch size="sm" checked={params.proxy?.buffering ?? true} onCheckedChange={(c) => patchNested('proxy', { buffering: c })} /></label>}>
                反向代理与缓冲
              </CardTitle>
              <TwoCol>
                <FieldRow label="proxy_connect_timeout"><Input value={params.proxy?.connect_timeout ?? '10s'} onChange={(e) => patchNested('proxy', { connect_timeout: e.target.value })} /></FieldRow>
                <FieldRow label="proxy_send_timeout"><Input value={params.proxy?.send_timeout ?? '60s'} onChange={(e) => patchNested('proxy', { send_timeout: e.target.value })} /></FieldRow>
                <FieldRow label="proxy_read_timeout"><Input value={params.proxy?.read_timeout ?? '60s'} onChange={(e) => patchNested('proxy', { read_timeout: e.target.value })} /></FieldRow>
                <FieldRow label="proxy_buffer_size"><Input value={params.proxy?.buffer_size ?? '8k'} onChange={(e) => patchNested('proxy', { buffer_size: e.target.value })} /></FieldRow>
                <FieldRow label="proxy_buffers"><Input value={params.proxy?.buffers ?? '8 32k'} onChange={(e) => patchNested('proxy', { buffers: e.target.value })} /></FieldRow>
                <FieldRow label="proxy_busy_buffers_size"><Input value={params.proxy?.busy_buffers_size ?? '64k'} onChange={(e) => patchNested('proxy', { busy_buffers_size: e.target.value })} /></FieldRow>
                <FieldRow label="proxy_next_upstream"><Input value={params.proxy?.next_upstream ?? 'error timeout http_502 http_503'} onChange={(e) => patchNested('proxy', { next_upstream: e.target.value })} /></FieldRow>
              </TwoCol>
            </Card>

            <Card>
              <CardTitle extra={<Switch size="sm" aria-label="启用 Gzip 压缩" checked={params.gzip?.enabled ?? true} onCheckedChange={(c) => patchNested('gzip', { enabled: c })} />}>Gzip 压缩</CardTitle>
              <div className="flex flex-col gap-2.5">
                <TwoCol>
                  <FieldRow label="gzip_min_length (bytes)"><NumberInput min={0} value={params.gzip?.min_length ?? 1024} onChange={(v) => patchNested('gzip', { min_length: num(v, 1024) })} /></FieldRow>
                  <FieldRow label="gzip_comp_level (1-9)"><NumberInput min={1} max={9} value={params.gzip?.comp_level ?? 5} onChange={(v) => patchNested('gzip', { comp_level: num(v, 5) })} /></FieldRow>
                </TwoCol>
                <FieldRow label="gzip_types"><Textarea rows={2} value={params.gzip?.types ?? ''} onChange={(e) => patchNested('gzip', { types: e.target.value })} /></FieldRow>
              </div>
            </Card>

            <Card>
              <CardTitle>全局 SSL/TLS</CardTitle>
              <div className="flex flex-col gap-2.5">
                <TwoCol>
                  <FieldRow label="ssl_protocols"><Input value={params.ssl?.protocols ?? 'TLSv1.2 TLSv1.3'} onChange={(e) => patchNested('ssl', { protocols: e.target.value })} /></FieldRow>
                  <FieldRow label="ssl_session_cache"><Input value={params.ssl?.session_cache ?? 'shared:SSL:20m'} onChange={(e) => patchNested('ssl', { session_cache: e.target.value })} /></FieldRow>
                  <FieldRow label="ssl_session_timeout"><Input value={params.ssl?.session_timeout ?? '1d'} onChange={(e) => patchNested('ssl', { session_timeout: e.target.value })} /></FieldRow>
                  <div className="flex items-center gap-3.5 pt-[18px]">
                    <label className={lbl}><Switch size="sm" checked={params.ssl?.prefer_server_ciphers ?? false} onCheckedChange={(c) => patchNested('ssl', { prefer_server_ciphers: c })} /><span className="text-footnote">服务端密码优先</span></label>
                    <label className={lbl}><Switch size="sm" checked={params.ssl?.session_tickets ?? false} onCheckedChange={(c) => patchNested('ssl', { session_tickets: c })} /><span className="text-footnote">Session Tickets</span></label>
                  </div>
                </TwoCol>
                <FieldRow label="ssl_ciphers"><Input value={params.ssl?.ciphers ?? ''} onChange={(e) => patchNested('ssl', { ciphers: e.target.value })} /></FieldRow>
              </div>
            </Card>

            <Card>
              <CardTitle extra={
                <div className="flex items-center gap-3">
                  <label className="flex items-center gap-1"><span className="text-footnote">FileCache</span><Switch size="sm" checked={params.open_file_cache?.enabled ?? false} onCheckedChange={(c) => patchNested('open_file_cache', { enabled: c })} /></label>
                  <label className="flex items-center gap-1"><span className="text-footnote">Resolver</span><Switch size="sm" checked={params.resolver?.enabled ?? true} onCheckedChange={(c) => patchNested('resolver', { enabled: c })} /></label>
                </div>
              }>OpenFileCache 与 DNS</CardTitle>
              <TwoCol>
                <FieldRow label="open_file_cache max"><NumberInput min={0} value={params.open_file_cache?.max ?? 1000} onChange={(v) => patchNested('open_file_cache', { max: num(v, 1000) })} /></FieldRow>
                <FieldRow label="open_file_cache inactive"><Input value={params.open_file_cache?.inactive ?? '60s'} onChange={(e) => patchNested('open_file_cache', { inactive: e.target.value })} /></FieldRow>
                <FieldRow label="DNS Resolver 地址">
                  <Combobox
                    multiple
                    allowCreate
                    tokenSeparators={[',', ' ']}
                    value={params.resolver?.addresses ?? []}
                    onValueChange={(vals) => patchNested('resolver', { addresses: vals.map((s) => String(s).trim()).filter(Boolean) })}
                    placeholder="输入 DNS IP/域名后回车，例如 kube-dns.kube-system.svc.cluster.local"
                  />
                </FieldRow>
                <FieldRow label="resolver valid / timeout">
                  <div className="flex gap-1.5"><Input value={params.resolver?.valid ?? '30s'} onChange={(e) => patchNested('resolver', { valid: e.target.value })} placeholder="valid" /><Input value={params.resolver?.timeout ?? '5s'} onChange={(e) => patchNested('resolver', { timeout: e.target.value })} placeholder="timeout" /></div>
                </FieldRow>
              </TwoCol>
            </Card>

            <Card>
              <CardTitle extra={<Switch size="sm" aria-label="启用 OpenTelemetry" checked={params.otel?.enabled ?? false} onCheckedChange={(c) => patchNested('otel', { enabled: c })} />}>OpenTelemetry 链路追踪</CardTitle>
              <TwoCol>
                <FieldRow label="Exporter Endpoint"><Input value={params.otel?.endpoint ?? ''} onChange={(e) => patchNested('otel', { endpoint: e.target.value })} placeholder="otel-collector:4317" /></FieldRow>
                <FieldRow label="Service Name"><Input value={params.otel?.service_name ?? 'nginx-proxy'} onChange={(e) => patchNested('otel', { service_name: e.target.value })} /></FieldRow>
                <FieldRow label="采样率 (0.0 - 1.0)"><NumberInput min={0} max={1} step={0.1} value={params.otel?.ratio ?? 0.1} onChange={(v) => patchNested('otel', { ratio: num(v, 0.1) })} /></FieldRow>
              </TwoCol>
            </Card>

            <Card>
              <CardTitle>Upstream 全局默认策略</CardTitle>
              <TwoCol>
                <FieldRow label="默认 zone_size"><Input value={params.upstream_defaults?.zone_size ?? '64k'} onChange={(e) => patchNested('upstream_defaults', { zone_size: e.target.value })} /></FieldRow>
                <FieldRow label="默认 max_fails"><NumberInput min={0} value={params.upstream_defaults?.max_fails ?? 3} onChange={(v) => patchNested('upstream_defaults', { max_fails: num(v, 3) })} /></FieldRow>
                <FieldRow label="默认 fail_timeout"><Input value={params.upstream_defaults?.fail_timeout ?? '10s'} onChange={(e) => patchNested('upstream_defaults', { fail_timeout: e.target.value })} /></FieldRow>
                <FieldRow label="默认 keepalive 连接数"><NumberInput min={0} value={params.upstream_defaults?.keepalive_connections ?? 32} onChange={(v) => patchNested('upstream_defaults', { keepalive_connections: num(v, 32) })} /></FieldRow>
                <FieldRow label="默认 keepalive 请求数"><NumberInput min={1} value={params.upstream_defaults?.keepalive_requests ?? 1000} onChange={(v) => patchNested('upstream_defaults', { keepalive_requests: num(v, 1000) })} /></FieldRow>
                <FieldRow label="默认 keepalive 超时"><Input value={params.upstream_defaults?.keepalive_timeout ?? '60s'} onChange={(e) => patchNested('upstream_defaults', { keepalive_timeout: e.target.value })} /></FieldRow>
              </TwoCol>
            </Card>

            <Card>
              <CardTitle>工作负载资源与 extraHttpConfig</CardTitle>
              <div className="flex flex-col gap-2.5">
                <TwoCol>
                  <FieldRow label="CPU Request / Limit"><div className="flex gap-1.5"><Input value={params.resources_nginx?.requests_cpu ?? ''} onChange={(e) => patchNested('resources_nginx', { requests_cpu: e.target.value })} placeholder="100m" /><Input value={params.resources_nginx?.limits_cpu ?? ''} onChange={(e) => patchNested('resources_nginx', { limits_cpu: e.target.value })} placeholder="1000m" /></div></FieldRow>
                  <FieldRow label="Memory Request / Limit"><div className="flex gap-1.5"><Input value={params.resources_nginx?.requests_memory ?? ''} onChange={(e) => patchNested('resources_nginx', { requests_memory: e.target.value })} placeholder="128Mi" /><Input value={params.resources_nginx?.limits_memory ?? ''} onChange={(e) => patchNested('resources_nginx', { limits_memory: e.target.value })} placeholder="512Mi" /></div></FieldRow>
                  <FieldRow label="Access Log (Path / Format)">
                    <div className="flex items-center gap-1.5">
                      <Switch size="sm" aria-label="启用 Access Log" checked={params.access_log?.enabled ?? true} onCheckedChange={(c) => patchNested('access_log', { enabled: c })} />
                      <Input value={params.access_log?.path ?? '/dev/stdout'} disabled={!(params.access_log?.enabled ?? true) || undefined} onChange={(e) => patchNested('access_log', { path: e.target.value })} placeholder="/dev/stdout" />
                      <Input className="w-[96px] shrink-0" value={params.access_log?.format ?? 'main'} disabled={!(params.access_log?.enabled ?? true) || undefined} onChange={(e) => patchNested('access_log', { format: e.target.value })} placeholder="main" />
                    </div>
                  </FieldRow>
                  <FieldRow label="Error Log (Path / Level)">
                    <div className="flex items-center gap-1.5">
                      <Input value={params.error_log?.path ?? '/dev/stderr'} onChange={(e) => patchNested('error_log', { path: e.target.value })} placeholder="/dev/stderr" />
                      <div className="w-[104px] shrink-0">
                        <Select aria-label="Error Log 级别" value={params.error_log?.level ?? 'warn'} onValueChange={(v) => { if (v) patchNested('error_log', { level: v }) }} options={['debug', 'info', 'notice', 'warn', 'error', 'crit'].map((l) => ({ value: l, label: l }))} />
                      </div>
                    </div>
                  </FieldRow>
                </TwoCol>
                <FieldRow label="extraHttpConfig（全局 http {} 块扩展指令）">
                  <Textarea rows={3} value={params.extra_http_config ?? ''} onChange={(e) => patch('extra_http_config', e.target.value)} placeholder="# 例如：map $http_upgrade $connection_upgrade { ... }" className="font-mono text-footnote" />
                </FieldRow>
              </div>
            </Card>
          </div>
        )}
      </ReadonlyDisabled>
    </div>
  )
}
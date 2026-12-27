// Nginx 网关管理 API 客户端与 DTO 契约，对接 /api/k8s/nginx-gateway/* 13 个后端端点。
import { apiGet, apiSend } from './client'
import type { HelmReleaseSummary } from './k8s'

export type NginxGatewayTab = 'sites' | 'certs' | 'upstreams' | 'params' | 'rendered'

export interface NginxTLSSyncStatus {
  in_sync: boolean
  reload_pending: boolean
  auto_reload_enabled: boolean
  observed_fingerprint?: string
  current_fingerprint?: string
  pending_secrets?: string[]
  message?: string
}

export interface NginxGatewayInstanceSummary {
  cluster: string
  namespace: string
  release_name: string
  chart: string
  chart_version: string
  app_version: string
  revision: number
  status: string
  updated: string
  daemonset_name: string
  desired_pods: number
  ready_pods: number
  available_pods: number
  auto_reload_enabled: boolean
  service_type: string
  health_port: number
  site_count: number
  upstream_count: number
  tls_sync_status?: NginxTLSSyncStatus
  image?: string
  warnings?: string[]
}

export interface NginxLocationRule {
  id?: string
  path: string
  modifier: '' | '=' | '^~' | '~' | '~*' | string
  target_type: 'upstream' | 'proxy_url' | 'return' | string
  upstream_name?: string
  proxy_url?: string
  return_code?: number
  return_body?: string
  proxy_pass_path?: string
  proxy_set_headers?: Record<string, string>
  client_max_body_size?: string
  proxy_read_timeout?: string
  proxy_connect_timeout?: string
  proxy_send_timeout?: string
  websocket?: boolean
  buffering?: boolean
  extra_directives?: string
}

export interface NginxSiteEndpointPort {
  enabled: boolean
  port: number
  node_port?: number
  secret_name?: string
}

export interface NginxSiteConfig {
  name: string
  enabled: boolean
  default_locations: boolean
  server_names?: string[]
  http: NginxSiteEndpointPort
  https: NginxSiteEndpointPort
  force_https_redirect?: boolean
  hsts_enabled?: boolean
  hsts_max_age?: number
  hsts_include_subdomains?: boolean
  locations: NginxLocationRule[]
  custom_extra_config?: string
  raw_extra_config?: string
  managed_block_drifted?: boolean
}

export interface NginxUpstreamKeepalive { connections: number; requests?: number; timeout?: string }

export interface NginxUpstreamConfig {
  name: string
  service: string
  namespace: string
  port: number
  selector?: string
  zone_size?: string
  lb_method?: 'round_robin' | 'least_conn' | 'ip_hash' | string
  max_fails?: number
  fail_timeout?: string
  keepalive?: NginxUpstreamKeepalive
}

export interface NginxGlobalParams {
  health_port: number
  service_type: 'NodePort' | 'LoadBalancer' | 'ClusterIP' | string
  worker?: { processes?: string | number; connections?: number; rlimit_nofile?: number; shutdown_timeout?: string }
  client?: { max_body_size?: string; header_buffer_size?: string; large_client_header_buffers?: string; body_timeout?: string; header_timeout?: string; keepalive_timeout?: string; keepalive_requests?: number }
  proxy?: { connect_timeout?: string; send_timeout?: string; read_timeout?: string; buffering?: boolean; buffer_size?: string; buffers?: string; busy_buffers_size?: string; next_upstream?: string }
  gzip?: { enabled?: boolean; min_length?: number; comp_level?: number; types?: string }
  ssl?: { protocols?: string; ciphers?: string; prefer_server_ciphers?: boolean; session_cache?: string; session_timeout?: string; session_tickets?: boolean }
  open_file_cache?: { enabled?: boolean; max?: number; inactive?: string; valid?: string; min_uses?: number; errors?: boolean }
  access_log?: { enabled?: boolean; format?: string; path?: string }
  error_log?: { level?: string; path?: string }
  resolver?: { enabled?: boolean; addresses?: string[]; valid?: string; timeout?: string; ipv6?: boolean }
  otel?: { enabled?: boolean; endpoint?: string; service_name?: string; ratio?: number }
  upstream_defaults?: { zone_size?: string; max_fails?: number; fail_timeout?: string; keepalive_connections?: number; keepalive_requests?: number; keepalive_timeout?: string }
  resources_nginx?: { requests_cpu?: string; requests_memory?: string; limits_cpu?: string; limits_memory?: string }
  extra_http_config?: string
}

export interface NginxGatewayConfigSpec { sites: NginxSiteConfig[]; upstreams: NginxUpstreamConfig[]; params: NginxGlobalParams }

export interface NginxGatewayDetail {
  summary: NginxGatewayInstanceSummary
  config: NginxGatewayConfigSpec
  values_yaml: string
  default_values_yaml?: string
  rendered_nginx_conf: string
  rendered_default_conf: string
  rendered_manifest?: string
  tls_sync_status: NginxTLSSyncStatus
  drift_warnings?: string[]
  can_write?: boolean
  chart_default_locations?: Record<string, ChartDefaultLocation[]>
  chart_default_locations_error?: string
  chart_default_locations_warnings?: string[]
}

export interface ChartDefaultLocation { rule: NginxLocationRule; raw: string }

export interface NginxPreflightItem { name: string; status: 'pass' | 'warn' | 'fail' | string; message: string; category?: string }

export interface NginxGatewayPreviewRequest {
  cluster?: string; namespace: string; release_name: string
  mode: 'structured' | 'raw_values'
  config?: NginxGatewayConfigSpec; values_yaml?: string; expected_revision?: number; skip_sandbox_test?: boolean
}

export interface NginxGatewayPreviewResponse {
  values_diff: string; nginx_conf_diff: string; default_conf_diff: string; manifest_diff?: string
  effective_values_yaml: string; rendered_nginx_conf?: string; rendered_default_conf?: string
  preflight_checks: NginxPreflightItem[]; drift_warnings?: string[]; sandbox_nginx_test?: NginxPreflightItem; can_apply: boolean
}

export interface NginxGatewayApplyRequest extends NginxGatewayPreviewRequest { reload_daemonset?: boolean }
export interface NginxGatewayApplyResponse { revision: number; status: string; reloaded: boolean; warnings?: string[] }
export interface NginxGatewayRollbackRequest { cluster?: string; namespace: string; release_name: string; revision: number; expected_revision?: number }
export interface NginxGatewayReloadResponse { restarted_at: string; tls_fingerprint?: string; daemonset_name?: string }

export interface NginxCertX509Info {
  subject_cn: string; dns_names: string[]; ip_sans: string[]; issuer_cn: string; issuer_org?: string[]
  serial_number: string; sha256_fingerprint: string; key_algorithm: string; key_bits: number
  not_before: string; not_after: string; days_remaining: number
  status: 'valid' | 'expiring_soon' | 'critical' | 'expired' | 'invalid' | string
  chain_length: number; is_self_signed?: boolean
}

export interface NginxCertSiteBinding { release_name: string; namespace: string; site_name: string; port?: number; node_port?: number }

export interface NginxCertSummary {
  secret_name: string; namespace: string; cluster?: string; exists: boolean
  source: 'cert_manager' | 'manual' | string; auto_renew: boolean
  cert_manager_name?: string; issuer_name?: string; issuer_kind?: string
  renew_before?: string; renewal_time?: string; ready?: boolean; ready_message?: string
  x509?: NginxCertX509Info | null
  status: 'valid' | 'expiring_soon' | 'critical' | 'expired' | 'invalid' | 'issuing' | string
  bound_sites: NginxCertSiteBinding[]; reload_pending?: boolean; updated_at?: string; validation_error?: string
}

export interface NginxCertListResp { items: NginxCertSummary[]; cert_manager_installed: boolean; scope: 'namespace' | 'all' | string; total: number }
export interface NginxCertIssuerOption { name: string; kind: 'ClusterIssuer' | 'Issuer' | string; namespace?: string; ready: boolean; message?: string; issuer_type?: string }
export interface NginxCertIssuersResp { cert_manager_installed: boolean; items: NginxCertIssuerOption[] }

export interface NginxCertUpsertRequest {
  cluster?: string; namespace: string; secret_name: string; mode: 'upload' | 'cert_manager' | 'self_signed'
  cert_pem?: string; key_pem?: string; common_name?: string; dns_names?: string[]; ip_sans?: string[]
  validity_days?: number; issuer_name?: string; issuer_kind?: 'ClusterIssuer' | 'Issuer' | string
  cert_manager_name?: string; duration?: string; renew_before?: string; reload_after?: boolean
}

export interface NginxCertUpsertResponse { secret_name: string; namespace: string; mode: string; cert_manager_name?: string; reloaded_releases?: string[]; reload_errors?: string[]; cert?: NginxCertSummary }

export const getNginxGatewayInstances = (cluster?: string) => apiGet<NginxGatewayInstanceSummary[]>('/nginx-gateway/instances', { cluster })
export const getNginxGatewayDetail = (params: { cluster?: string; namespace: string; release_name: string }) => apiGet<NginxGatewayDetail>('/nginx-gateway/detail', params)
export const previewNginxGatewayConfig = (req: NginxGatewayPreviewRequest) => apiSend<NginxGatewayPreviewResponse>('POST', '/nginx-gateway/preview', req)
export const applyNginxGatewayConfig = (req: NginxGatewayApplyRequest) => apiSend<NginxGatewayApplyResponse>('POST', '/nginx-gateway/apply', req)
export const getNginxGatewayHistory = (params: { cluster?: string; namespace: string; release_name: string }) => apiGet<HelmReleaseSummary[]>('/nginx-gateway/history', params)
export const rollbackNginxGateway = (req: NginxGatewayRollbackRequest) => apiSend<NginxGatewayApplyResponse>('POST', '/nginx-gateway/rollback', req)
export const reloadNginxGatewayDaemonSet = (req: { cluster?: string; namespace: string; release_name: string }) => apiSend<NginxGatewayReloadResponse>('POST', '/nginx-gateway/reload', req)
export const setNginxGatewayAutoReload = (req: { cluster?: string; namespace: string; release_name: string; enabled: boolean }) => apiSend<{ enabled: boolean }>('PUT', '/nginx-gateway/auto-reload', req)
export const getNginxGatewayCertificates = (params: { cluster?: string; namespace?: string; scope?: 'namespace' | 'all' }) => apiGet<NginxCertListResp>('/nginx-gateway/certificates', params)
export const getNginxGatewayCertIssuers = (params: { cluster?: string; namespace: string }) => apiGet<NginxCertIssuersResp>('/nginx-gateway/cert-issuers', params)
export const upsertNginxGatewayCertificate = (req: NginxCertUpsertRequest) => apiSend<NginxCertUpsertResponse>('POST', '/nginx-gateway/certificates', req)
export const renewNginxGatewayCertificate = (req: { cluster?: string; namespace: string; name: string }) => apiSend<{ name: string; namespace: string; renewed: boolean }>('POST', '/nginx-gateway/certificates/renew', req)
export const deleteNginxGatewayCertificate = (req: { cluster?: string; namespace: string; secret_name: string; delete_cr?: boolean }) => apiSend<{ secret_name: string; namespace: string; deleted: boolean }>('DELETE', '/nginx-gateway/certificates', req)

export function formatSitePortsSummary(site: NginxSiteConfig, serviceType?: string): string {
  const parts: string[] = []
  const isNodePort = serviceType === 'NodePort'
  if (site.http?.enabled) parts.push(`HTTP :${site.http.port}${isNodePort && site.http.node_port ? ` (NP ${site.http.node_port})` : ''}`)
  if (site.https?.enabled) parts.push(`HTTPS :${site.https.port}${isNodePort && site.https.node_port ? ` (NP ${site.https.node_port})` : ''}`)
  return parts.length > 0 ? parts.join(' · ') : '未启用监听端口'
}

export function locationKey(rule: Pick<NginxLocationRule, 'modifier' | 'path'>): string {
  return `${rule.modifier}::${rule.path}`
}

// 无损接管：仅当完整 Chart 默认模板存在时才关闭 default_locations，并将模板中不存在的规则
// 按 modifier + path 去重后追加到现有规则之后（同键已有规则优先、顺序与 custom_extra_config 不变）；
// 模板缺失或为空时必须原样返回 site，不得关闭开关或注入任何硬编码默认规则。
export function materializeDefaultLocations(site: NginxSiteConfig, chartDefaults?: ChartDefaultLocation[]): NginxSiteConfig {
  const defaults = chartDefaults ?? []
  if (defaults.length === 0) return site
  const existing = new Set((site.locations ?? []).map(locationKey))
  const next = [...(site.locations ?? [])]
  for (const item of defaults) {
    const rule = item?.rule
    if (!rule || existing.has(locationKey(rule))) continue
    existing.add(locationKey(rule))
    next.push({ ...rule })
  }
  return { ...site, default_locations: false, locations: next }
}

export function isGatewayConfigDirty(base: NginxGatewayConfigSpec | null | undefined, draft: NginxGatewayConfigSpec | null | undefined): boolean {
  if (!base || !draft) return false
  return JSON.stringify(base) !== JSON.stringify(draft)
}

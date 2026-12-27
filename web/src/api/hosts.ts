import { apiGet, apiSend } from './client'
import { authHeaders, redirectOnUnauthorized, withAuthTicket } from './auth'

export interface HostSystemInfo {
  os_name?: string
  kernel?: string
  arch?: string
  hostname?: string
  cpu_cores?: number
  cpu_usage_pct?: number
  mem_total_bytes?: number
  mem_used_bytes?: number
  mem_usage_pct?: number
  disk_total_bytes?: number
  disk_used_bytes?: number
  disk_usage_pct?: number
  uptime_seconds?: number
}

export interface HostAsset {
  id: string
  name: string
  ip: string
  port: number
  group: string
  tags?: string[]
  description?: string
  k8s_node_name?: string
  cluster_name?: string
  sensitivity?: 'standard' | 'control_plane' | string
  readonly_credential_id?: string
  auth_mode: 'credential' | 'inline'
  credential_id?: string
  credential_name?: string
  username?: string
  auth_type?: 'password' | 'private_key'
  password?: string
  private_key?: string
  passphrase?: string
  has_secret: boolean
  status: 'online' | 'offline' | 'auth_failed' | 'unknown'
  last_checked_at?: string
  latency_ms?: number
  error_msg?: string
  system_info: HostSystemInfo
  created_at: string
  updated_at: string
}

export interface HostListResponse {
  items: HostAsset[]
  credentials_count?: number
  active_sessions: number
  audit_total?: number
  high_risk_count?: number
}

export interface HostCredential {
  id: string
  name: string
  username: string
  auth_type: 'password' | 'private_key'
  password?: string
  private_key?: string
  passphrase?: string
  has_secret: boolean
  host_count?: number
  description?: string
  created_at: string
  updated_at: string
}

export interface HostQuickCommand {
  id: string
  name: string
  category: string
  command: string
  description?: string
  built_in?: boolean
  created_at: string
}

export interface SFTPFileEntry {
  name: string
  path: string
  is_dir: boolean
  size: number
  mode: string
  mod_time: string
}

export interface SFTPListResponse {
  path: string
  items: SFTPFileEntry[]
}

export interface SFTPReadResponse {
  path: string
  size: number
  truncated: boolean
  content: string
}

export interface HostAuditEntry {
  id: string
  ts: string
  user_id?: string
  actor: string
  actor_type?: string
  via_agent?: boolean
  session_id?: string
  turn_id?: string
  tool_use_id?: string
  client_ip?: string
  host_id: string
  host_name: string
  host_ip: string
  ssh_user: string
  action: string
  command: string
  risk_level: 'normal' | 'warning' | 'high_risk_blocked' | 'high_risk_confirmed'
  risk_tier?: string
  approval_mode?: string
  exit_code?: number
  duration_ms?: number
}

export interface HostAuditListResponse {
  total: number
  items: HostAuditEntry[]
  page: number
  page_size: number
}

// ===== 主机资产 API =====

export function listHosts(params?: { group?: string; status?: string; keyword?: string }): Promise<HostListResponse> {
  return apiGet<HostListResponse>('/hosts', params)
}

export function createHost(
  payload: Partial<HostAsset> & { auto_probe?: boolean; clone_from_host_id?: string },
): Promise<HostAsset> {
  return apiSend<HostAsset>('POST', '/hosts', payload)
}

export function updateHost(id: string, payload: Partial<HostAsset> & { auto_probe?: boolean }): Promise<HostAsset> {
  return apiSend<HostAsset>('PUT', `/hosts/${encodeURIComponent(id)}`, payload)
}

export function deleteHost(id: string): Promise<null> {
  return apiSend<null>('DELETE', `/hosts/${encodeURIComponent(id)}`)
}

export function probeHost(id: string): Promise<HostAsset> {
  return apiSend<HostAsset>('POST', `/hosts/${encodeURIComponent(id)}/probe`)
}

export function probeAllHosts(): Promise<{ items: HostAsset[] }> {
  return apiSend<{ items: HostAsset[] }>('POST', '/hosts/probe-all')
}

export function testHostConnection(payload: {
  host_id?: string
  ip: string
  port: number
  auth_mode: 'credential' | 'inline'
  credential_id?: string
  username?: string
  auth_type?: 'password' | 'private_key'
  password?: string
  private_key?: string
  passphrase?: string
}): Promise<{ latency_ms: number; system_info: HostSystemInfo }> {
  return apiSend<{ latency_ms: number; system_info: HostSystemInfo }>('POST', '/hosts/test-connection', payload)
}

export function importHostsFromK8sNodes(payload: {
  cluster?: string
  credential_id: string
  group?: string
  port?: number
  node_names?: string[]
  auto_probe?: boolean
}): Promise<{ count: number; items: HostAsset[] }> {
  return apiSend<{ count: number; items: HostAsset[] }>('POST', '/hosts/import-k8s', payload)
}

export function buildHostSshWsUrl(hostId: string, cols = 120, rows = 32): Promise<string> {
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:'
  const q = new URLSearchParams({
    host_id: hostId,
    cols: String(cols || 120),
    rows: String(rows || 32),
  })
  return withAuthTicket(`${proto}//${location.host}/ws/ssh?${q.toString()}`)
}

// ===== 托管凭据库 API =====

export function listHostCredentials(): Promise<{ items: HostCredential[] }> {
  return apiGet<{ items: HostCredential[] }>('/hosts/credentials')
}

export function createHostCredential(payload: Partial<HostCredential>): Promise<HostCredential> {
  return apiSend<HostCredential>('POST', '/hosts/credentials', payload)
}

export function updateHostCredential(id: string, payload: Partial<HostCredential>): Promise<HostCredential> {
  return apiSend<HostCredential>('PUT', `/hosts/credentials/${encodeURIComponent(id)}`, payload)
}

export function deleteHostCredential(id: string): Promise<null> {
  return apiSend<null>('DELETE', `/hosts/credentials/${encodeURIComponent(id)}`)
}

// ===== 快捷排障命令库 API =====

export function listQuickCommands(): Promise<{ items: HostQuickCommand[] }> {
  return apiGet<{ items: HostQuickCommand[] }>('/hosts/quick-commands')
}

export function createQuickCommand(payload: Partial<HostQuickCommand>): Promise<HostQuickCommand> {
  return apiSend<HostQuickCommand>('POST', '/hosts/quick-commands', payload)
}

export function updateQuickCommand(id: string, payload: Partial<HostQuickCommand>): Promise<HostQuickCommand> {
  return apiSend<HostQuickCommand>('PUT', `/hosts/quick-commands/${encodeURIComponent(id)}`, payload)
}

export function deleteQuickCommand(id: string): Promise<null> {
  return apiSend<null>('DELETE', `/hosts/quick-commands/${encodeURIComponent(id)}`)
}

// ===== SFTP 远程文件管理器 API =====

export function sftpListDir(hostId: string, dirPath: string): Promise<SFTPListResponse> {
  return apiGet<SFTPListResponse>(`/hosts/${encodeURIComponent(hostId)}/sftp/list`, { path: dirPath })
}

export function sftpReadFile(
  hostId: string,
  filePath: string,
  maxBytes?: number,
  tailLines?: number,
): Promise<SFTPReadResponse> {
  return apiGet<SFTPReadResponse>(`/hosts/${encodeURIComponent(hostId)}/sftp/read`, {
    path: filePath,
    max_bytes: maxBytes,
    tail_lines: tailLines,
  })
}

export function sftpWriteFile(hostId: string, filePath: string, content: string): Promise<null> {
  return apiSend<null>('POST', `/hosts/${encodeURIComponent(hostId)}/sftp/write`, {
    path: filePath,
    content,
  })
}

export async function sftpUploadFile(hostId: string, dirPath: string, file: File): Promise<{ path: string }> {
  const form = new FormData()
  form.append('path', dirPath)
  form.append('file', file)
  const resp = await fetch(`/api/k8s/hosts/${encodeURIComponent(hostId)}/sftp/upload`, {
    method: 'POST',
    headers: { ...authHeaders() },
    body: form,
  })
  if (!resp.ok) {
    redirectOnUnauthorized(resp.status)
    let errMsg = `上传失败 (${resp.status})`
    try {
      const json = (await resp.json()) as { msg?: string }
      if (json.msg) errMsg = json.msg
    } catch {
      // ignore
    }
    throw new Error(errMsg)
  }
  const body = (await resp.json()) as { data: { path: string } }
  return body.data
}

export function sftpDownloadUrl(hostId: string, filePath: string): Promise<string> {
  const q = new URLSearchParams({ path: filePath })
  return withAuthTicket(`/api/k8s/hosts/${encodeURIComponent(hostId)}/sftp/download?${q.toString()}`)
}

export function sftpMkdir(hostId: string, dirPath: string): Promise<null> {
  return apiSend<null>('POST', `/hosts/${encodeURIComponent(hostId)}/sftp/mkdir`, { path: dirPath })
}

export function sftpRename(hostId: string, oldPath: string, newPath: string): Promise<null> {
  return apiSend<null>('POST', `/hosts/${encodeURIComponent(hostId)}/sftp/rename`, {
    old_path: oldPath,
    new_path: newPath,
  })
}

export function sftpRemove(hostId: string, targetPath: string): Promise<null> {
  return apiSend<null>('DELETE', `/hosts/${encodeURIComponent(hostId)}/sftp/remove`, undefined, {
    path: targetPath,
  })
}

// ===== 命令审计日志 API =====

export function listHostAudit(params?: {
  keyword?: string
  host_id?: string
  actor?: string
  session_id?: string
  source?: string
  via_agent?: boolean
  risk_level?: string
  page?: number
  page_size?: number
}): Promise<HostAuditListResponse> {
  return apiGet<HostAuditListResponse>(
    '/hosts/audit',
    params
      ? {
          keyword: params.keyword,
          host_id: params.host_id,
          actor: params.actor,
          session_id: params.session_id,
          source: params.source,
          via_agent: params.via_agent === undefined ? undefined : params.via_agent ? 'true' : 'false',
          risk_level: params.risk_level,
          page: params.page,
          page_size: params.page_size,
        }
      : undefined,
  )
}

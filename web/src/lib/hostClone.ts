import type { HostAsset, HostCredential } from '../api/hosts.ts'

export type HostModalMode = 'create' | 'edit' | 'clone'

export interface HostFormDraft {
  name: string
  ip: string
  port: number
  group: string
  tags: string
  description: string
  clusterName?: string
  sensitivity?: 'standard' | 'control_plane'
  readonlyCredentialId?: string
  authMode: 'credential' | 'inline'
  credentialId: string
  username: string
  authType: 'password' | 'private_key'
}

export interface HostFormSaveInput extends HostFormDraft {
  password: string
  privateKey: string
  passphrase: string
  editingHostId?: string
  cloningHostId?: string
}

export function fmtGiB(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0.0'
  return (bytes / 2 ** 30).toFixed(1)
}

export function formatUptimeSeconds(seconds?: number): string {
  if (!seconds || seconds <= 0) return '—'
  const days = Math.floor(seconds / 86400)
  if (days >= 1) return `${days}d ${Math.floor((seconds % 86400) / 3600)}h`
  const hours = Math.floor(seconds / 3600)
  if (hours >= 1) return `${hours}h ${Math.floor((seconds % 3600) / 60)}m`
  return `${Math.max(1, Math.floor(seconds / 60))}m`
}

export function buildHostFormDraft(
  mode: HostModalMode,
  host: HostAsset | null | undefined,
  allCreds: readonly HostCredential[],
): HostFormDraft {
  if (!host || mode === 'create') {
    return {
      name: '',
      ip: '',
      port: 22,
      group: 'K8s 节点',
      tags: '',
      description: '',
      clusterName: '',
      sensitivity: 'standard',
      readonlyCredentialId: '',
      authMode: allCreds.length > 0 ? 'credential' : 'inline',
      credentialId: allCreds[0]?.id ?? '',
      username: 'root',
      authType: 'password',
    }
  }
  return {
    name: mode === 'clone' ? '' : host.name,
    ip: mode === 'clone' ? '' : host.ip,
    port: host.port || 22,
    group: host.group || '默认分组',
    tags: (host.tags ?? []).join(', '),
    description: host.description ?? '',
    clusterName: host.cluster_name ?? '',
    sensitivity: host.sensitivity === 'control_plane' ? 'control_plane' : 'standard',
    readonlyCredentialId: host.readonly_credential_id ?? '',
    authMode: host.auth_mode || 'credential',
    credentialId: host.credential_id ?? '',
    username: host.username || 'root',
    authType: host.auth_type || 'password',
  }
}

export function canInheritHostSecret(
  editingHost: HostAsset | null | undefined,
  cloningHost: HostAsset | null | undefined,
  authMode: 'credential' | 'inline',
): boolean {
  if (authMode !== 'inline') {
    return false
  }
  if (editingHost) {
    return true
  }
  return Boolean(cloningHost && cloningHost.auth_mode === 'inline' && cloningHost.has_secret)
}

export function buildHostSavePayload(
  input: HostFormSaveInput,
): Partial<HostAsset> & { clone_from_host_id?: string } {
  const tags = input.tags
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
  const ip = input.ip.trim()
  return {
    name: input.name.trim() || ip,
    ip,
    port: input.port || 22,
    group: input.group.trim() || '默认分组',
    tags,
    description: input.description.trim(),
    ...(input.clusterName !== undefined ? { cluster_name: input.clusterName.trim() } : {}),
    ...(input.sensitivity !== undefined ? { sensitivity: input.sensitivity } : {}),
    ...(input.readonlyCredentialId !== undefined ? { readonly_credential_id: input.readonlyCredentialId.trim() } : {}),
    auth_mode: input.authMode,
    credential_id: input.authMode === 'credential' ? input.credentialId : '',
    username: input.authMode === 'inline' ? input.username.trim() || 'root' : '',
    auth_type: input.authMode === 'inline' ? input.authType : undefined,
    password: input.authMode === 'inline' ? input.password : '',
    private_key: input.authMode === 'inline' ? input.privateKey : '',
    passphrase: input.authMode === 'inline' ? input.passphrase : '',
    clone_from_host_id: !input.editingHostId && input.cloningHostId ? input.cloningHostId : undefined,
  }
}

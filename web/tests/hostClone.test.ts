import test from 'node:test'
import assert from 'node:assert/strict'
import {
  buildHostFormDraft,
  buildHostSavePayload,
  canInheritHostSecret,
  fmtGiB,
  formatUptimeSeconds,
} from '../src/lib/hostClone.ts'
import type { HostAsset, HostCredential } from '../src/api/hosts.ts'

const creds: HostCredential[] = [
  {
    id: 'cred-1',
    name: 'prod-default',
    username: 'ops',
    auth_type: 'password',
    has_secret: true,
    created_at: '',
    updated_at: '',
  },
]

const sampleHost: HostAsset = {
  id: 'host-1',
  name: 'worker-01',
  ip: '192.168.1.101',
  port: 2222,
  group: '生产 K8s 节点',
  tags: ['prod', 'gpu'],
  description: 'GPU 推理节点',
  auth_mode: 'inline',
  username: 'ubuntu',
  auth_type: 'private_key',
  has_secret: true,
  status: 'online',
  system_info: {},
  created_at: '',
  updated_at: '',
}

test('buildHostFormDraft clears ip and name in clone mode while preserving SSH config', () => {
  const draft = buildHostFormDraft('clone', sampleHost, creds)
  assert.equal(draft.ip, '')
  assert.equal(draft.name, '')
  assert.equal(draft.port, 2222)
  assert.equal(draft.group, '生产 K8s 节点')
  assert.equal(draft.tags, 'prod, gpu')
  assert.equal(draft.description, 'GPU 推理节点')
  assert.equal(draft.authMode, 'inline')
  assert.equal(draft.username, 'ubuntu')
  assert.equal(draft.authType, 'private_key')
})

test('buildHostFormDraft preserves ip and name in edit mode', () => {
  const draft = buildHostFormDraft('edit', sampleHost, creds)
  assert.equal(draft.ip, '192.168.1.101')
  assert.equal(draft.name, 'worker-01')
  assert.equal(draft.port, 2222)
})

test('canInheritHostSecret returns true only when editing or cloning inline host with secret', () => {
  assert.equal(canInheritHostSecret(null, sampleHost, 'inline'), true)
  assert.equal(canInheritHostSecret(null, sampleHost, 'credential'), false)
  assert.equal(canInheritHostSecret(null, { ...sampleHost, has_secret: false }, 'inline'), false)
  assert.equal(canInheritHostSecret(null, { ...sampleHost, auth_mode: 'credential' }, 'inline'), false)
  assert.equal(canInheritHostSecret(sampleHost, null, 'inline'), true)
  assert.equal(canInheritHostSecret(null, null, 'inline'), false)
})

test('buildHostSavePayload attaches clone_from_host_id only on clone create and formats units', () => {
  const clonePayload = buildHostSavePayload({
    name: '',
    ip: '192.168.1.102',
    port: 2222,
    group: 'prod',
    tags: 'a, b',
    description: 'cloned',
    authMode: 'inline',
    credentialId: '',
    username: 'ubuntu',
    authType: 'password',
    password: '',
    privateKey: '',
    passphrase: '',
    cloningHostId: 'host-1',
  })
  assert.equal(clonePayload.name, '192.168.1.102')
  assert.deepEqual(clonePayload.tags, ['a', 'b'])
  assert.equal(clonePayload.clone_from_host_id, 'host-1')

  const editPayload = buildHostSavePayload({
    name: 'worker-01',
    ip: '192.168.1.101',
    port: 2222,
    group: 'prod',
    tags: '',
    description: '',
    authMode: 'inline',
    credentialId: '',
    username: 'ubuntu',
    authType: 'password',
    password: '',
    privateKey: '',
    passphrase: '',
    editingHostId: 'host-1',
    cloningHostId: 'host-1',
  })
  assert.equal(editPayload.clone_from_host_id, undefined)
  assert.equal(fmtGiB(1024 ** 3), '1.0')
  assert.equal(formatUptimeSeconds(90000), '1d 1h')
})

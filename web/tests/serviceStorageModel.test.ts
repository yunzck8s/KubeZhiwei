import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { externalIpText, portsText, svcTypeTone } from '../src/views/services/serviceModel.ts'
import { pvVolumeSourceSummary } from '../src/views/storage/storageModel.ts'
import { dumpYaml, yamlDraftError } from '../src/lib/yamlDraft.ts'
import { formatDateTimeWithAge } from '../src/lib/format.ts'

// R4-B1a 审查 S4：Services / Storage 抽出的纯函数（原先没有单测）
describe('serviceModel', () => {
  it('portsText joins ports with nodePort and protocol, "—" when empty', () => {
    assert.equal(portsText({ spec: { ports: [{ port: 80 }, { port: 443, nodePort: 30443, protocol: 'UDP' }] } }), '80/TCP, 443:30443/UDP')
    assert.equal(portsText({ spec: { ports: [] } }), '—')
    assert.equal(portsText({}), '—')
  })

  it('externalIpText prefers load balancer, then externalIPs, then a placeholder by type', () => {
    assert.equal(externalIpText({ status: { loadBalancer: { ingress: [{ ip: '1.1.1.1' }, { hostname: 'lb.example.com' }] } } }), '1.1.1.1, lb.example.com')
    assert.equal(externalIpText({ spec: { externalIPs: ['2.2.2.2'] } }), '2.2.2.2')
    assert.equal(externalIpText({ spec: { type: 'LoadBalancer' } }), '<pending>')
    assert.equal(externalIpText({ spec: { type: 'ClusterIP' } }), '<none>')
  })

  it('svcTypeTone maps LoadBalancer / NodePort / others', () => {
    assert.equal(svcTypeTone('LoadBalancer'), 'info')
    assert.equal(svcTypeTone('NodePort'), 'warning')
    assert.equal(svcTypeTone('ClusterIP'), 'neutral')
    assert.equal(svcTypeTone(undefined), 'neutral')
  })
})

describe('storageModel', () => {
  it('pvVolumeSourceSummary picks the first known volume source', () => {
    assert.equal(pvVolumeSourceSummary(null), '—')
    assert.equal(pvVolumeSourceSummary({ spec: { hostPath: { path: '/data', type: 'Directory' } } }), 'HostPath: /data (Directory)')
    assert.equal(pvVolumeSourceSummary({ spec: { csi: { driver: 'd.example.com', volumeHandle: 'vol-1' } } }), 'CSI: d.example.com (vol-1)')
    assert.equal(pvVolumeSourceSummary({ spec: { nfs: { server: '10.0.0.5' } } }), 'NFS: 10.0.0.5:/')
    assert.equal(pvVolumeSourceSummary({ spec: { local: { path: '/mnt/d' } } }), 'Local: /mnt/d')
    assert.equal(pvVolumeSourceSummary({ spec: {} }), '其他卷源（详见 YAML）')
  })
})

describe('yamlDraft', () => {
  it('yamlDraftError accepts a mapping and rejects empty, scalar and broken YAML', () => {
    assert.equal(yamlDraftError('a: 1\n'), null)
    assert.ok(yamlDraftError(''), 'empty draft is rejected (message depends on the js-yaml version)')
    assert.equal(yamlDraftError('null'), 'YAML 内容无效')
    assert.equal(yamlDraftError('just a string'), 'YAML 内容无效')
    assert.match(yamlDraftError('a: [1, 2\nb: : :') ?? '', /^YAML 解析失败：/)
  })

  it('dumpYaml round-trips an object', () => {
    assert.equal(dumpYaml({ a: 1 }), 'a: 1\n')
  })
})

describe('formatDateTimeWithAge', () => {
  it('returns "—" for empty values and appends the age for real timestamps', () => {
    assert.equal(formatDateTimeWithAge(undefined), '—')
    assert.equal(formatDateTimeWithAge(''), '—')
    assert.match(formatDateTimeWithAge(new Date(Date.now() - 3 * 86400000).toISOString()), /^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}（.+前）$/)
  })
})

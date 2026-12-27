import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  buildCrDetailPath,
  buildKindMonogram,
  CLUSTER_SCOPE_SENTINEL,
  crStatusDotProps,
  decodeCrNsScope,
  encodeCrNsScope,
  resolveCrdBrand,
  resolveCrdSummaryBrand,
} from '../src/lib/crdBrand.ts'

describe('crdBrand', () => {
  it('recognizes flagship cloud-native and middleware ecosystems', () => {
    const cases = [
      { group: 'operator.victoriametrics.com', kind: 'VMRule', brandKey: 'victoriametrics', ecosystem: 'observability' },
      { group: 'cilium.io', kind: 'CiliumNetworkPolicy', brandKey: 'cilium', ecosystem: 'networking' },
      { group: 'monitoring.coreos.com', kind: 'PrometheusRule', brandKey: 'prometheus', ecosystem: 'observability' },
      { group: 'cert-manager.io', kind: 'Certificate', brandKey: 'cert-manager', ecosystem: 'security' },
      { group: 'networking.istio.io', kind: 'VirtualService', brandKey: 'istio', ecosystem: 'networking' },
      { group: 'argoproj.io', kind: 'Application', brandKey: 'argo', ecosystem: 'delivery' },
      { group: 'clickhouse.altinity.com', kind: 'ClickHouseInstallation', brandKey: 'clickhouse', ecosystem: 'middleware' },
      { group: 'gateway.networking.k8s.io', kind: 'HTTPRoute', brandKey: 'gateway-api', ecosystem: 'networking' },
      { group: 'ceph.rook.io', kind: 'CephCluster', brandKey: 'rook-ceph', ecosystem: 'storage' },
    ]
    for (const c of cases) {
      const meta = resolveCrdBrand({ group: c.group, kind: c.kind })
      assert.equal(meta.brandKey, c.brandKey)
      assert.equal(meta.ecosystem, c.ecosystem)
      assert.ok(meta.accentVar.startsWith('var(--cds-'))
      assert.ok(meta.bgTintVar.startsWith('var(--cds-tint-'))
    }
  })

  it('produces deterministic monogram and valid CDS tokens for unknown custom CRDs', () => {
    const a = resolveCrdBrand({ group: 'apps.internal.corp', kind: 'EdgeGatewayPipeline' })
    const b = resolveCrdBrand({ group: 'apps.internal.corp', kind: 'EdgeGatewayPipeline' })
    assert.deepEqual(a, b)
    assert.equal(a.brandKey, 'custom')
    assert.equal(a.ecosystem, 'custom')
    assert.equal(a.monogram, 'EG')
    assert.equal(buildKindMonogram('Foo'), 'FO')
    assert.ok(/^var\(--cds-[a-z-]+\)$/.test(a.accentVar))
    assert.ok(/^var\(--cds-tint-[a-z-]+\)$/.test(a.bgTintVar))
  })

  it('provides consistent scope encoding, route building, status dot mapping, and summary brand resolution', () => {
    assert.equal(encodeCrNsScope(''), CLUSTER_SCOPE_SENTINEL)
    assert.equal(encodeCrNsScope('monitoring'), 'monitoring')
    assert.equal(decodeCrNsScope(CLUSTER_SCOPE_SENTINEL), '')
    assert.equal(decodeCrNsScope('prod'), 'prod')
    assert.equal(
      buildCrDetailPath('vmrules.operator.victoriametrics.com', '', 'cluster-rule'),
      '/crds/vmrules.operator.victoriametrics.com/_cluster/cluster-rule',
    )
    assert.equal(
      buildCrDetailPath('vmrules.operator.victoriametrics.com', 'prod', 'app-rule'),
      '/crds/vmrules.operator.victoriametrics.com/prod/app-rule',
    )
    assert.deepEqual(crStatusDotProps('ok'), { kind: 'ready' })
    assert.deepEqual(crStatusDotProps('err'), { kind: 'error' })
    assert.deepEqual(crStatusDotProps('warn'), { kind: 'running', color: 'var(--cds-warning)' })
    const summaryBrand = resolveCrdSummaryBrand({ group: 'cilium.io', kind: 'CiliumNetworkPolicy' })
    assert.equal(summaryBrand.brandKey, 'cilium')
  })
})

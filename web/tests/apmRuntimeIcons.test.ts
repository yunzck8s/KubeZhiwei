import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import type { CorootApplicationItem, CorootMapEdge, CorootMapNode } from '../src/api/coroot.ts'
import {
  filterAndSortApplications,
  groupApplicationsByNamespace,
  resolveApplicationScope,
  resolveApplicationTier,
  resolveTechSpec,
  sortMicroTopologyPeers,
  summarizeApplicationScopes,
} from '../src/views/apm/apmModel.ts'
import type { RuntimeIconKey } from '../src/views/apm/apmModel.ts'

const CANONICAL_33_KEYS: readonly RuntimeIconKey[] = [
  'java',
  'go',
  'python',
  'nodejs',
  'rust',
  'dotnet',
  'php',
  'ruby',
  'nginx',
  'haproxy',
  'envoy',
  'traefik',
  'mysql',
  'postgres',
  'redis',
  'valkey',
  'memcached',
  'mongodb',
  'clickhouse',
  'influxdb',
  'elasticsearch',
  'minio',
  'kafka',
  'rabbitmq',
  'nats',
  'nacos',
  'etcd',
  'prometheus',
  'grafana',
  'victoriametrics',
  'victorialogs',
  'coroot',
  'kubernetes',
  'docker',
  'systemd',
  'external',
]

describe('resolveTechSpec exact canonical & word-boundary matching (#9b)', () => {
  it('prevents bare substring collisions (mongodb, argocd, node-exporter, upgrade, django, cargo)', () => {
    const mongo = resolveTechSpec({ name: 'mongodb-primary', icon: 'service' })
    assert.equal(mongo.iconKey, 'mongodb')
    assert.notEqual(mongo.short, 'GO')

    const argocd = resolveTechSpec({ name: 'argocd-repo-server', kind: 'Deployment' })
    assert.notEqual(argocd.iconKey, 'go')
    assert.notEqual(argocd.short, 'GO')

    const nodeExporter = resolveTechSpec({ name: 'node-exporter', kind: 'DaemonSet' })
    assert.notEqual(nodeExporter.iconKey, 'nodejs')
    assert.notEqual(nodeExporter.short, 'JS')

    const nodeProblem = resolveTechSpec({ name: 'node-problem-detector', kind: 'DaemonSet' })
    assert.notEqual(nodeProblem.iconKey, 'nodejs')

    const corootNodeAgent = resolveTechSpec({ name: 'coroot-node-agent', kind: 'DaemonSet' })
    assert.equal(corootNodeAgent.iconKey, 'coroot')

    const upgrade = resolveTechSpec({ name: 'upgrade-controller', kind: 'Deployment' })
    assert.equal(upgrade.iconKey, 'k8s')
    assert.notEqual(upgrade.iconKey, 'postgres')
    assert.notEqual(upgrade.short, 'PG')

    const django = resolveTechSpec({ name: 'django-portal' })
    assert.equal(django.iconKey, 'python')

    const cargo = resolveTechSpec({ name: 'cargo-worker' })
    assert.equal(cargo.iconKey, 'rust')
  })

  it('resolves all 33 canonical keys and common aliases accurately', () => {
    for (const key of CANONICAL_33_KEYS) {
      const resolved = resolveTechSpec({ icon: key })
      assert.equal(resolved.iconKey, key, `expected canonical key ${key}`)
    }

    assert.equal(resolveTechSpec({ runtimeKind: 'golang' }).iconKey, 'go')
    assert.equal(resolveTechSpec({ techName: 'Java (Spring Boot)', icon: 'service' }).iconKey, 'java')
    assert.equal(resolveTechSpec({ icon: 'victoria-metrics' }).iconKey, 'victoriametrics')
    assert.equal(resolveTechSpec({ name: 'vmagent-k8s' }).iconKey, 'victoriametrics')
    assert.equal(resolveTechSpec({ icon: 'victoria-logs' }).iconKey, 'victorialogs')
    assert.equal(resolveTechSpec({ name: 'valkey-cluster' }).iconKey, 'valkey')
    assert.equal(resolveTechSpec({ name: 'pg-primary' }).iconKey, 'postgres')
    assert.equal(resolveTechSpec({ name: 'nacos-server' }).iconKey, 'nacos')
    assert.equal(resolveTechSpec({ runtimeKind: 'nodejs' }).iconKey, 'nodejs')
    assert.equal(resolveTechSpec({ icon: 'node' }).iconKey, 'nodejs')
    assert.equal(resolveTechSpec({ kind: 'HostService', name: 'crond' }).iconKey, 'systemd')
    assert.equal(resolveTechSpec({ external: true, name: 'api.example.com' }).iconKey, 'external')
    assert.equal(resolveTechSpec({ name: 'rustfs-store' }).iconKey, 'minio')
    assert.equal(resolveTechSpec({ name: 'memcached-0' }).iconKey, 'memcached')
    assert.equal(resolveTechSpec({ name: 'nats-broker' }).iconKey, 'nats')
  })

  it('verifies RuntimeIcons.tsx implements all 33+1 offline SVGs with zero external URLs', () => {
    const apmDir = new URL('../src/views/apm', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
    const iconsSrc = readFileSync(join(apmDir, 'RuntimeIcons.tsx'), 'utf8')
    const badgeSrc = readFileSync(join(apmDir, 'TechIconBadge.tsx'), 'utf8')

    for (const key of [...CANONICAL_33_KEYS, 'k8s'] as const) {
      assert.ok(iconsSrc.includes(`case '${key}':`), `RuntimeIcons.tsx missing SVG case for ${key}`)
    }
    assert.equal(/https?:\/\//i.test(iconsSrc), false, 'RuntimeIcons.tsx must not reference external URLs')
    assert.equal(/https?:\/\//i.test(badgeSrc), false, 'TechIconBadge.tsx must not reference external URLs')
  })
})

describe('Application Overview hierarchical scopes, grouping & micro-topology sorting (#2)', () => {
  const emptyCell = { value: '', status: 'unknown' as const, chart: [] }
  const baseMetrics = {
    instances: emptyCell,
    latency: emptyCell,
    errors: emptyCell,
    upstreams: emptyCell,
    restarts: emptyCell,
    cpu: emptyCell,
    memory: emptyCell,
    diskIoLoad: emptyCell,
    diskUsage: emptyCell,
    network: emptyCell,
    dns: emptyCell,
    logs: emptyCell,
  }

  function makeApp(overrides: Partial<CorootApplicationItem>): CorootApplicationItem {
    return {
      id: 'app-id',
      name: 'app-name',
      namespace: 'prod',
      kind: 'Deployment',
      cluster: 'prod-cluster',
      category: 'application',
      status: 'ok',
      external: false,
      techType: { name: 'go', icon: 'go', report: '', status: 'ok' },
      labels: {},
      metrics: baseMetrics,
      hasLogErrors: false,
      needsIntegration: false,
      ...overrides,
    }
  }

  it('partitions applications cleanly into business, middleware, external, infra, host scopes', () => {
    const apps: CorootApplicationItem[] = [
      makeApp({ id: '1', name: 'order-api', tier: 'application', category: 'application' }),
      makeApp({ id: '2', name: 'api-gateway', tier: 'ingress', category: 'application' }),
      makeApp({ id: '3', name: 'redis-cache', tier: 'datastore', category: 'application', techType: { name: 'redis', icon: 'redis', report: '', status: 'ok' } }),
      makeApp({ id: '4', name: 'kafka-broker', tier: 'messaging', category: 'application', techType: { name: 'kafka', icon: 'kafka', report: '', status: 'ok' } }),
      makeApp({ id: '5', name: '10.0.0.9:3306', namespace: '', kind: 'ExternalService', category: 'external', tier: 'external', external: true }),
      makeApp({ id: '6', name: 'vmagent', namespace: 'vmks', category: 'monitoring', tier: 'infra' }),
      makeApp({ id: '7', name: 'coredns', namespace: 'kube-system', category: 'control-plane', tier: 'infra' }),
      makeApp({ id: '8', name: 'crond', namespace: '', kind: 'HostService', category: 'host-system', source_kind: 'host' }),
    ]

    assert.equal(resolveApplicationScope(apps[0]), 'business')
    assert.equal(resolveApplicationScope(apps[1]), 'business')
    assert.equal(resolveApplicationScope(apps[2]), 'middleware')
    assert.equal(resolveApplicationScope(apps[3]), 'middleware')
    assert.equal(resolveApplicationScope(apps[4]), 'external')
    assert.equal(resolveApplicationScope(apps[5]), 'infra')
    assert.equal(resolveApplicationScope(apps[6]), 'infra')
    assert.equal(resolveApplicationScope(apps[7]), 'host')

    assert.equal(resolveApplicationTier(apps[1]), 'ingress')
    assert.equal(resolveApplicationTier(apps[2]), 'datastore')
    assert.equal(resolveApplicationTier(apps[3]), 'messaging')

    const counts = summarizeApplicationScopes(apps)
    assert.deepEqual(counts, {
      business: 2,
      middleware: 2,
      external: 1,
      infra: 2,
      host: 1,
      all: 8,
    })

    const bizOnly = filterAndSortApplications({
      items: apps,
      search: '',
      statusFilter: 'all',
      categoryFilter: 'all',
      scopeFilter: 'business',
      namespaceFilter: '',
    })
    assert.deepEqual(bizOnly.map((a) => a.name), ['api-gateway', 'order-api'])
  })

  it('groups applications by namespace with critical namespaces sorted first', () => {
    const apps: CorootApplicationItem[] = [
      makeApp({ id: '1', name: 'alpha', namespace: 'ns-alpha', status: 'ok' }),
      makeApp({ id: '2', name: 'beta', namespace: 'ns-zeta', status: 'critical' }),
      makeApp({ id: '3', name: 'gamma', namespace: 'ns-alpha', status: 'warning' }),
    ]
    const groups = groupApplicationsByNamespace(apps)
    assert.equal(groups.length, 2)
    assert.equal(groups[0].label, 'ns-zeta')
    assert.equal(groups[0].critical, 1)
    assert.equal(groups[1].label, 'ns-alpha')
    assert.equal(groups[1].warning, 1)
    assert.equal(groups[1].items.length, 2)
  })

  it('sorts micro-topology peers by abnormal status first, then RPS/bytes descending', () => {
    const baseNode: CorootMapNode = {
      id: 'n',
      name: 'n',
      namespace: 'prod',
      kind: 'Deployment',
      cluster: 'c1',
      category: 'application',
      status: 'ok',
      icon: 'go',
      external: false,
      custom: false,
      tierHint: 'application',
      labels: {},
      indicators: [],
    }
    const baseEdge: CorootMapEdge = {
      id: 'e',
      source: 'src',
      target: 'dst',
      status: 'ok',
      weight: 1,
    }
    const peers: Array<{ node: CorootMapNode; edge: CorootMapEdge }> = [
      { node: { ...baseNode, id: 'ok-low', name: 'ok-low' }, edge: { ...baseEdge, id: 'e1', rps: 5 } },
      { node: { ...baseNode, id: 'ok-high', name: 'ok-high' }, edge: { ...baseEdge, id: 'e2', rps: 120 } },
      { node: { ...baseNode, id: 'crit', name: 'crit', status: 'critical' }, edge: { ...baseEdge, id: 'e3', status: 'critical', rps: 2 } },
      { node: { ...baseNode, id: 'warn', name: 'warn' }, edge: { ...baseEdge, id: 'e4', status: 'warning', rps: 10 } },
    ]
    const sorted = sortMicroTopologyPeers(peers)
    assert.deepEqual(
      sorted.map((p) => p.node.id),
      ['crit', 'warn', 'ok-high', 'ok-low'],
    )
  })
})

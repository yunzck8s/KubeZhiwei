import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  ALL_DOMAINS_KEY,
  buildSlaJumpSearch,
  canJumpToSla,
  isServiceSlaAlert,
  parseSlaSearchParams,
} from '../src/lib/slaNav.ts'

describe('SLA deep-link routing & default entrance state (slaNav)', () => {
  it('keeps P3 cancellation alerts on their own service or interface deep link', async () => {
    const { extractAlertEntity } = await import('../src/views/alerts/alertModel.ts')
    const serviceLabels = {
      alertname: '服务客户端取消率超标', severity: 'info', priority: 'P3', level: 'service',
      alert_type: 'nginx_performance', instance: 'demo-ord-core', service: 'demo-ord-core',
    }
    assert.equal(buildSlaJumpSearch(serviceLabels), 'scope=service&service=demo-ord-core')
    assert.equal(extractAlertEntity(serviceLabels).service, 'demo-ord-core')

    const interfaceLabels = {
      alertname: '接口客户端取消率超标', severity: 'info', priority: 'P3', level: 'interface',
      alert_type: 'nginx_performance', instance: '', path: '/mainApi/demo-ord-core/REST-API/checkNodeConfig',
    }
    const annotations = { service: 'demo-ord-core' }
    assert.equal(isServiceSlaAlert(interfaceLabels, annotations), false)
    assert.equal(canJumpToSla(interfaceLabels, annotations), true)
    const query = new URLSearchParams(buildSlaJumpSearch(interfaceLabels, annotations))
    assert.equal(query.get('scope'), 'interface')
    assert.equal(query.get('path'), interfaceLabels.path)
    assert.equal(query.get('domain'), null)
    assert.equal(extractAlertEntity(interfaceLabels, annotations).service, 'demo-ord-core')
  })

  it('routes service-level SLA alerts to Service view without treating instance as domain', () => {
    const labels = {
      alertname: '服务P99错误率超标',
      severity: 'critical',
      priority: 'P1',
      level: 'service',
      service: 'payment-service',
      instance: 'payment-service',
      alert_type: 'nginx_performance',
    }
    const annotations = {
      service: 'payment-service',
      entrances: 'api.demo.com, 10.0.0.12',
    }

    assert.equal(canJumpToSla(labels, annotations), true)
    assert.equal(isServiceSlaAlert(labels, annotations), true)

    const qs = buildSlaJumpSearch(labels, annotations)
    const params = new URLSearchParams(qs)
    assert.equal(params.get('domain'), null)
    assert.equal(params.get('scope'), 'service')
    assert.equal(params.get('service'), 'payment-service')

    const parsed = parseSlaSearchParams(params)
    assert.deepEqual(parsed, {
      slaDimension: 'service',
      selectedDomain: ALL_DOMAINS_KEY,
      rawDomain: '',
      isAllDomains: true,
      path: '',
      targetService: 'payment-service',
      tableSearch: 'payment-service',
    })
  })

  it('infers service-level SLA alert when level label is omitted on nginx_performance without path/domain', () => {
    const labels = {
      alertname: '服务P95延迟波动超标',
      alert_type: 'nginx_performance',
      instance: 'order-service',
    }
    const annotations = { service: 'order-service' }

    assert.equal(isServiceSlaAlert(labels, annotations), true)
    assert.equal(buildSlaJumpSearch(labels, annotations), 'scope=service&service=order-service')
  })

  it('routes interface-level SLA alerts with domain to Interface view and path filter', () => {
    const labels = {
      alertname: '接口P99错误率超标',
      level: 'interface',
      instance: 'api.demo.com',
      path: '/order/v1/create',
      alert_type: 'nginx_performance',
    }
    const annotations = {
      interface_url: 'api.demo.com/order/v1/create',
      service: 'order-service',
    }

    assert.equal(isServiceSlaAlert(labels, annotations), false)
    const qs = buildSlaJumpSearch(labels, annotations)
    const parsed = parseSlaSearchParams(new URLSearchParams(qs))
    assert.deepEqual(parsed, {
      slaDimension: 'interface',
      selectedDomain: 'api.demo.com',
      rawDomain: 'api.demo.com',
      isAllDomains: false,
      path: '/order/v1/create',
      targetService: '',
      tableSearch: '/order/v1/create',
    })
  })

  it('routes interface-level SLA alerts with empty domain (host Nginx without $host) to ALL_DOMAINS_KEY', () => {
    const labels = {
      alertname: '接口P95错误率超标(P1)',
      level: 'interface',
      instance: '',
      path: '/api/v1/orders',
      alert_type: 'nginx_performance',
    }

    assert.equal(canJumpToSla(labels), true)
    assert.equal(isServiceSlaAlert(labels), false)

    const qs = buildSlaJumpSearch(labels)
    const params = new URLSearchParams(qs)
    assert.equal(params.get('domain'), null)
    assert.equal(params.get('scope'), 'interface')
    assert.equal(params.get('path'), '/api/v1/orders')

    const parsed = parseSlaSearchParams(params)
    assert.deepEqual(parsed, {
      slaDimension: 'interface',
      selectedDomain: ALL_DOMAINS_KEY,
      rawDomain: '',
      isAllDomains: true,
      path: '/api/v1/orders',
      targetService: '',
      tableSearch: '/api/v1/orders',
    })
  })

  it('supports traffic alert top_path deep link', () => {
    const labels = {
      alertname: 'LargeResponseTraffic',
      alert_type: 'traffic',
      domain: '10.0.0.12',
      top_path: '/files/export',
    }
    const qs = buildSlaJumpSearch(labels)
    const parsed = parseSlaSearchParams(new URLSearchParams(qs))
    assert.equal(parsed.selectedDomain, '10.0.0.12')
    assert.equal(parsed.slaDimension, 'interface')
    assert.equal(parsed.path, '/files/export')
  })

  it('defaults bare /sla URL to ALL_DOMAINS_KEY and Service view (preventing empty-domain deadlock)', () => {
    const parsed = parseSlaSearchParams(new URLSearchParams(''))
    assert.deepEqual(parsed, {
      slaDimension: 'service',
      selectedDomain: ALL_DOMAINS_KEY,
      rawDomain: '',
      isAllDomains: true,
      path: '',
      targetService: '',
      tableSearch: '',
    })
  })

  it('does not show SLA jump button for unrelated K8s workload alerts', () => {
    assert.equal(
      canJumpToSla({
        alertname: 'KubePodCrashLooping',
        namespace: 'default',
        pod: 'order-service-7b9d-x2k',
      }),
      false,
    )
  })

  it('maps empty interface domain to EMPTY_DOMAIN_KEY while preserving real domains for exact drawer queries', async () => {
    const { EMPTY_DOMAIN_KEY, toExactMonitorDomain } = await import('../src/lib/slaNav.ts')
    assert.equal(toExactMonitorDomain(''), EMPTY_DOMAIN_KEY)
    assert.equal(toExactMonitorDomain('   '), EMPTY_DOMAIN_KEY)
    assert.equal(toExactMonitorDomain(undefined), EMPTY_DOMAIN_KEY)
    assert.equal(toExactMonitorDomain('api.demo.com'), 'api.demo.com')
  })
})

describe('Alert entity extraction & group silence matchers for SLA and empty-domain alerts', () => {
  it('resolves empty-domain interface SLA alerts to annotations.service instead of nginx_performance', async () => {
    const { extractAlertEntity, targetOf, buildSilenceMatchersFromGroup } = await import(
      '../src/views/alerts/alertModel.ts'
    )
    const alert = {
      fingerprint: 'lh:001',
      status: 'firing' as const,
      starts_at: '2026-11-04T10:00:00Z',
      last_notified: '2026-11-04T10:00:00Z',
      notified: true,
      labels: {
        alertname: '接口P95错误率超标(P1)',
        severity: 'critical',
        priority: 'P1',
        level: 'interface',
        instance: '',
        path: '/api/v1/orders',
        alert_type: 'nginx_performance',
        source: 'clickhouse',
      },
      annotations: {
        summary: '接口异常告警 [P1·P95错误率严重超标] /api/v1/orders',
        description: 'desc',
        interface_url: '/api/v1/orders',
        service: 'order-service',
      },
    }

    const ent = extractAlertEntity(alert.labels, alert.annotations)
    assert.equal(ent.service, 'order-service')
    assert.equal(ent.scope, '')
    assert.equal(ent.subTarget, '/api/v1/orders')
    assert.equal(targetOf(alert), 'order-service · /api/v1/orders')

    // 单实例分组静默必须输出真实存在的 path 标签而非不存在的 alertname=order-service
    const matchers = buildSilenceMatchersFromGroup('order-service', {}, alert, 'service')
    assert.equal(
      matchers.some((m) => m.name === 'path' && m.op === '=' && m.value === '/api/v1/orders'),
      true,
    )
    assert.equal(
      matchers.some((m) => m.name === 'alertname' && m.value === 'order-service'),
      false,
    )
  })

  it('falls back to path / top_path before alert_type when empty-domain alert has no service attribution', async () => {
    const { extractAlertEntity, targetOf } = await import('../src/views/alerts/alertModel.ts')

    const unattributedIface = {
      labels: {
        alertname: '接口P99错误率超标',
        level: 'interface',
        instance: '',
        path: '/healthz',
        alert_type: 'nginx_performance',
      },
      annotations: { interface_url: '/healthz' },
    }
    const ent1 = extractAlertEntity(unattributedIface.labels, unattributedIface.annotations)
    assert.equal(ent1.service, '/healthz')
    assert.equal(ent1.subTarget, '')
    assert.equal(targetOf(unattributedIface), '/healthz')

    const emptyDomTraffic = {
      labels: {
        alertname: '异常流量告警',
        domain: '',
        instance: '',
        path: '/files/export',
        top_path: '/files/export',
        alert_type: 'traffic',
      },
    }
    const ent2 = extractAlertEntity(emptyDomTraffic.labels)
    assert.equal(ent2.service, '/files/export')
    assert.equal(ent2.subTarget, '')
  })

  it('includes domain and path in subTarget when interface SLA alert has both domain and annotations.service', async () => {
    const { extractAlertEntity } = await import('../src/views/alerts/alertModel.ts')
    const ent = extractAlertEntity(
      {
        alertname: '接口P95延迟波动超标',
        level: 'interface',
        instance: 'api.demo.com',
        path: '/order/v1/create',
        entrance: 'external',
        alert_type: 'nginx_performance',
      },
      { service: 'order-service' },
    )
    assert.equal(ent.service, 'order-service')
    assert.equal(ent.scope, '外网入口')
    assert.equal(ent.subTarget, 'api.demo.com · /order/v1/create')
  })
})

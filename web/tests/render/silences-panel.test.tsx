import test, { afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { cleanupDom, click, flush, mount, q } from './harness.tsx'
import type { Silence } from '../../src/api/alerts.ts'
import { SilencesPanel } from '../../src/views/alerts/SilencesPanel.tsx'

afterEach(() => cleanupDom())

test('SilencesPanel renders scope summaries, default cluster copy, namespace guard on non-workload rule, and annotation service in expanded alerts', async () => {
  const items: Silence[] = [
    {
      id: 'sil-legacy',
      matchers: [
        { name: 'cluster', value: '', is_regex: false, is_equal: true },
        {
          name: '@service_v2',
          value: JSON.stringify({
            application: 'demo-order',
            namespace: 'default',
            deployment: 'demo-order-server',
            scopes: ['sla_interface', 'sla_service', 'app_metrics', 'workload'],
          }),
          is_regex: false,
          is_equal: true,
        },
      ],
      starts_at: '2030-01-01T00:00:00Z',
      ends_at: '2030-01-01T02:00:00Z',
      created_by: 'alice',
      comment: 'legacy rule',
      created_at: '2030-01-01T00:00:00Z',
      status: 'active',
      matched_count: 1,
      matched_alerts: [
        {
          fingerprint: 'fp-iface',
          alertname: 'NginxInterfaceSla',
          severity: 'warning',
          starts_at: '2030-01-01T00:00:00Z',
          labels: { alert_type: 'nginx_performance', level: 'interface', path: '/api/order' },
          annotations: { service: 'demo-order' },
        },
      ],
    },
    {
      id: 'sil-app-ns',
      matchers: [
        { name: 'cluster', value: 'prod-cluster', is_regex: false, is_equal: true },
        {
          name: '@service_v2',
          value: JSON.stringify({
            application: 'demo-user',
            namespace: 'default',
            deployment: 'demo-user-server',
            scopes: ['app_metrics'],
          }),
          is_regex: false,
          is_equal: true,
        },
      ],
      starts_at: '2030-01-01T00:00:00Z',
      ends_at: '2030-01-01T02:00:00Z',
      created_by: 'bob',
      comment: 'app metrics only',
      created_at: '2030-01-01T00:01:00Z',
      status: 'active',
      matched_count: 0,
    },
  ]

  await mount(
    <SilencesPanel
      items={items}
      loading={false}
      hasLoadedOnce
      error={null}
      retryingInSec={0}
      retryAttempt={0}
      onRetry={() => {}}
      statusFilter="all"
      onStatusFilterChange={() => {}}
      searchQuery=""
      onSearchChange={() => {}}
      onEditSilence={() => {}}
      onReopenSilence={() => {}}
      onDeleteSilence={async () => {}}
      deletingId={null}
    />,
  )
  await flush(30)

  const text = document.body.textContent ?? ''
  assert.match(text, /服务静默 · 默认集群 · 全部板块/)
  assert.match(text, /服务静默 · prod-cluster · 应用指标/)
  assert.match(text, /命名空间 · default/, 'shows active namespace guard on non-workload rule')
  assert.doesNotMatch(text, /无集群标签/)

  // Expand matched alerts for sil-legacy and verify annotation service renders
  await click(q('button[aria-expanded="false"]'))
  await flush(20)
  assert.match(document.body.textContent ?? '', /demo-order/)
  assert.match(document.body.textContent ?? '', /NginxInterfaceSla/)
})

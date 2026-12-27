import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import type { ReleaseCheckResult, ReleaseRecord } from '../src/api/monitor.ts'
import { formatReleaseRecordLine, resolveReleaseBannerState } from '../src/views/slaReleaseBanner.ts'

describe('resolveReleaseBannerState', () => {
  it('returns loading state when initial fetch is in flight without cached data', () => {
    const state = resolveReleaseBannerState(null, true)
    assert.deepEqual(state, {
      borderColor: 'var(--cds-text-muted)',
      tagColor: undefined,
      tagLabel: '核查中…',
      bodyText: '正在查询近 24 小时 K8s Deployment 发布变更…',
    })
  })

  it('returns warning state when a recent rollout exists (and keeps it during background refresh)', () => {
    const rel: ReleaseCheckResult = {
      service: 'demo-order',
      checked: true,
      has_release: true,
      source: 'k8s_deployment',
      lookback_hours: 24,
      namespace: 'default',
      deployment: 'demo-order',
      records: [
        {
          ticket_id: 'rev-14 (demo-order-6c9d7f8b5)',
          title: 'K8s Deployment default/demo-order 滚动发布',
          version: 'demo-order:v2.3.0',
          released_at: '2026-11-18 14:20:00',
          source: 'k8s_deployment',
        },
      ],
      summary: '近 24h 内检测到 1 次发布（工作负载 default/demo-order）：版本 demo-order:v2.3.0',
    }
    assert.deepEqual(resolveReleaseBannerState(rel, false), {
      borderColor: 'var(--cds-warning)',
      tagColor: 'warning',
      tagLabel: '近期有发布变更',
      bodyText: rel.summary,
    })
    assert.equal(resolveReleaseBannerState(rel, true).tagLabel, '近期有发布变更')
  })

  it('returns clean success state when checked and no recent operation exists', () => {
    const rel: ReleaseCheckResult = {
      service: 'demo-order',
      checked: true,
      has_release: false,
      source: 'k8s_deployment',
      lookback_hours: 24,
      records: [],
      summary: '近 24h 无发布记录（工作负载 default/demo-order）',
    }
    assert.deepEqual(resolveReleaseBannerState(rel, false), {
      borderColor: 'var(--cds-success)',
      tagColor: 'success',
      tagLabel: '近期无发布变更',
      bodyText: rel.summary,
    })
  })

  it('returns explicit error state on lookup failure (e.g. HTTP 500) instead of claiming no release', () => {
    const rel: ReleaseCheckResult = {
      service: 'demo-order',
      checked: false,
      has_release: false,
      source: 'error',
      lookback_hours: 24,
      records: [],
      summary: '近 24h 发布核查异常（未阻塞告警，不等同于无发布）：读取 ReplicaSet 失败 (HTTP 500: apiserver unavailable)',
      error: '读取 ReplicaSet 失败 (HTTP 500: apiserver unavailable)',
    }
    const state = resolveReleaseBannerState(rel, false)
    assert.equal(state.borderColor, 'var(--cds-error)')
    assert.equal(state.tagColor, 'error')
    assert.equal(state.tagLabel, '核查异常')
    assert.match(state.bodyText, /HTTP 500/)

    const fallbackToErrorField = resolveReleaseBannerState(
      { ...rel, summary: '' },
      false,
    )
    assert.equal(fallbackToErrorField.bodyText, rel.error)
  })

  it('returns unconfigured state when no K8s workload is associated', () => {
    const rel: ReleaseCheckResult = {
      service: 'external-gateway',
      checked: false,
      has_release: false,
      source: 'unconfigured',
      lookback_hours: 24,
      records: [],
      summary: '近 24h 发布核查：未匹配到关联 K8s Deployment',
    }
    assert.deepEqual(resolveReleaseBannerState(rel, false), {
      borderColor: 'var(--cds-text-muted)',
      tagColor: undefined,
      tagLabel: '未关联 Deployment',
      bodyText: rel.summary,
    })
    assert.deepEqual(resolveReleaseBannerState(undefined, false), {
      borderColor: 'var(--cds-text-muted)',
      tagColor: undefined,
      tagLabel: '未关联 Deployment',
      bodyText: '暂无核查信息',
    })
  })
})

describe('formatReleaseRecordLine', () => {
  it('joins the populated fields and omits blank ones', () => {
    const rec: ReleaseRecord = {
      title: 'K8s Deployment default/demo-order 滚动发布',
      version: '   ',
      released_at: '2026-11-18 15:00:00',
      source: 'k8s_deployment',
    }
    assert.equal(
      formatReleaseRecordLine(rec),
      'K8s Deployment default/demo-order 滚动发布 · 2026-11-18 15:00:00',
    )
  })

  it('formats k8s_deployment ReplicaSet rollout and rollout-restart records', () => {
    const rsRec: ReleaseRecord = {
      ticket_id: 'rev-14 (demo-order-6c9d7f8b5)',
      title: 'K8s Deployment default/demo-order 滚动发布',
      version: 'demo-order:v2.3.1',
      status: 'rolled_out',
      released_at: '2026-11-18 13:10:00',
      source: 'k8s_deployment',
    }
    assert.equal(
      formatReleaseRecordLine(rsRec),
      'K8s Deployment default/demo-order 滚动发布 · demo-order:v2.3.1 · rev-14 (demo-order-6c9d7f8b5) · 2026-11-18 13:10:00',
    )

    const restartRec: ReleaseRecord = {
      ticket_id: 'rollout-restart',
      title: 'K8s Deployment default/demo-order 滚动重启',
      status: 'restarted',
      released_at: '2026-11-18 12:00:00',
      source: 'k8s_deployment',
    }
    assert.equal(
      formatReleaseRecordLine(restartRec),
      'K8s Deployment default/demo-order 滚动重启 · rollout-restart · 2026-11-18 12:00:00',
    )
  })
})

import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  appendSlaPathPattern,
  slaRuleEmptyDetail,
  slaRuleThresholdLabel,
  slaSettingsSaveFeedback,
} from '../src/lib/slaAlertPresentation.ts'

describe('SLA cancellation and persistence feedback', () => {
  it('surfaces a saved-to-cluster cache warning instead of claiming a clean save', () => {
    const warning = '配置已保存至集群，本地缓存更新失败，重启后将从集群恢复'
    assert.deepEqual(slaSettingsSaveFeedback({ persistence_warning: warning }), { type: 'warning', content: warning })
    assert.equal(slaSettingsSaveFeedback({}).type, 'success')
    assert.equal(slaSettingsSaveFeedback({ persistence_warning: '  ' }).type, 'success')
  })

  it('does not claim that the cancellation rate threshold is the only triggering condition', () => {
    assert.equal(slaRuleThresholdLabel({ category: 'cancellation', threshold: 0.1 }), '持续高取消 / 慢取消')
    assert.equal(slaRuleThresholdLabel({ category: 'error_rate', threshold: 0.01 }), '>1.0%')
    assert.equal(slaRuleThresholdLabel({ category: 'p95_fluctuation', threshold: 0.5 }), '>50%')
    assert.equal(
      slaRuleThresholdLabel({ category: 'error_5xx', threshold: 0.01, threshold_p1: 0.05 }),
      '>1% (P1 >5%)',
    )
    assert.equal(
      slaRuleThresholdLabel({ category: 'latency_p95', threshold: 1.0, threshold_p1: 2.0 }),
      '+100% (P1 +200%)',
    )
    assert.equal(slaRuleThresholdLabel({ category: 'slow_cancel', threshold: 0.03 }), '499 >3%')
    assert.equal(slaRuleThresholdLabel({ category: 'client_4xx', threshold: 0.1 }), '4xx >10%')
  })

  it('describes P3 rules and disabled state without promising P1 release checks or AI diagnosis', () => {
    for (const scope of ['interface', 'service'] as const) {
      const detail = slaRuleEmptyDetail({ category: 'cancellation', scope })
      assert.match(detail, /499/)
      assert.match(detail, /P3/)
      assert.doesNotMatch(detail, /P1|发布核查|AI 分诊/)
    }

    const slowCancel = slaRuleEmptyDetail({ category: 'slow_cancel', scope: 'interface' })
    assert.match(slowCancel, /499/)
    assert.match(slowCancel, /P3/)
    assert.doesNotMatch(slowCancel, /P1|发布核查|AI 分诊/)

    const client4xx = slaRuleEmptyDetail({ category: 'client_4xx', scope: 'interface' })
    assert.match(client4xx, /4xx/)
    assert.match(client4xx, /P3/)

    assert.match(slaRuleEmptyDetail({ category: 'error_5xx', scope: 'interface', enabled: false }), /已停用/)
    assert.doesNotMatch(slaRuleEmptyDetail({ category: 'error_5xx', scope: 'interface' }), /\b10m\b/)
    assert.doesNotMatch(slaRuleEmptyDetail({ category: 'latency_p95', scope: 'interface' }), /\b10m\b/)
  })

  it('appends trimmed SLA path patterns, deduplicates case-insensitively, and rejects bare wildcards', () => {
    const existing = ['/ws', '/ossProxy/*']
    assert.equal(appendSlaPathPattern(existing, '   ').next, existing)
    assert.equal(appendSlaPathPattern(existing, ' /OSSPROXY/* ').next, existing)

    const invalid = appendSlaPathPattern(existing, ' ** ')
    assert.equal(invalid.next, existing)
    assert.match(invalid.error ?? '', /通配符/)

    const added = appendSlaPathPattern(existing, ' */healthz ')
    assert.equal(added.error, undefined)
    assert.deepEqual(added.next, ['/ws', '/ossProxy/*', '*/healthz'])
  })
})

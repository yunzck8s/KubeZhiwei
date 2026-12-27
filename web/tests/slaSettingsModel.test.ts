import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import type { MonitorSLASettings } from '../src/api/monitor.ts'
import {
  applyPresetToDraft,
  DEFAULT_LATENCY_EXEMPT_PATHS,
  DEFAULT_WS_PATHS,
  detectActivePreset,
  formatErrorRateHint,
  formatLatencyGainHint,
  settingsToDraft,
  SLA_PRESETS,
  validateAndBuildSettings,
  validateSlaDraft,
} from '../src/lib/slaSettingsModel.ts'

function makeBalancedSettings(overrides: Partial<MonitorSLASettings> = {}): MonitorSLASettings {
  return {
    rule_schema_version: 2,
    alert_enabled: true,
    check_interval_seconds: 60,
    eval_window_minutes: 10,
    short_window_minutes: 10,
    long_window_minutes: 60,
    yesterday_pad_minutes: 15,
    min_requests: 50,
    short_window_min_requests: 50,
    long_window_min_requests: 100,
    fluctuation_min_delta_ms: 2000,
    sustain_cycles: 5,
    resolve_cycles: 5,
    error_5xx_enabled: true,
    error_5xx_rate_p2: 0.01,
    error_5xx_rate_p1: 0.05,
    error_5xx_min_count: 5,
    latency_enabled: true,
    latency_increase_p2: 1.0,
    latency_increase_p1: 2.0,
    latency_min_p95_ms: 3000,
    latency_min_delta_ms: 2000,
    latency_p1_floor_ms: 10000,
    latency_exempt_paths: [...DEFAULT_LATENCY_EXEMPT_PATHS],
    slow_cancel_enabled: true,
    slow_cancel_rate_p3: 0.03,
    slow_cancel_min_seconds: 3,
    slow_cancel_min_count: 5,
    client_4xx_enabled: true,
    client_4xx_rate_p3: 0.1,
    client_4xx_min_count: 10,
    client_4xx_ignore_404: true,
    ops_release_lookback_hours: 24,
    ignore_websocket: true,
    websocket_paths: [...DEFAULT_WS_PATHS],
    ignored_paths: [],
    service_mappings: [{ path_prefix: '/api/order', service: 'order-service', deployment: 'order-svc' }],
    ...overrides,
  }
}

describe('slaSettingsModel', () => {
  it('converts v2 settings ratios to clean percentages without trailing zeroes', () => {
    const draft = settingsToDraft(
      makeBalancedSettings({
        error_5xx_rate_p2: 0.005,
        error_5xx_rate_p1: 0.05,
        latency_increase_p2: 1.0,
        latency_increase_p1: 2.0,
      }),
    )
    assert.equal(draft.error5xxRateP2Pct, 0.5)
    assert.equal(draft.error5xxRateP1Pct, 5)
    assert.equal(draft.latencyIncreaseP2Pct, 100)
    assert.equal(draft.latencyIncreaseP1Pct, 200)
    assert.equal(draft.slowCancelRateP3Pct, 3)
    assert.equal(draft.client4xxRateP3Pct, 10)
    assert.deepEqual(draft.latencyExemptPaths, [...DEFAULT_LATENCY_EXEMPT_PATHS])
  })

  it('preserves explicit empty latency_exempt_paths and migrates legacy v1 configs', () => {
    const emptyExempt = settingsToDraft(makeBalancedSettings({ latency_exempt_paths: [] }))
    assert.deepEqual(emptyExempt.latencyExemptPaths, [])

    const v1Cfg: MonitorSLASettings = {
      alert_enabled: true,
      check_interval_seconds: 60,
      short_window_minutes: 1,
      long_window_minutes: 60,
      yesterday_pad_minutes: 5,
      short_window_min_requests: 5,
      long_window_min_requests: 30,
      fluctuation_min_delta_ms: 500,
      sustain_cycles: 3,
      resolve_cycles: 5,
      interface_p99_error_rate_p3: 0.01,
      interface_p95_error_rate_p2: 0.02,
      interface_p95_error_rate_p1: 0.06,
      interface_p95_fluctuation_p1: 0.8,
      service_p99_error_rate_p1: 0.01,
      service_p95_fluctuation_p1: 0.3,
      ops_release_lookback_hours: 24,
      ignore_websocket: true,
      websocket_paths: ['/ws'],
      ignored_paths: ['/healthz'],
      service_mappings: [],
    }
    const migrated = settingsToDraft(v1Cfg)
    assert.equal(migrated.error5xxRateP2Pct, 2)
    assert.equal(migrated.error5xxRateP1Pct, 6)
    assert.equal(migrated.latencyIncreaseP1Pct, 80)
    assert.deepEqual(migrated.latencyExemptPaths, [...DEFAULT_LATENCY_EXEMPT_PATHS])
  })

  it('rejects null fields, invalid window/threshold bounds, and bare wildcards on validation', () => {
    const base = makeBalancedSettings()
    const baseDraft = settingsToDraft(base)

    const emptyPct = validateAndBuildSettings({ ...baseDraft, error5xxRateP2Pct: null }, base)
    assert.equal(emptyPct.settings, undefined)
    assert.match(emptyPct.error ?? '', /5xx P2/)

    const badWindow = validateAndBuildSettings({ ...baseDraft, evalWindowMinutes: 35 }, base)
    assert.equal(badWindow.settings, undefined)
    assert.match(badWindow.error ?? '', /评估短窗口/)

    const shortLong = validateAndBuildSettings(
      { ...baseDraft, evalWindowMinutes: 10, longWindowMinutes: 15 },
      base,
    )
    assert.equal(shortLong.settings, undefined)
    assert.match(shortLong.error ?? '', /2 倍/)

    const inverted5xx = validateAndBuildSettings(
      { ...baseDraft, error5xxRateP2Pct: 5, error5xxRateP1Pct: 2 },
      base,
    )
    assert.equal(inverted5xx.settings, undefined)
    assert.match(inverted5xx.error ?? '', /P1.*P2/)

    const invertedLatency = validateAndBuildSettings(
      { ...baseDraft, latencyIncreaseP2Pct: 200, latencyIncreaseP1Pct: 100 },
      base,
    )
    assert.equal(invertedLatency.settings, undefined)
    assert.match(invertedLatency.error ?? '', /P1.*P2/)

    const bareWildcard = validateAndBuildSettings(
      { ...baseDraft, latencyExemptPaths: ['*oss*', ' ** '] },
      base,
    )
    assert.equal(bareWildcard.settings, undefined)
    assert.match(bareWildcard.error ?? '', /通配符/)

    assert.match(
      validateAndBuildSettings({ ...baseDraft, latencyIncreaseP2Pct: 5 }, base).error ?? '',
      /P2 涨幅/,
    )
    assert.match(
      validateAndBuildSettings({ ...baseDraft, latencyIncreaseP1Pct: 2500 }, base).error ?? '',
      /P1 涨幅/,
    )
    assert.match(
      validateAndBuildSettings({ ...baseDraft, latencyMinP95Ms: 0 }, base).error ?? '',
      /最低触发门槛/,
    )
    assert.match(
      validateAndBuildSettings({ ...baseDraft, latencyMinDeltaMs: 70000 }, base).error ?? '',
      /最小绝对增量/,
    )
    assert.match(
      validateAndBuildSettings({ ...baseDraft, latencyP1FloorMs: 150000 }, base).error ?? '',
      /绝对耗时底线/,
    )
    assert.match(
      validateAndBuildSettings({ ...baseDraft, slowCancelMinSeconds: 0.2 }, base).error ?? '',
      /最小耗时/,
    )
    assert.equal(
      validateAndBuildSettings({ ...baseDraft, minRequests: 500000, longWindowMinRequests: 5000000 }, base).error,
      undefined,
    )
  })

  it('builds schema v2 payload with ratio conversion and cleaned lists', () => {
    const base = makeBalancedSettings()
    const draft = settingsToDraft(base)
    draft.error5xxRateP2Pct = 0.5
    draft.error5xxRateP1Pct = 3
    draft.latencyIncreaseP2Pct = 100
    draft.latencyIncreaseP1Pct = 250
    draft.latencyExemptPaths = [' *oss* ', '*OSS*', ' *upload* ']
    draft.serviceMappings = [
      { path_prefix: ' /api/pay ', service: ' pay-svc ', deployment: '  ' },
      { path_prefix: '', service: 'orphan', deployment: '' },
    ]

    const res = validateAndBuildSettings(draft, base)
    assert.equal(res.error, undefined)
    assert.ok(res.settings)
    assert.equal(res.settings.rule_schema_version, 2)
    assert.equal(res.settings.error_5xx_rate_p2, 0.005)
    assert.equal(res.settings.error_5xx_rate_p1, 0.03)
    assert.equal(res.settings.latency_increase_p2, 1)
    assert.equal(res.settings.latency_increase_p1, 2.5)
    assert.deepEqual(res.settings.latency_exempt_paths, ['*oss*', '*upload*'])
    assert.deepEqual(res.settings.service_mappings, [{ path_prefix: '/api/pay', service: 'pay-svc', deployment: undefined }])
  })

  it('applies and detects presets while preserving paths and mappings', () => {
    const base = makeBalancedSettings()
    const draft = settingsToDraft(base)
    assert.equal(detectActivePreset(draft), 'balanced')

    for (const preset of SLA_PRESETS) {
      const next = applyPresetToDraft(draft, preset.id)
      assert.equal(detectActivePreset(next), preset.id)
      assert.deepEqual(next.serviceMappings, draft.serviceMappings)
      assert.deepEqual(next.latencyExemptPaths, draft.latencyExemptPaths)
    }

    const custom = { ...draft, error5xxRateP1Pct: 8 }
    assert.equal(detectActivePreset(custom), 'custom')
  })

  it('formats live human-readable error rate and latency gain hints', () => {
    assert.equal(formatErrorRateHint(1), '= 每 100 次请求失败超 1 次时告警')
    assert.equal(formatErrorRateHint(0.5), '= 每 1000 次请求失败超 5 次时告警')
    assert.equal(formatErrorRateHint(0.05), '= 每 10000 次请求失败超 5 次时告警')
    assert.match(formatErrorRateHint(null), /大于 0/)

    assert.equal(formatLatencyGainHint(100), '= P95 耗时涨至基线 2.0 倍时告警')
    assert.equal(formatLatencyGainHint(50), '= P95 耗时涨至基线 1.5 倍时告警')
    assert.match(formatLatencyGainHint(null), /大于 0/)
  })
  it('reports which draft field failed so the form can show the error under it (message unchanged)', () => {
    const draft = settingsToDraft(makeBalancedSettings())
    assert.equal(validateSlaDraft(draft), null)

    const empty = validateSlaDraft({ ...draft, error5xxRateP2Pct: null })
    assert.equal(empty?.field, 'error5xxRateP2Pct')
    assert.equal(empty?.error, validateAndBuildSettings({ ...draft, error5xxRateP2Pct: null }, makeBalancedSettings()).error)

    assert.equal(validateSlaDraft({ ...draft, evalWindowMinutes: 30, longWindowMinutes: 50 })?.field, 'longWindowMinutes')
    assert.equal(validateSlaDraft({ ...draft, error5xxRateP1Pct: 0.5, error5xxRateP2Pct: 1 })?.field, 'error5xxRateP1Pct')
    assert.equal(validateSlaDraft({ ...draft, latencyIncreaseP1Pct: 50, latencyIncreaseP2Pct: 100 })?.field, 'latencyIncreaseP1Pct')
    assert.equal(validateSlaDraft({ ...draft, ignoredPaths: ['/ok', '**'] })?.field, 'ignoredPaths')
    assert.equal(validateSlaDraft({ ...draft, websocketPaths: ['*'] })?.field, 'websocketPaths')
    assert.equal(validateSlaDraft({ ...draft, latencyExemptPaths: ['*'] })?.field, 'latencyExemptPaths')
    // 只报第一个错误（与保存时 toast 的行为一致）：检查周期越界排在 P2 阈值为空之前
    assert.equal(validateSlaDraft({ ...draft, checkIntervalSeconds: 5, error5xxRateP2Pct: null })?.field, 'checkIntervalSeconds')
  })
})

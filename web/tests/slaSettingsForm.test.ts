import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { ADVANCED_FIELDS, slaSettingsSchema } from '../src/views/sla/slaSettingsForm.ts'
import { settingsToDraft, validateSlaDraft } from '../src/lib/slaSettingsModel.ts'

const draft = settingsToDraft({
  alert_enabled: true,
  check_interval_seconds: 60,
  long_window_minutes: 60,
  yesterday_pad_minutes: 15,
  sustain_cycles: 5,
  resolve_cycles: 5,
  ops_release_lookback_hours: 24,
  ignore_websocket: true,
  websocket_paths: [],
  ignored_paths: [],
  service_mappings: [],
})

describe('slaSettingsSchema', () => {
  it('accepts a valid draft', () => {
    assert.equal(slaSettingsSchema.safeParse(draft).success, true)
  })

  it('puts the validateSlaDraft error on the field it names, message unchanged', () => {
    const bad = { ...draft, error5xxRateP1Pct: 0.5, error5xxRateP2Pct: 1 }
    const res = slaSettingsSchema.safeParse(bad)
    assert.equal(res.success, false)
    if (res.success) return
    const expected = validateSlaDraft(bad)
    assert.equal(res.error.issues.length, 1)
    assert.deepEqual(res.error.issues[0].path, ['error5xxRateP1Pct'])
    assert.equal(res.error.issues[0].message, expected?.error)
  })

  it('lists the advanced (collapsed) fields so the drawer can open them on error', () => {
    const res = slaSettingsSchema.safeParse({ ...draft, checkIntervalSeconds: 5 })
    assert.equal(res.success, false)
    if (res.success) return
    assert.ok(ADVANCED_FIELDS.includes(res.error.issues[0].path[0] as never))
  })
})
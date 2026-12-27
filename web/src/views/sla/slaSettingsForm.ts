// SLA 告警与过滤配置表单的 zod 模式。校验规则与文案全部来自 lib/slaSettingsModel 的 validateSlaDraft（一字不改），
// 这里只把它的第一个错误挂到对应字段上，让错误显示在字段下面而不是 toast。
import { z } from 'zod'
import { validateSlaDraft, type SlaSettingsDraft } from '../../lib/slaSettingsModel.ts'

const num = z.number().nullable()

export const slaSettingsSchema = z
  .object({
    alertEnabled: z.boolean(),
    checkIntervalSeconds: num,
    evalWindowMinutes: num,
    longWindowMinutes: num,
    yesterdayPadMinutes: num,
    minRequests: num,
    longWindowMinRequests: num,
    sustainCycles: num,
    resolveCycles: num,
    opsReleaseLookbackHours: num,

    error5xxEnabled: z.boolean(),
    error5xxRateP2Pct: num,
    error5xxRateP1Pct: num,
    error5xxMinCount: num,

    latencyEnabled: z.boolean(),
    latencyIncreaseP2Pct: num,
    latencyIncreaseP1Pct: num,
    latencyMinP95Ms: num,
    latencyMinDeltaMs: num,
    latencyP1FloorMs: num,
    latencyExemptPaths: z.array(z.string()),

    slowCancelEnabled: z.boolean(),
    slowCancelRateP3Pct: num,
    slowCancelMinSeconds: num,
    slowCancelMinCount: num,

    client4xxEnabled: z.boolean(),
    client4xxRateP3Pct: num,
    client4xxMinCount: num,
    client4xxIgnore404: z.boolean(),

    ignoreWebSocket: z.boolean(),
    websocketPaths: z.array(z.string()),
    ignoredPaths: z.array(z.string()),
    serviceMappings: z.array(z.object({ path_prefix: z.string(), service: z.string(), deployment: z.string().optional() })),
  })
  .superRefine((draft, ctx) => {
    const invalid = validateSlaDraft(draft satisfies SlaSettingsDraft)
    if (invalid) ctx.addIssue({ code: 'custom', message: invalid.error, path: [invalid.field] })
  })

/** 折叠的「高级防抖与对比窗口」里的字段：出错时要自动展开，否则错误看不见 */
export const ADVANCED_FIELDS: readonly (keyof SlaSettingsDraft)[] = [
  'checkIntervalSeconds',
  'evalWindowMinutes',
  'longWindowMinutes',
  'yesterdayPadMinutes',
  'minRequests',
  'longWindowMinRequests',
  'sustainCycles',
  'resolveCycles',
  'opsReleaseLookbackHours',
]

// 静默弹窗的表单模型（zod）。校验规则与提示文字沿用迁移前 SilenceModal.submit() 的两条判断，一字不改：
//   1. 至少一行同时填了标签名（trim 后非空）与匹配值（不 trim，空串才算没填）；
//   2. 「预约起止时间」模式下，开始 / 结束必须是有效时刻且结束晚于开始。
// 开始 / 结束是 datetime-local 的具体时刻，不是日期范围，提交时按原样 new Date(...).toISOString()，不套「结束日包含到 23:59:59」的规则。
import { z } from 'zod'
import type { SilenceMatcher } from '../../api/alerts'
import type { MatcherRow } from './alertModel'
import { isServiceMatcherName } from './serviceSilenceModel'

export const MATCHERS_REQUIRED_MESSAGE = '请至少填写一个完整的匹配条件（标签名与值）'
export const END_AFTER_START_MESSAGE = '结束时间必须晚于开始时间'

export const silenceFormSchema = z
  .object({
    rows: z.array(
      z.object({
        name: z.string(),
        op: z.enum(['=', '!=', '=~', '!~']),
        value: z.string(),
      }),
    ),
    mode: z.enum(['duration', 'custom']),
    duration: z.string(),
    startsAt: z.string(),
    endsAt: z.string(),
    createdBy: z.string(),
    comment: z.string(),
  })
  .superRefine((v, ctx) => {
    if (!v.rows.some(isCompleteRow)) {
      ctx.addIssue({ code: 'custom', path: ['rows'], message: MATCHERS_REQUIRED_MESSAGE })
    }
    if (v.mode === 'custom') {
      const sTs = new Date(v.startsAt).getTime()
      const eTs = new Date(v.endsAt).getTime()
      if (Number.isNaN(sTs) || Number.isNaN(eTs) || eTs <= sTs) {
        ctx.addIssue({ code: 'custom', path: ['endsAt'], message: END_AFTER_START_MESSAGE })
      }
    }
  })

export type SilenceFormValues = z.input<typeof silenceFormSchema>

export function isCompleteRow(r: MatcherRow): boolean {
  return r.name.trim() !== '' && r.value !== ''
}

/** 表单行 → 接口 matchers（实时预览与提交共用；未填完整的行丢弃） */
export function toSilenceMatchers(rows: readonly MatcherRow[]): SilenceMatcher[] {
  // 服务规则必须保留 cluster=""，匹配默认集群及未标记集群的告警。
  const service = rows.some((r) => isServiceMatcherName(r.name))
  return rows.filter((r) => isCompleteRow(r) || (service && r.name === 'cluster' && r.op === '=')).map((r) => ({
    name: r.name.trim(),
    value: r.value,
    is_regex: r.op === '=~' || r.op === '!~',
    is_equal: r.op === '=' || r.op === '=~',
  }))
}

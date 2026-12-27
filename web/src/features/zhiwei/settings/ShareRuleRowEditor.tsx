// 共享额度规则的单行编辑器：总池、全员默认（*）、单用户覆写共用。
// 来自迁移前 ShareQuotaModal.tsx 末尾的 ShareRuleRowEditor（原 823-898 行，ee3f586）；antd Select / InputNumber 换成 ui 原语。
import type { ProviderShareRule, QuotaCurrency, QuotaMode, QuotaPeriod } from '../../../api/ai'
import { NumberInput } from '../../../components/ui/number-input'
import { Select } from '../../../components/ui/select'
import { DEFAULT_OUTPUT_WEIGHT } from './quotaUtils'
import { CURRENCY_OPTIONS, QUOTA_MODE_OPTIONS, QUOTA_PERIOD_OPTIONS, defaultLimitForQuotaMode } from './shareRuleOptions'

export function ShareRuleRowEditor({
  rule,
  onChange,
  who,
}: {
  rule: ProviderShareRule
  onChange: (patch: Partial<ProviderShareRule>) => void
  /** 屏幕阅读器用：这一行规则属于谁（成员名 / 全员默认），避免多行同名控件无法区分 */
  who: string
}) {
  const limitUnit = rule.quota_mode === 'cost' ? rule.currency : rule.quota_mode === 'weighted_tokens' ? 'wt' : '轮'
  return (
    <div className="grid grid-cols-2 gap-2 sm:grid-cols-4">
      <div>
        <div className="mb-1 text-caption text-ink-tertiary">额度模式</div>
        <Select<QuotaMode>
          size="sm"
          aria-label={`${who}：额度模式`}
          value={rule.quota_mode}
          options={QUOTA_MODE_OPTIONS}
          onValueChange={(v) => {
            if (!v) return
            onChange({ quota_mode: v, quota_limit: rule.quota_mode === v ? rule.quota_limit : defaultLimitForQuotaMode(v) })
          }}
        />
      </div>
      <div>
        <div className="mb-1 text-caption text-ink-tertiary">周期</div>
        <Select<QuotaPeriod>
          size="sm"
          aria-label={`${who}：周期`}
          value={rule.period}
          options={QUOTA_PERIOD_OPTIONS}
          onValueChange={(v) => v && onChange({ period: v })}
        />
      </div>
      {rule.quota_mode === 'cost' && (
        <div>
          <div className="mb-1 text-caption text-ink-tertiary">币种</div>
          <Select<QuotaCurrency>
            size="sm"
            aria-label={`${who}：币种`}
            value={rule.currency}
            options={CURRENCY_OPTIONS}
            onValueChange={(v) => v && onChange({ currency: v })}
          />
        </div>
      )}
      {rule.quota_mode === 'weighted_tokens' && (
        <div>
          <div className="mb-1 text-caption text-ink-tertiary">输出权重</div>
          <NumberInput
            size="sm"
            aria-label={`${who}：输出权重`}
            min={1}
            max={20}
            step={0.5}
            value={rule.output_weight}
            onChange={(v) => onChange({ output_weight: typeof v === 'number' && v > 0 ? v : DEFAULT_OUTPUT_WEIGHT })}
          />
        </div>
      )}
      {rule.quota_mode !== 'unlimited' && (
        <div>
          <div className="mb-1 text-caption text-ink-tertiary">限额（{limitUnit}）</div>
          <NumberInput
            size="sm"
            aria-label={`${who}：限额（${limitUnit}）`}
            min={0}
            value={rule.quota_limit}
            onChange={(v) => onChange({ quota_limit: typeof v === 'number' && v >= 0 ? v : 0 })}
          />
        </div>
      )}
    </div>
  )
}

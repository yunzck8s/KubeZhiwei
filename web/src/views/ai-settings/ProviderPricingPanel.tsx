// 供应商弹层的「单价覆写与计费预览」可折叠区块（遵循 CDS 2.0 单闭合边框与 grid-collapse 契约）。
// 来自迁移前 ProviderModal.tsx 的单价区块与 updatePricingOverride；价格覆写不参与校验，状态留在 useState，由 ProviderModal 提交时带上。
import { useId, useState } from 'react'
import type { Dispatch, SetStateAction } from 'react'
import { ChevronDown, ChevronRight } from 'lucide-react'
import type { ModelPricingOverride, QuotaCurrency } from '../../api/ai'
import { CdsButton } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { NumberInput } from '../../components/ui/number-input'
import { Select } from '../../components/ui/select'
import {
  estimateTokenCost,
  formatCurrencyAmount,
  formatQuotaModeLabel,
  formatQuotaPeriodLabel,
  getRecommendedQuotaSpec,
  resolveReferenceModelPrice,
} from '../../features/zhiwei/settings/quotaUtils'

type PriceKey = 'input_per_1m' | 'cache_write_per_1m' | 'cache_read_per_1m' | 'output_per_1m'
const PRICE_FIELDS: { key: PriceKey; label: string; step: number }[] = [
  { key: 'input_per_1m', label: 'Input / 1M', step: 0.1 },
  { key: 'cache_write_per_1m', label: 'Cache Write / 1M', step: 0.1 },
  { key: 'cache_read_per_1m', label: 'Cache Read / 1M', step: 0.01 },
  { key: 'output_per_1m', label: 'Output / 1M', step: 0.1 },
]

const CURRENCY_OPTIONS: { value: QuotaCurrency; label: string }[] = [
  { value: 'CNY', label: 'CNY (¥)' },
  { value: 'USD', label: 'USD ($)' },
]

export function ProviderPricingPanel({
  template,
  models,
  modelPricing,
  setModelPricing,
  defaultOpen,
}: {
  template: string
  models: { id: string; label: string }[]
  modelPricing: Record<string, ModelPricingOverride>
  setModelPricing: Dispatch<SetStateAction<Record<string, ModelPricingOverride>>>
  defaultOpen: boolean
}) {
  const bodyId = useId()
  const [pricingOpen, setPricingOpen] = useState(defaultOpen)
  const [pricingTarget, setPricingTarget] = useState<string>('*')

  const recQuota = getRecommendedQuotaSpec(template)
  const priceRef = resolveReferenceModelPrice(template, pricingTarget === '*' ? undefined : pricingTarget, modelPricing)
  const previewCost = estimateTokenCost(priceRef, 10_000, 0, 0, 2_000)
  const updatePricingOverride = (patch: Partial<ModelPricingOverride>) => {
    setModelPricing((prev) => {
      const base = prev[pricingTarget] ?? {
        currency: priceRef.currency,
        input_per_1m: priceRef.input_per_1m,
        cache_write_per_1m: priceRef.cache_write_per_1m,
        cache_read_per_1m: priceRef.cache_read_per_1m,
        output_per_1m: priceRef.output_per_1m,
      }
      return { ...prev, [pricingTarget]: { ...base, ...patch } }
    })
  }
  const Chevron = pricingOpen ? ChevronDown : ChevronRight

  return (
    <div className="mt-3 rounded-cds bg-[var(--cds-surface-3)] px-3 py-2.5">
      {/* 只是展开/收起，不是写操作：用原生按钮，不受只读上下文约束 */}
      <button
        type="button"
        aria-expanded={pricingOpen}
        aria-controls={bodyId}
        onClick={() => setPricingOpen((v) => !v)}
        className="flex w-full cursor-pointer items-center justify-between gap-2 border-0 bg-transparent p-0 text-left text-[var(--cds-text-primary)] outline-none"
      >
        <span className="inline-flex items-center gap-1.5 text-footnote font-semibold">
          <Chevron className="size-3" aria-hidden="true" />
          <span>单价覆写与计费预览</span>
          <Badge tone="info">
            推荐口径：{formatQuotaModeLabel(recQuota.quota_mode)} · {formatQuotaPeriodLabel(recQuota.default_period)}
          </Badge>
        </span>
        <span className="text-caption tabular-nums text-[var(--cds-text-tertiary)]">
          10K In + 2K Out ≈ {formatCurrencyAmount(previewCost, priceRef.currency)}
        </span>
      </button>

      <div id={bodyId} className="cds-grid-collapse" data-open={pricingOpen ? 'true' : 'false'}>
        <div className="cds-grid-collapse-inner">
          <div className="flex flex-col gap-2.5 pt-2.5">
            <div className="text-footnote leading-normal text-[var(--cds-text-tertiary)]">
              {recQuota.reason}。如使用自建网关或自定义倍率，可在此按每百万 Token（1M）覆写单价。
            </div>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="min-w-[220px]">
                <Select
                  size="sm"
                  aria-label="单价覆写对象"
                  value={pricingTarget}
                  onValueChange={(v) => setPricingTarget(v ?? '*')}
                  options={[
                    { value: '*', label: '供应商通用单价 (*)' },
                    ...models
                      .filter((m) => m.id.trim())
                      .map((m) => ({ value: m.id.trim(), label: m.label ? `${m.label} (${m.id.trim()})` : m.id.trim() })),
                  ]}
                />
              </div>
              {modelPricing[pricingTarget] && (
                <CdsButton
                  size="sm"
                  onClick={() =>
                    setModelPricing((prev) => {
                      const next = { ...prev }
                      delete next[pricingTarget]
                      return next
                    })
                  }
                >
                  恢复参考单价
                </CdsButton>
              )}
            </div>
            <div className="grid gap-2 [grid-template-columns:repeat(auto-fit,minmax(115px,1fr))]">
              <div>
                <div className="mb-1 text-caption text-[var(--cds-text-tertiary)]">币种</div>
                <Select<QuotaCurrency>
                  size="sm"
                  aria-label="币种"
                  value={priceRef.currency}
                  options={CURRENCY_OPTIONS}
                  onValueChange={(v) => v && updatePricingOverride({ currency: v })}
                />
              </div>
              {PRICE_FIELDS.map((f) => (
                <div key={f.key}>
                  <div className="mb-1 text-caption text-[var(--cds-text-tertiary)]">{f.label}</div>
                  <NumberInput
                    size="sm"
                    aria-label={f.label}
                    min={0}
                    step={f.step}
                    value={priceRef[f.key]}
                    onChange={(v) => updatePricingOverride({ [f.key]: typeof v === 'number' ? v : 0 })}
                  />
                </div>
              ))}
            </div>
          </div>
        </div>
      </div>
    </div>
  )
}

// 助手回复费用状态格式化纯函数（供 sessionListModel / MessageMetricsFooter / Node 单测共用）。
import type { AgentCostStatus } from '../api/aiHarness.ts'

export interface AssistantCostMetricInput {
  costUSD?: number
  costStatus?: AgentCostStatus | string
  costIncomplete?: boolean
  unpricedSteps?: number
  writeFailedSteps?: number
}

export interface AssistantCostMetricFormat {
  summaryLabel?: string
  tooltipRow?: { label: string; value: string }
}

export function formatAssistantCostMetric(opts: AssistantCostMetricInput): AssistantCostMetricFormat {
  const unpricedCount = opts.unpricedSteps ?? 0
  const writeFailedCount = opts.writeFailedSteps ?? 0
  if (opts.costStatus === 'write_failed' || writeFailedCount > 0) {
    return {
      summaryLabel: '部分步骤未入账',
      tooltipRow: {
        label: '费用状态',
        value: writeFailedCount > 0 ? `部分步骤未入账（${writeFailedCount} 步）` : '部分步骤未入账',
      },
    }
  }
  if (opts.costStatus === 'incomplete' || opts.costIncomplete) {
    return {
      summaryLabel: '费用对账中',
      tooltipRow: { label: '费用状态', value: '费用对账中' },
    }
  }
  if (opts.costStatus === 'free') {
    return {
      summaryLabel: '免费 ($0)',
      tooltipRow: { label: '费用估算', value: '免费 ($0)' },
    }
  }
  if (opts.costStatus === 'unpriced' || unpricedCount > 0) {
    if (typeof opts.costUSD === 'number' && opts.costUSD > 0) {
      return {
        summaryLabel: unpricedCount > 0 ? `+${unpricedCount} 步未定价` : '未定价',
        tooltipRow: {
          label: '费用估算',
          value:
            unpricedCount > 0
              ? `$${opts.costUSD.toFixed(4)}（+${unpricedCount} 步未定价）`
              : `$${opts.costUSD.toFixed(4)}（含未定价步骤）`,
        },
      }
    }
    return {
      summaryLabel: '未定价',
      tooltipRow: { label: '费用估算', value: '未定价' },
    }
  }
  if (typeof opts.costUSD === 'number' && opts.costUSD > 0) {
    return {
      tooltipRow: { label: '费用估算', value: `$${opts.costUSD.toFixed(4)}` },
    }
  }
  if (opts.costUSD === 0 && opts.costStatus === 'priced') {
    return {
      summaryLabel: '免费 ($0)',
      tooltipRow: { label: '费用估算', value: '免费 ($0)' },
    }
  }
  return {}
}

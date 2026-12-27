// AskUserQuestion 与 ExitPlanMode 的纯函数解析、草稿状态机、回执还原与共享文案表。
// 保持零 React / DOM 依赖，供 McpToolDecisionCard、TurnProcessTimeline、streamingState 与 node:test 单测共用。

export interface NormalizedQuestionOption {
  label: string
  description: string
  preview?: string
}

export interface NormalizedUserQuestion {
  question: string
  header: string
  multiSelect: boolean
  options: NormalizedQuestionOption[]
}

export interface QuestionDraft {
  selectedLabels: string[]
  useCustom: boolean
  customText: string
}

export interface PendingConfirmStatusCopy {
  timelinePrefix: string
  streamingLabel: string
}

const PENDING_CONFIRM_COPY_BY_TOOL: Record<string, PendingConfirmStatusCopy> = {
  AskUserQuestion: {
    timelinePrefix: '等待回答问题',
    streamingLabel: '等待补充信息与选择…',
  },
  ExitPlanMode: {
    timelinePrefix: '等待方案确认',
    streamingLabel: '等待确认执行方案…',
  },
}

const DEFAULT_PENDING_CONFIRM_COPY: PendingConfirmStatusCopy = {
  timelinePrefix: '等待授权确认',
  streamingLabel: '等待操作授权确认…',
}

export function getPendingConfirmStatusCopy(toolName: string): PendingConfirmStatusCopy {
  return PENDING_CONFIRM_COPY_BY_TOOL[toolName] ?? DEFAULT_PENDING_CONFIRM_COPY
}

/**
 * 解析 AskUserQuestion 工具入参。
 * 注意：仅使用 `.trim()` 判空，存入的 `question` 与 `label` 必须保留原始文本（不可裁剪首尾空白），
 * 否则回传的 `answers` 键名或选项标签会与 SDK CLI 的 `originalInput` 精确查表失配。
 */
export function parseAskUserQuestions(input: unknown): NormalizedUserQuestion[] {
  if (!input || typeof input !== 'object' || Array.isArray(input)) return []
  const rawQuestions = (input as { questions?: unknown }).questions
  if (!Array.isArray(rawQuestions)) return []

  const out: NormalizedUserQuestion[] = []
  for (const item of rawQuestions) {
    if (!item || typeof item !== 'object' || Array.isArray(item)) continue
    const rec = item as Record<string, unknown>
    const question = typeof rec.question === 'string' ? rec.question : ''
    if (!question.trim()) continue

    const header = typeof rec.header === 'string' ? rec.header.trim() : ''
    const multiSelect = rec.multiSelect === true
    const options: NormalizedQuestionOption[] = []

    if (Array.isArray(rec.options)) {
      for (const opt of rec.options) {
        if (typeof opt === 'string') {
          if (opt.trim()) options.push({ label: opt, description: '' })
          continue
        }
        if (!opt || typeof opt !== 'object' || Array.isArray(opt)) continue
        const oRec = opt as Record<string, unknown>
        const label = typeof oRec.label === 'string' ? oRec.label : ''
        if (!label.trim()) continue
        const description = typeof oRec.description === 'string' ? oRec.description.trim() : ''
        const preview =
          typeof oRec.preview === 'string' && oRec.preview.trim() ? oRec.preview : undefined
        options.push({
          label,
          description,
          ...(preview !== undefined ? { preview } : {}),
        })
      }
    }

    out.push({ question, header, multiSelect, options })
  }
  return out
}

export function createInitialQuestionDrafts(
  questions: readonly NormalizedUserQuestion[],
): QuestionDraft[] {
  return questions.map((q) => ({
    selectedLabels: [],
    useCustom: q.options.length === 0,
    customText: '',
  }))
}

export function toggleOptionSelection(
  draft: QuestionDraft,
  label: string,
  multiSelect: boolean,
): QuestionDraft {
  if (!multiSelect) {
    return {
      ...draft,
      selectedLabels: [label],
      useCustom: false,
    }
  }
  const exists = draft.selectedLabels.includes(label)
  return {
    ...draft,
    selectedLabels: exists
      ? draft.selectedLabels.filter((l) => l !== label)
      : [...draft.selectedLabels, label],
  }
}

export function toggleCustomSelection(
  draft: QuestionDraft,
  multiSelect: boolean,
): QuestionDraft {
  if (!multiSelect) {
    return {
      ...draft,
      selectedLabels: [],
      useCustom: true,
    }
  }
  return {
    ...draft,
    useCustom: !draft.useCustom,
  }
}

export function buildAskUserAnswers(
  questions: readonly NormalizedUserQuestion[],
  drafts: readonly QuestionDraft[],
): Record<string, string> {
  const answers: Record<string, string> = {}
  for (let i = 0; i < questions.length; i++) {
    const q = questions[i]
    const d = drafts[i]
    if (!d) continue

    if (!q.multiSelect) {
      const val = d.useCustom ? d.customText.trim() : (d.selectedLabels[0] ?? '')
      if (val.trim()) answers[q.question] = val
    } else {
      const parts = d.selectedLabels.filter((s) => s.trim().length > 0)
      const custom = d.useCustom ? d.customText.trim() : ''
      if (custom) parts.push(custom)
      if (parts.length > 0) answers[q.question] = parts.join(', ')
    }
  }
  return answers
}

export function isAskUserSubmittable(
  questions: readonly NormalizedUserQuestion[],
  drafts: readonly QuestionDraft[],
): boolean {
  if (questions.length === 0) return false
  const built = buildAskUserAnswers(questions, drafts)
  return questions.every((q) => Boolean(built[q.question]?.trim()))
}

export function extractExitPlanMarkdown(input: unknown): string {
  if (!input || typeof input !== 'object' || Array.isArray(input)) return ''
  const plan = (input as { plan?: unknown }).plan
  return typeof plan === 'string' && plan.trim() ? plan : ''
}

export function formatAnsweredSummary(input: unknown): string {
  if (!input || typeof input !== 'object' || Array.isArray(input)) return ''
  const raw = (input as { answers?: unknown }).answers
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return ''
  const vals = Object.values(raw as Record<string, unknown>)
    .filter((v): v is string => typeof v === 'string' && v.trim().length > 0)
    .map((v) => v.trim())
  if (vals.length === 0) return ''
  return `已选择：${vals.join(' · ')}`
}

/**
 * 综合工具入参（实时会话中合并进 input.answers）与 SDK tool_result 文本（历史转录回放），
 * 还原 AskUserQuestion 的人读回答摘要。
 */
export function resolveQuestionReceipt(input: unknown, preview?: string): string {
  if (input && typeof input === 'object' && !Array.isArray(input)) {
    const rawAnswers = (input as { answers?: unknown }).answers
    if (rawAnswers && typeof rawAnswers === 'object' && !Array.isArray(rawAnswers)) {
      return formatAnsweredSummary(input) || '已跳过提问'
    }
  }
  if (typeof preview === 'string' && preview.trim()) {
    if (/The user did not answer the questions\./i.test(preview)) {
      return '已跳过提问'
    }
    const vals = [...preview.matchAll(/"([^"]+)"="([^"]+)"/g)]
      .map((m) => m[2].trim())
      .filter(Boolean)
    if (vals.length > 0) {
      return `已选择：${vals.join(' · ')}`
    }
    const resp = /^The user responded:\s*(.+)$/im.exec(preview)
    if (resp?.[1]?.trim()) {
      return `已回复：${resp[1].trim()}`
    }
  }
  return ''
}

/**
 * 综合 ExitPlanMode 入参（实时流中注入 input.plan）与历史 tool_result（## Approved Plan:），
 * 提取方案 Markdown 正文供时间线展开预览。
 */
export function resolveExitPlanMarkdown(input: unknown, preview?: string): string {
  const direct = extractExitPlanMarkdown(input)
  if (direct) return direct
  if (typeof preview === 'string') {
    const m = /## Approved Plan(?:\s*\([^)]*\))?:\r?\n([\s\S]+)$/.exec(preview)
    if (m?.[1]?.trim()) return m[1]
  }
  return ''
}

// AskUserQuestion 消息流内联选题表单组件 (Open Claude UI / CDS 2.0)
// 严格遵守单闭合边框铁律：外部容器 McpToolDecisionCard 持有 --cds-panel-shadow 闭合框，
// 内部选项卡片仅通过 --cds-surface-3 / --cds-tint-brand 背景对比与左侧指示器表达选中态，不叠加边框。
import { Check } from 'lucide-react'
import {
  toggleCustomSelection,
  toggleOptionSelection,
  type NormalizedUserQuestion,
  type QuestionDraft,
} from '../../lib/askUserQuestionModel'
import { Input } from '../ui/input'

const MONO = 'var(--cds-font-mono)' // taste-skill-ignore: option preview code snippet

function QuestionOptionButton({
  selected,
  multiSelect,
  disabled,
  label,
  description,
  onClick,
}: {
  selected: boolean
  multiSelect: boolean
  disabled: boolean
  label: string
  description?: string
  onClick: () => void
}) {
  return (
    <button
      type="button"
      aria-pressed={selected}
      disabled={disabled}
      onClick={onClick}
      style={{
        width: '100%',
        display: 'flex',
        alignItems: description ? 'flex-start' : 'center',
        gap: 9,
        padding: '8px 10px',
        border: 'none',
        borderRadius: 8,
        background: selected ? 'var(--cds-tint-brand)' : 'var(--cds-surface-3)',
        textAlign: 'left',
        fontFamily: 'inherit',
        cursor: disabled ? 'default' : 'pointer',
        transition: 'background var(--cds-dur-snap) var(--cds-ease-swift)',
      }}
    >
      <span
        aria-hidden="true"
        style={{
          width: 15,
          height: 15,
          marginTop: description ? 2 : 0,
          borderRadius: multiSelect ? 4 : 999,
          flexShrink: 0,
          display: 'inline-flex',
          alignItems: 'center',
          justifyContent: 'center',
          background: multiSelect && selected ? 'var(--cds-clay)' : 'transparent',
          boxShadow: selected
            ? 'inset 0 0 0 1.5px var(--cds-clay)'
            : 'inset 0 0 0 1.5px var(--cds-text-muted)',
        }}
      >
        {selected &&
          (multiSelect ? (
            <Check size={10} style={{ color: 'var(--cds-gray-0)' }} />
          ) : (
            <span
              style={{
                width: 7,
                height: 7,
                borderRadius: 999,
                background: 'var(--cds-clay)',
              }}
            />
          ))}
      </span>

      <span style={{ flex: 1, minWidth: 0, display: 'flex', flexDirection: 'column', gap: 2 }}>
        <span
          style={{
            fontSize: 13,
            fontWeight: 'var(--cds-wght-medium, 500)',
            color: 'var(--cds-text-primary)',
            lineHeight: 1.4,
          }}
        >
          {label}
        </span>
        {description && (
          <span
            style={{
              fontSize: 12,
              color: 'var(--cds-text-secondary)',
              lineHeight: 1.45,
            }}
          >
            {description}
          </span>
        )}
      </span>
    </button>
  )
}

export function AskUserQuestionForm({
  questions,
  drafts,
  disabled,
  showCustomInput,
  onUpdateDraft,
  onSubmitEnter,
}: {
  questions: readonly NormalizedUserQuestion[]
  drafts: readonly QuestionDraft[]
  disabled: boolean
  showCustomInput: boolean
  onUpdateDraft: (idx: number, updater: (prev: QuestionDraft) => QuestionDraft) => void
  onSubmitEnter: () => void
}) {
  return (
    <div
      style={{
        padding: '2px 14px 12px',
        display: 'flex',
        flexDirection: 'column',
        gap: 12,
      }}
    >
      {questions.map((q, qIdx) => {
        const draft = drafts[qIdx] ?? {
          selectedLabels: [],
          useCustom: q.options.length === 0,
          customText: '',
        }
        return (
          <div
            key={`${qIdx}:${q.question}`}
            style={{
              display: 'flex',
              flexDirection: 'column',
              gap: 6,
            }}
          >
            <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 6 }}>
              {q.header && (
                <span
                  style={{
                    fontSize: 11,
                    fontWeight: 'var(--cds-wght-semibold, 580)',
                    padding: '1px 7px',
                    borderRadius: 6,
                    background: 'var(--cds-surface-3)',
                    color: 'var(--cds-text-secondary)',
                  }}
                >
                  {q.header}
                </span>
              )}
              <span
                style={{
                  fontSize: 13,
                  fontWeight: 'var(--cds-wght-semibold, 580)',
                  color: 'var(--cds-text-primary)',
                  lineHeight: 1.45,
                }}
              >
                {questions.length > 1 ? `${qIdx + 1}. ${q.question}` : q.question}
              </span>
              {q.multiSelect && (
                <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>可多选</span>
              )}
            </div>

            <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
              {q.options.map((opt) => {
                const selected = draft.selectedLabels.includes(opt.label)
                return (
                  <div key={opt.label} style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                    <QuestionOptionButton
                      selected={selected}
                      multiSelect={q.multiSelect}
                      disabled={disabled}
                      label={opt.label}
                      description={opt.description}
                      onClick={() =>
                        onUpdateDraft(qIdx, (prev) => toggleOptionSelection(prev, opt.label, q.multiSelect))
                      }
                    />
                    {selected && opt.preview && (
                      <pre
                        className="cds-sandbox"
                        style={{
                          margin: 0,
                          padding: '8px 10px',
                          fontFamily: MONO,
                          fontSize: 12,
                          lineHeight: 1.5,
                          color: 'var(--cds-text-secondary)',
                          whiteSpace: 'pre-wrap',
                          wordBreak: 'break-word',
                          maxHeight: 160,
                          overflowY: 'auto',
                        }}
                      >
                        {opt.preview}
                      </pre>
                    )}
                  </div>
                )
              })}

              {/* 固定提供的「其他（自定义输入）」选项 */}
              <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                <QuestionOptionButton
                  selected={draft.useCustom}
                  multiSelect={q.multiSelect}
                  disabled={disabled}
                  label="其他（自定义输入）"
                  onClick={() =>
                    onUpdateDraft(qIdx, (prev) => toggleCustomSelection(prev, q.multiSelect))
                  }
                />

                {draft.useCustom && showCustomInput && (
                  <Input
                    size="small"
                    value={draft.customText}
                    onValueChange={(v) => onUpdateDraft(qIdx, (prev) => ({ ...prev, customText: v }))}
                    onPressEnter={onSubmitEnter}
                    placeholder="请输入你的补充说明或选项，按 Enter 提交"
                    autoFocus={qIdx === 0}
                    style={{ fontSize: 13 }}
                  />
                )}
              </div>
            </div>
          </div>
        )
      })}
    </div>
  )
}

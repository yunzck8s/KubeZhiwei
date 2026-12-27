// 输入框内联幽灵提示词（Ghost Text），支持 Tab / → 或点击徽标安全填入草稿。
export interface ComposerGhostSuggestionProps {
  text: string
  onAccept: () => void
}

export function ComposerGhostSuggestion({ text, onAccept }: ComposerGhostSuggestionProps) {
  return (
    <div className="pointer-events-none absolute inset-x-0.5 top-1 bottom-1.5 overflow-hidden select-none">
      <div
        data-cds="PromptGhostSuggestion"
        aria-hidden="true"
        className="line-clamp-2 text-[14px] leading-[22px] text-[var(--cds-text-muted)]"
      >
        <span>{text}</span>
        <button
          type="button"
          tabIndex={-1}
          aria-label="按 Tab 或 → 填入输入框，Esc 忽略"
          onMouseDown={(e) => e.preventDefault()}
          onClick={onAccept}
          className="pointer-events-auto ml-1.5 inline-flex h-[18px] cursor-pointer items-center rounded-cds-xs border-0 bg-[var(--cds-surface-3)] px-1.5 align-middle font-mono text-caption font-medium leading-none text-[var(--cds-text-tertiary)] transition-colors duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none hover:bg-[var(--cds-surface-4)] hover:text-[var(--cds-text-primary)]"
        >
          Tab
        </button>
      </div>
    </div>
  )
}

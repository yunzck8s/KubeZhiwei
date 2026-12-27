// 输入终端 / 技能指令、@ 上下文引用与 # 集群上下文联想浮窗 (ComposerTriggerPopover) · CDS 4.0
import { MentionDeck } from '../motion/MentionDeck'
import type { ClusterMentionOption } from './composerTriggers'

export interface SlashOptionItem {
  id: string
  name: string
  desc: string
  kind: 'client' | 'template' | 'skill'
}

export interface MentionCandidateItem {
  key: string
  kind: 'file' | 'ns' | 'pod' | 'deploy'
  label: string
  value: string
  desc: string
}

export function ComposerTriggerPopover<TSlash extends SlashOptionItem, TMention extends MentionCandidateItem>({
  mode,
  slashCandidates,
  mentionCandidates,
  clusterCandidates = [],
  activeIndex,
  onHoverIndex,
  onPickSlash,
  onPickMention,
  onPickCluster,
  placement = 'top',
}: {
  mode: 'slash' | 'mention' | 'cluster'
  slashCandidates: TSlash[]
  mentionCandidates: TMention[]
  clusterCandidates?: ClusterMentionOption[]
  activeIndex: number
  onHoverIndex: (idx: number) => void
  onPickSlash: (opt: TSlash) => void
  onPickMention: (cand: TMention) => void
  onPickCluster?: (opt: ClusterMentionOption) => void
  placement?: 'top' | 'bottom'
}) {
  const count =
    mode === 'slash'
      ? slashCandidates.length
      : mode === 'cluster'
        ? clusterCandidates.length
        : mentionCandidates.length
  if (count === 0) return null

  const deckTestId =
    mode === 'slash'
      ? 'SlashCommandPopover'
      : mode === 'cluster'
        ? 'ClusterMentionPopover'
        : 'MentionPopover'
  const headerText =
    mode === 'slash'
      ? '快捷指令与 Agent Skills (/)'
      : mode === 'cluster'
        ? '切换目标集群上下文 (#)'
        : '引用工作区文件或 K8s 资源 (@)'

  return (
    <div
      data-cds={deckTestId}
      style={{
        position: 'absolute',
        left: 0,
        right: 0,
        ...(placement === 'bottom' ? { top: 'calc(100% + 8px)' } : { bottom: 'calc(100% + 8px)' }),
        zIndex: 50,
      }}
    >
      <MentionDeck ariaLabel={headerText} className="cds-scroll-mask-y max-h-[268px] overflow-y-auto p-1.5">
        <div
          style={{
            padding: '4px 8px 6px',
            fontSize: 12,
            fontWeight: 600,
            color: 'var(--cds-text-tertiary)',
            display: 'flex',
            justifyContent: 'space-between',
            gap: 8,
          }}
        >
          <span>{headerText}</span>
          <span className="ai-hide-mobile">上下键选择 · Enter 确认 · Esc 关闭</span>
        </div>

        {mode === 'slash'
          ? slashCandidates.map((opt, idx) => {
              const active = idx === activeIndex
              return (
                <div
                  key={opt.id}
                  role="option"
                  aria-selected={active}
                  onMouseEnter={() => onHoverIndex(idx)}
                  onMouseDown={(e) => {
                    e.preventDefault()
                    onPickSlash(opt)
                  }}
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    justifyContent: 'space-between',
                    gap: 10,
                    padding: '6px 9px',
                    borderRadius: 8,
                    cursor: 'pointer',
                    background: active ? 'var(--cds-fill-ghost-hover)' : 'transparent',
                  }}
                >
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                    <span
                      style={{
                        fontFamily: 'var(--cds-font-mono)', // taste-skill-ignore: slash command identifier
                        fontSize: 13,
                        fontWeight: 600,
                        color: 'var(--cds-text-primary)',
                      }}
                    >
                      /{opt.name}
                    </span>
                    <span
                      style={{
                        fontSize: 12,
                        color: 'var(--cds-text-tertiary)',
                        overflow: 'hidden',
                        textOverflow: 'ellipsis',
                        whiteSpace: 'nowrap',
                      }}
                    >
                      {opt.desc}
                    </span>
                  </div>
                  <span
                    style={{
                      fontSize: 11,
                      padding: '1px 6px',
                      borderRadius: 4,
                      background: 'var(--cds-surface-3)',
                      color: 'var(--cds-text-secondary)',
                      fontWeight: 500,
                      flexShrink: 0,
                    }}
                  >
                    {opt.kind === 'skill' ? '技能' : opt.kind === 'template' ? '诊断模板' : '命令'}
                  </span>
                </div>
              )
            })
          : mode === 'cluster'
            ? clusterCandidates.map((opt, idx) => {
                const active = idx === activeIndex
                return (
                  <div
                    key={opt.id}
                    role="option"
                    aria-selected={active}
                    onMouseEnter={() => onHoverIndex(idx)}
                    onMouseDown={(e) => {
                      e.preventDefault()
                      onPickCluster?.(opt)
                    }}
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      justifyContent: 'space-between',
                      gap: 10,
                      padding: '6px 9px',
                      borderRadius: 8,
                      cursor: 'pointer',
                      background: active ? 'var(--cds-fill-ghost-hover)' : 'transparent',
                    }}
                  >
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                      <span
                        style={{
                          fontSize: 11,
                          fontWeight: 600,
                          padding: '1px 5px',
                          borderRadius: 4,
                          background: 'var(--cds-tint-interact)',
                          color: 'var(--cds-interact-text)',
                          flexShrink: 0,
                        }}
                      >
                        集群
                      </span>
                      <span
                        style={{
                          fontFamily: 'var(--cds-font-mono)', // taste-skill-ignore: cluster identifier
                          fontSize: 13,
                          fontWeight: 500,
                          color: 'var(--cds-text-primary)',
                          overflow: 'hidden',
                          textOverflow: 'ellipsis',
                          whiteSpace: 'nowrap',
                        }}
                      >
                        #{opt.label}
                      </span>
                    </div>
                    <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', flexShrink: 0 }}>
                      {opt.meta || '集群上下文'}
                    </span>
                  </div>
                )
              })
            : mentionCandidates.map((cand, idx) => {
                const active = idx === activeIndex
                return (
                  <div
                    key={cand.key}
                    role="option"
                    aria-selected={active}
                    onMouseEnter={() => onHoverIndex(idx)}
                    onMouseDown={(e) => {
                      e.preventDefault()
                      onPickMention(cand)
                    }}
                    style={{
                      display: 'flex',
                      alignItems: 'center',
                      justifyContent: 'space-between',
                      gap: 10,
                      padding: '6px 9px',
                      borderRadius: 8,
                      cursor: 'pointer',
                      background: active ? 'var(--cds-fill-ghost-hover)' : 'transparent',
                    }}
                  >
                    <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                      <span
                        style={{
                          fontSize: 11,
                          fontWeight: 600,
                          padding: '1px 5px',
                          borderRadius: 4,
                          background: 'var(--cds-surface-3)',
                          color: 'var(--cds-text-secondary)',
                          flexShrink: 0,
                        }}
                      >
                        {cand.kind.toUpperCase()}
                      </span>
                      <span
                        style={{
                          fontFamily: 'var(--cds-font-mono)', // taste-skill-ignore: K8s resource / file path
                          fontSize: 13,
                          fontWeight: 500,
                          color: 'var(--cds-text-primary)',
                          overflow: 'hidden',
                          textOverflow: 'ellipsis',
                          whiteSpace: 'nowrap',
                        }}
                      >
                        {cand.label}
                      </span>
                    </div>
                    <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', flexShrink: 0 }}>{cand.desc}</span>
                  </div>
                )
              })}
      </MentionDeck>
    </div>
  )
}

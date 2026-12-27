// Keyboard shortcut cheatsheet modal for Zhiwei workspace (triggered via `?`, `Shift+⌘/`, or header button).
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from '../../components/ui/dialog'
import { IntroDisclosure } from '../../components/motion/IntroDisclosure'
import type { IntroDisclosureStep } from '../../components/motion/IntroDisclosure'

const INTRO_STEPS: readonly IntroDisclosureStep[] = [
  {
    key: 'mentions',
    title: '上下文快捷提及',
    shortcut: '@ # /',
    desc: '输入 / 调出诊断命令，@ 引用工作区文件或命名空间，# 快速切换目标集群上下文。',
  },
  {
    key: 'terminal',
    title: '终端直连命令',
    shortcut: '!',
    desc: '以 ! 开头可直接执行只读巡检命令并回填上下文，无需离开诊断画布。',
  },
  {
    key: 'model',
    title: '秒级切换模型与深度',
    shortcut: '⌘/',
    desc: '按 ⌘/ (Ctrl+/) 唤起模型选择器；思考深度档位实时联动边框微脉冲反馈。',
  },
]

export interface ZhiweiShortcutsDialogProps {
  open: boolean
  onOpenChange: (open: boolean) => void
}

const SHORTCUT_GROUPS: ReadonlyArray<{
  title: string
  items: ReadonlyArray<{ keys: readonly string[]; label: string }>
}> = [
  {
    title: '输入与指令',
    items: [
      { keys: ['Enter'], label: '发送消息（流式期为插话纠偏）' },
      { keys: ['Shift', 'Enter'], label: '换行' },
      { keys: ['Alt', 'Enter'], label: '流式期暂存到本地待发队列' },
      { keys: ['/'], label: '唤起技能与快捷指令' },
      { keys: ['@'], label: '引用工作区文件或 K8s 资源' },
      { keys: ['#'], label: '切换目标集群上下文' },
      { keys: ['!'], label: '切换工作区终端直连模式' },
    ],
  },
  {
    title: '工具审批 (HITL)',
    items: [
      { keys: ['A'], label: '单次批准常规操作（高危禁用单键绕过）' },
      { keys: ['S'], label: '本会话始终允许常规操作' },
      { keys: ['D'], label: '拒绝或填写补充调研说明' },
    ],
  },
  {
    title: '队列与工作台',
    items: [
      { keys: ['Alt', '↑ / ↓'], label: '调整本地暂存指令顺序' },
      { keys: ['?'], label: '打开快捷键速览' },
      { keys: ['Shift', '⌘', '/'], label: '打开快捷键速览' },
    ],
  },
]

export function ZhiweiShortcutsDialog({ open, onOpenChange }: ZhiweiShortcutsDialogProps) {
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent width={520} data-cds="ZhiweiShortcutsDialog">
        <DialogHeader>
          <DialogTitle>快捷键速览</DialogTitle>
          <DialogDescription>聚焦于输入框之外时可直接使用单键操作。</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-4 pt-1">
          {SHORTCUT_GROUPS.map((group) => (
            <section key={group.title} className="flex flex-col gap-1.5">
              <h3 className="m-0 text-caption font-semibold text-[var(--cds-text-tertiary)]">
                {group.title}
              </h3>
              <div className="rounded-[10px] bg-[var(--cds-surface-1)] divide-y divide-[var(--cds-border-subtle)] overflow-hidden">
                {group.items.map((item) => (
                  <div
                    key={`${group.title}:${item.label}`}
                    className="flex items-center justify-between gap-3 px-3 py-2 text-footnote"
                  >
                    <span className="text-[var(--cds-text-secondary)]">{item.label}</span>
                    <span className="inline-flex items-center gap-1 shrink-0">
                      {item.keys.map((k) => (
                        <kbd
                          key={k}
                          className="rounded-[5px] bg-[var(--cds-surface-3)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--cds-text-primary)] ring-1 ring-[var(--cds-border-subtle)]"
                        >
                          {k}
                        </kbd>
                      ))}
                    </span>
                  </div>
                ))}
              </div>
            </section>
          ))}
        </div>
        <div className="pt-1">
          <IntroDisclosure storageKey="kubea.zhiwei.intro.v1" steps={INTRO_STEPS} />
        </div>
      </DialogContent>
    </Dialog>
  )
}

// 快捷排障指令面板与编辑弹窗。来自 595661a 的 HostTerminalWorkbench.tsx：右栏 quick_cmd 分支（第 1190-1316 行内）、
// 新增 / 编辑弹窗（第 1318 行 return 之后的 ConfirmationDialog）、保存 / 删除处理（第 634-678 行）：antd 控件换成 shadcn，请求与处理逻辑不变。
import { useState } from 'react'
import { Pencil, Play, Plus, Search, Trash2 } from 'lucide-react'
import { createQuickCommand, deleteQuickCommand, updateQuickCommand } from '../../api/hosts'
import type { HostQuickCommand } from '../../api/hosts'
import { CdsButton, ConfirmationDialog, Mono, ReadonlyDisabled, WriteOnly, useCdsConfirm } from '../ui'
import { Badge } from '../ui/badge'
import { Input } from '../ui/input'
import { Textarea } from '../ui/textarea'
import { SimpleTooltip } from '../ui/tooltip'
import { useMessage } from '../ui/use-message'
import { HostField } from './HostField'

export interface QuickCommandsPanelProps {
  commands: HostQuickCommand[]
  search: string
  onSearchChange: (v: string) => void
  hasActiveSession: boolean
  broadcastEnabled: boolean
  onRun: (command: string) => void
  onEdit: (qc: HostQuickCommand) => void
  onCreate: () => void
  onChanged: () => void
}

export function QuickCommandsPanel({
  commands,
  search,
  onSearchChange,
  hasActiveSession,
  broadcastEnabled,
  onRun,
  onEdit,
  onCreate,
  onChanged,
}: QuickCommandsPanelProps) {
  const message = useMessage()
  const confirm = useCdsConfirm()

  const handleDeleteQuickCmd = (qc: HostQuickCommand) => {
    confirm({
      title: '删除快捷排障命令',
      description: `确定要删除快捷命令「${qc.name}」吗？`,
      confirmLabel: '删除',
      variant: 'danger',
      onConfirm: async () => {
        try {
          await deleteQuickCommand(qc.id)
          message.success('已删除快捷命令')
          onChanged()
        } catch (e) {
          message.error((e as Error).message)
        }
      },
    })
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', height: '100%', minHeight: 0 }}>
      <div
        style={{
          display: 'flex',
          justifyContent: 'space-between',
          alignItems: 'center',
          gap: 8,
          padding: '10px 12px',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
        }}
      >
        <div style={{ flex: 1, minWidth: 0 }}>
          <Input
            allowClear
            size="sm"
            prefix={<Search size={14} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />}
            placeholder="搜索排障指令名称或分类…"
            aria-label="搜索排障指令名称或分类"
            value={search}
            onChange={(e) => onSearchChange(e.target.value)}
            onClear={() => onSearchChange('')}
          />
        </div>
        <WriteOnly perm="host.write" scopeLevel="platform">
          <CdsButton size="xs" variant="primary" icon={<Plus size={14} aria-hidden="true" />} onClick={onCreate}>
            新增指令
          </CdsButton>
        </WriteOnly>
      </div>

      <div className="cds-scroll-mask-y" style={{ flex: 1, overflowY: 'auto', padding: 12 }}>
        {commands.map((qc) => (
          <div
            key={qc.id}
            style={{
              padding: '10px 12px',
              borderRadius: 8,
              background: 'var(--cds-surface-3)',
              marginBottom: 8,
            }}
          >
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8 }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
                <Badge size="sm">{qc.category}</Badge>
                <span style={{ fontSize: 13, fontWeight: 600 }}>{qc.name}</span>
              </div>
              <div style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
                {/* 「执行」会把命令发进已连上的终端：只读账号（无 host.ssh.exec）锁住。迁移前无此锁，R4-HST 收紧 */}
                <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
                  <SimpleTooltip title={broadcastEnabled ? '广播执行此指令' : '在当前激活终端中执行'}>
                    <CdsButton
                      size="xs"
                      variant="tinted"
                      icon={<Play size={14} aria-hidden="true" />}
                      disabled={!hasActiveSession || undefined}
                      onClick={() => onRun(qc.command)}
                    >
                      执行
                    </CdsButton>
                  </SimpleTooltip>
                </ReadonlyDisabled>
                <WriteOnly perm="host.write" scopeLevel="platform">
                  <CdsButton
                    aria-label="编辑该快捷指令"
                    size="xs"
                    variant="ghost"
                    icon={<Pencil size={14} aria-hidden="true" />}
                    onClick={() => onEdit(qc)}
                  />
                  {!qc.built_in && (
                    <CdsButton
                      aria-label="删除该快捷指令"
                      size="xs"
                      variant="ghost"
                      icon={<Trash2 size={14} aria-hidden="true" style={{ color: 'var(--cds-error)' }} />}
                      onClick={() => void handleDeleteQuickCmd(qc)}
                    />
                  )}
                </WriteOnly>
              </div>
            </div>
            {qc.description && (
              <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 4 }}>{qc.description}</div>
            )}
            <div
              style={{
                marginTop: 6,
                padding: '6px 8px',
                borderRadius: 6,
                background: 'var(--cds-surface-0)',
                overflowX: 'auto',
              }}
            >
              <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)', whiteSpace: 'pre-wrap' }}>{qc.command}</Mono>
            </div>
          </div>
        ))}
      </div>
    </div>
  )
}

/** 新增 / 编辑快捷排障指令弹窗：父级每次打开换一个 key，表单草稿随之从 editing 重新初始化。 */
export function QuickCommandDialog({
  open,
  editing,
  onClose,
  onSaved,
}: {
  open: boolean
  editing: HostQuickCommand | null
  onClose: () => void
  onSaved: () => void
}) {
  const message = useMessage()
  const [name, setName] = useState<string>(editing?.name ?? '')
  const [category, setCategory] = useState<string>(editing?.category ?? '系统负载')
  const [command, setCommand] = useState<string>(editing?.command ?? '')
  const [desc, setDesc] = useState<string>(editing?.description ?? '')

  const handleSave = async () => {
    if (!name.trim() || !command.trim()) return
    try {
      if (editing) {
        await updateQuickCommand(editing.id, {
          name: name.trim(),
          category: category.trim() || '自定义',
          command: command.trim(),
          description: desc.trim(),
        })
        message.success('已更新快捷命令')
      } else {
        await createQuickCommand({
          name: name.trim(),
          category: category.trim() || '自定义',
          command: command.trim(),
          description: desc.trim(),
        })
        message.success('已新增快捷命令')
      }
      onClose()
      onSaved()
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  return (
    <ConfirmationDialog
      open={open}
      onClose={onClose}
      onConfirm={handleSave}
      title={editing ? '编辑快捷排障指令' : '新增快捷排障指令'}
      description="保存后的指令可在任意 SSH 终端或广播模式下点击一键下发执行"
      confirmLabel="保存"
      confirmDisabled={!name.trim() || !command.trim()}
      size="md"
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
        <div style={{ display: 'flex', gap: 10 }}>
          <HostField label="指令名称" style={{ flex: 2 }}>
            <Input placeholder="如：排查 TIME_WAIT 连接" value={name} onChange={(e) => setName(e.target.value)} />
          </HostField>
          <HostField label="分类" style={{ flex: 1 }}>
            <Input placeholder="系统负载 / 网络诊断" value={category} onChange={(e) => setCategory(e.target.value)} />
          </HostField>
        </div>
        <HostField label="用途说明（可选）">
          <Input placeholder="简要说明该命令适用的排障场景" value={desc} onChange={(e) => setDesc(e.target.value)} />
        </HostField>
        <HostField label="Shell 命令行">
          <Textarea
            rows={4}
            placeholder="ss -ant | awk 'NR>1 {++s[$1]} END {for(k in s) print k, s[k]}'"
            value={command}
            onChange={(e) => setCommand(e.target.value)}
            style={{ fontFamily: "'JetBrains Mono Variable', monospace", fontSize: 12 }}
          />
        </HostField>
      </div>
    </ConfirmationDialog>
  )
}

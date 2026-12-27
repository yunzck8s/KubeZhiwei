// Skill 管理：列表（内置只读/可停用不可删）+ 启用开关 + 上传（zip 自动解包）+ 命令安装（SSE 回显）+ 在线编辑。
//
// 启用开关直接映射 SDK 的 options.skills：停用的 skill 对模型不可见（Skill 工具会拒），
// 但文件仍在盘上——这是 SDK 明确的语义（context filter，不是沙箱），别把它当安全边界。
import { useCallback, useEffect, useRef, useState } from 'react'
import { Trash2, Upload } from 'lucide-react'
import {
  deleteAgentSkill,
  installAgentSkill,
  listAgentSkills,
  readAgentSkillFile,
  setAgentSkillEnabled,
  uploadAgentSkill,
  writeAgentSkillFile,
} from '../../api/ai'
import type { AgentSkillInfo } from '../../api/ai'
import { Card, CdsButton, ConfirmationDialog, EmptyState, ErrorState, Loading, Mono, useCdsConfirm } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { Switch } from '../../components/ui/switch'
import { Textarea } from '../../components/ui/textarea'
import { useMessage } from '../../components/ui/use-message'
import { MONO } from '../../lib/format'

export function SkillsTab() {
  const message = useMessage()
  const confirm = useCdsConfirm()
  const [skills, setSkills] = useState<AgentSkillInfo[] | null>(null)
  const [dir, setDir] = useState('')
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const fileRef = useRef<HTMLInputElement>(null)

  // 安装命令执行：输出逐行累积；running 时禁止重复提交
  const [command, setCommand] = useState('')
  const [lines, setLines] = useState<string[]>([])
  const [running, setRunning] = useState(false)
  const abortRef = useRef<(() => void) | null>(null)
  const logRef = useRef<HTMLPreElement>(null)

  // 编辑：{name, path, content}
  const [editing, setEditing] = useState<{ name: string; path: string; content: string } | null>(null)
  const [saving, setSaving] = useState(false)

  const reload = useCallback(() => {
    listAgentSkills()
      .then((r) => {
        setSkills(r.skills ?? [])
        setDir(r.dir ?? '')
        setError(null)
      })
      .catch((e: Error) => setError(e.message))
  }, [])
  useEffect(reload, [reload])

  // 新输出到达时贴底
  useEffect(() => {
    const el = logRef.current
    if (el) el.scrollTop = el.scrollHeight
  }, [lines])

  useEffect(() => () => abortRef.current?.(), [])

  const toggle = async (s: AgentSkillInfo) => {
    setBusy(true)
    try {
      await setAgentSkillEnabled(s.name, !s.enabled)
      reload()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  const remove = (s: AgentSkillInfo) => {
    confirm({
      title: `删除技能「${s.name}」？`,
      description: '目录及其中全部文件将被删除，不可恢复。',
      confirmLabel: '删除',
      cancelLabel: '取消',
      variant: 'danger',
      onConfirm: async () => {
        try {
          await deleteAgentSkill(s.name)
          reload()
        } catch (e) {
          message.error((e as Error).message)
        }
      },
    })
  }

  const doUpload = async (files: FileList | null) => {
    const f = files?.[0]
    if (!f) return
    // 名字取文件名去扩展名；zip 会由后端解包（顶层单目录自动剥掉）
    const name = f.name.replace(/\.[^.]+$/, '')
    setBusy(true)
    try {
      await uploadAgentSkill(name, f)
      message.success(`已上传：${name}`)
      reload()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
      if (fileRef.current) fileRef.current.value = ''
    }
  }

  const runInstall = () => {
    const cmd = command.trim()
    if (!cmd || running) return
    setLines([])
    setRunning(true)
    abortRef.current = installAgentSkill(cmd, {
      onLine: (text) => setLines((ls) => [...ls, text]),
      onDone: (code, err) => {
        setRunning(false)
        abortRef.current = null
        setLines((ls) => [...ls, err ? `[失败] ${err}` : code === 0 ? '[完成]' : `[退出码 ${code}]`])
        // 无论成败都重扫：命令可能装了一半
        reload()
      },
    })
  }

  const openEdit = async (s: AgentSkillInfo, path: string) => {
    try {
      const r = await readAgentSkillFile(s.name, path)
      setEditing({ name: s.name, path, content: r.content })
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  const saveEdit = async () => {
    if (!editing) return
    setSaving(true)
    try {
      await writeAgentSkillFile(editing.name, editing.path, editing.content)
      message.success('已保存')
      setEditing(null)
      reload()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  if (error) return <ErrorState message={error} />
  if (!skills) return <Loading label="加载诊断技能…" />

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      <Card>
        <div style={{ display: 'flex', alignItems: 'center', gap: 10, marginBottom: 12 }}>
          <span style={{ fontSize: 14, fontWeight: 600, color: 'var(--cds-text-primary)' }}>安装诊断技能</span>
          <span style={{ flex: 1 }} />
          <CdsButton size="sm" icon={<Upload size={14} />} loading={busy} onClick={() => fileRef.current?.click()}>
            上传压缩包或单文件
          </CdsButton>
          <input
            ref={fileRef}
            type="file"
            style={{ display: 'none' }}
            onChange={(e) => void doUpload(e.target.files)}
          />
        </div>
        <div style={{ display: 'flex', gap: 8 }}>
          <Input
            aria-label="技能安装命令"
            value={command}
            onValueChange={setCommand}
            onPressEnter={runInstall}
            disabled={running}
            placeholder="npx @foo/skills add k8s-networking  或  git clone https://github.com/xxx/yyy"
            style={{ fontFamily: MONO, fontSize: 13 }}
          />
          {running ? (
            <CdsButton variant="danger" onClick={() => abortRef.current?.()}>
              中止
            </CdsButton>
          ) : (
            <CdsButton variant="primary" onClick={runInstall} disabled={!command.trim()}>
              执行
            </CdsButton>
          )}
        </div>
        <div style={{ marginTop: 6, fontSize: 12, color: 'var(--cds-text-tertiary)' }}>
          命令在智能诊断容器内执行，工作目录固定为 <Mono>{dir || '<技能目录>'}</Mono>；超时 10 分钟。
        </div>
        {lines.length > 0 && (
          <pre
            ref={logRef}
            style={{
              margin: '10px 0 0',
              padding: 10,
              maxHeight: 240,
              overflowY: 'auto',
              borderRadius: 'var(--cds-radius)',
              background: 'var(--cds-surface-0)',
              fontFamily: MONO,
              fontSize: 12,
              lineHeight: 1.6,
              color: 'var(--cds-text-secondary)',
              whiteSpace: 'pre-wrap',
              wordBreak: 'break-all',
            }}
          >
            {lines.join('\n')}
          </pre>
        )}
      </Card>

      <Card>
        <div style={{ fontSize: 14, fontWeight: 600, color: 'var(--cds-text-primary)', marginBottom: 4 }}>
          已安装技能
          <span style={{ marginLeft: 8, fontSize: 12, fontWeight: 400, color: 'var(--cds-text-tertiary)' }}>
            停用后该技能对模型不可见（仍保留在磁盘上）
          </span>
        </div>
        {skills.length === 0 ? (
          <EmptyState title="尚无诊断技能" hint="可上传压缩包、执行安装命令，或在服务器目录中放置技能文件" />
        ) : (
          skills.map((s) => (
            <div
              key={s.name}
              style={{
                display: 'flex',
                alignItems: 'flex-start',
                gap: 12,
                padding: '10px 0',
                borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
              }}
            >
              <Switch
                size="sm"
                aria-label={`启用技能 ${s.name}`}
                checked={s.enabled}
                loading={busy}
                onCheckedChange={() => void toggle(s)}
              />
              <div style={{ flex: 1, minWidth: 0 }}>
                <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                  <span style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-text-primary)' }}>{s.name}</span>
                  {s.builtin && <Badge tone="info">内置</Badge>}
                </div>
                <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginTop: 2, lineHeight: 1.5 }}>
                  {s.description || '（无描述）'}
                </div>
                <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6, marginTop: 6 }}>
                  {(s.files ?? []).map((f) => (
                    <span
                      key={f}
                      onClick={() => void openEdit(s, f)}
                      title={s.builtin ? '内置技能只读，可查看' : '点击编辑'}
                      style={{
                        fontFamily: MONO,
                        fontSize: 11,
                        padding: '1px 6px',
                        borderRadius: 4,
                        cursor: 'pointer',
                        color: 'var(--cds-text-tertiary)',
                        background: 'var(--cds-surface-3)',
                      }}
                    >
                      {f}
                    </span>
                  ))}
                </div>
              </div>
              {!s.builtin && (
                <CdsButton
                  aria-label="删除该技能"
                  size="icon"
                  variant="ghost"
                  style={{ color: 'var(--cds-error)' }}
                  icon={<Trash2 size={14} />}
                  onClick={() => remove(s)}
                />
              )}
            </div>
          ))
        )}
      </Card>

      <ConfirmationDialog
        open={!!editing}
        title={
          <span>
            {editing?.name} / <span style={{ fontFamily: MONO, fontSize: 12 }}>{editing?.path}</span>
          </span>
        }
        size="xl"
        onClose={() => setEditing(null)}
        confirmLabel="保存"
        cancelLabel="取消"
        confirmLoading={saving}
        confirmDisabled={skills.find((s) => s.name === editing?.name)?.builtin}
        onConfirm={() => void saveEdit()}
      >
        {skills.find((s) => s.name === editing?.name)?.builtin && (
          <div style={{ marginBottom: 8, fontSize: 12, color: 'var(--cds-warning)' }}>
            内置技能随镜像发布，每次启动会被覆盖同步——此处只读。
          </div>
        )}
        <Textarea
          aria-label="技能文件内容"
          value={editing?.content ?? ''}
          onChange={(e) => setEditing((v) => (v ? { ...v, content: e.target.value } : v))}
          rows={22}
          style={{ fontFamily: MONO, fontSize: 13 }}
        />
      </ConfirmationDialog>

      <div style={{ fontSize: 12, color: 'var(--cds-text-muted)' }}>
        技能目录：<Mono>{dir}</Mono>
      </div>
    </div>
  )
}

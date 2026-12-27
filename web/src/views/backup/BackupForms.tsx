// Backup 页三个新建表单（右侧抽屉）：新建策略 / 手动备份 / 新建恢复。
// 校验口径与迁移前一致：没有字段级校验文案，必填项没填时提交钮禁用；回车不提交（迁移前表单不是 <form>）。
import { useState } from 'react'
import type { KeyboardEvent, ReactElement, ReactNode } from 'react'
import type { FieldPath } from 'react-hook-form'
import { Plus, X } from 'lucide-react'
import { z } from 'zod'
import { createVeleroBackup, createVeleroRestore, createVeleroSchedule } from '../../api/k8s'
import type { VeleroBackupSummary } from '../../api/types'
import { CdsButton } from '../../components/ui'
import { Combobox } from '../../components/ui/combobox'
import { Form, FormField, useZodForm } from '../../components/ui/form'
import type { FormFieldProps } from '../../components/ui/form'
import { Input } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { Sheet, SheetBody, SheetContent, SheetDescription, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Switch } from '../../components/ui/switch'
import { Paragraph } from '../../components/ui/typography'
import { MONO } from '../../lib/format'
import { parseNs, scheduleCronHint } from './backupModel'

interface FormSheetProps {
  cluster: string
  onClose: () => void
  onDone: (msg: string) => void
  onError: (msg: string) => void
}

const MONO_STYLE = { fontFamily: MONO }
const FS_TEXT = '备份 PV 数据（fsBackup，node-agent 文件系统拷贝）'
const FORM_OPTIONS = { mode: 'onSubmit', shouldFocusError: false } as const

// 迁移前表单是 div，回车不会提交；现在是真 <form>，输入框里的回车一律拦下（提交只走提交钮）。
const blockEnterInInput = (e: KeyboardEvent<HTMLFormElement>) => {
  if (e.key === 'Enter' && (e.target as HTMLElement).tagName === 'INPUT') e.preventDefault()
}

function FormSheet({ title, description, width, onClose, children }: { title: string; description: string; width: number; onClose: () => void; children: ReactNode }) {
  return (
    <Sheet open onOpenChange={(open) => { if (!open) onClose() }}>
      <SheetContent width={width}>
        <SheetHeader>
          <SheetTitle>{title}</SheetTitle>
          <SheetDescription>{description}</SheetDescription>
        </SheetHeader>
        <SheetBody>{children}</SheetBody>
      </SheetContent>
    </Sheet>
  )
}

function SwitchRow({ checked, onChange, id, text = FS_TEXT }: { checked: boolean; onChange: (v: boolean) => void; id?: string; text?: string }) {
  return (
    <div className="flex items-center gap-[9px]">
      <Switch id={id} checked={checked} onCheckedChange={onChange} />
      <span>{text}</span>
    </div>
  )
}

function Actions({ saving, disabled, submitLabel, savingLabel, onClose }: { saving: boolean; disabled: boolean; submitLabel: string; savingLabel: string; onClose: () => void }) {
  return (
    <div className="mt-1 flex gap-2.5">
      <CdsButton type="submit" variant="primary" loading={saving} disabled={disabled}>
        {saving ? savingLabel : submitLabel}
      </CdsButton>
      <CdsButton onClick={onClose}>取消</CdsButton>
    </div>
  )
}

// ===== 新建策略表单 =====
const scheduleSchema = z.object({ name: z.string(), schedule: z.string(), ns: z.string(), ttl: z.number(), fsBackup: z.boolean() })
type ScheduleValues = z.infer<typeof scheduleSchema>
const ScheduleField = FormField as <N extends FieldPath<ScheduleValues>>(props: FormFieldProps<ScheduleValues, N>) => ReactElement

export function ScheduleFormSheet({ cluster, onClose, onDone, onError }: FormSheetProps) {
  const form = useZodForm(scheduleSchema, { ...FORM_OPTIONS, defaultValues: { name: '', schedule: '', ns: '*', ttl: 720, fsBackup: false } })
  const v = form.watch()
  const [saving, setSaving] = useState(false)

  const submit = async (values: ScheduleValues) => {
    if (saving) return
    setSaving(true)
    try {
      await createVeleroSchedule(
        { name: values.name.trim(), schedule: values.schedule.trim(), included_namespaces: parseNs(values.ns), ttl_hours: values.ttl, fs_backup: values.fsBackup },
        cluster,
      )
      onDone(`策略 ${values.name.trim()} 已创建`)
    } catch (e) {
      onError(`创建失败：${(e as Error).message}`)
    } finally {
      setSaving(false)
    }
  }

  return (
    <FormSheet title="新建备份策略" description="Velero Schedule · 定时全量/按命名空间备份" width={480} onClose={onClose}>
      <Form form={form} onSubmit={submit} onKeyDown={blockEnterInInput}>
        <ScheduleField name="name" label="策略名称" description="小写字母/数字/中划线，如 daily-app" render={({ field, controlProps }) => (
          <Input {...controlProps} style={MONO_STYLE} placeholder="daily-app" value={field.value} onChange={field.onChange} onBlur={field.onBlur} />
        )} />
        <ScheduleField name="schedule" label="调度表达式（5 段 cron）" description={scheduleCronHint(v.schedule)} render={({ field, controlProps }) => (
          <Input {...controlProps} style={MONO_STYLE} placeholder="30 2 * * *" value={field.value} onChange={field.onChange} onBlur={field.onBlur} />
        )} />
        <ScheduleField name="ns" label="包含的命名空间" description="逗号分隔；* 表示全部命名空间" render={({ field, controlProps }) => (
          <Input {...controlProps} style={MONO_STYLE} value={field.value} onChange={field.onChange} onBlur={field.onBlur} />
        )} />
        <ScheduleField name="ttl" label="备份保留时长（小时）" description="到期后 velero 自动清理备份数据，默认 720（30 天）" render={({ field, controlProps }) => (
          <NumberInput {...controlProps} className="font-mono" min={1} value={field.value} onChange={(n) => field.onChange(n ?? 720)} onBlur={field.onBlur} />
        )} />
        <ScheduleField name="fsBackup" label="卷数据" render={({ field, controlProps }) => (
          <SwitchRow id={controlProps.id} checked={field.value} onChange={field.onChange} />
        )} />
        <Actions saving={saving} disabled={!v.name.trim() || !v.schedule.trim() || !v.ns.trim()} submitLabel="创建策略" savingLabel="创建中…" onClose={onClose} />
      </Form>
    </FormSheet>
  )
}

// ===== 手动备份表单 =====
const backupSchema = z.object({ ns: z.string(), ttl: z.number(), fsBackup: z.boolean() })
type BackupValues = z.infer<typeof backupSchema>
const BackupField = FormField as <N extends FieldPath<BackupValues>>(props: FormFieldProps<BackupValues, N>) => ReactElement

export function BackupFormSheet({ cluster, presetNs, presetFs, onClose, onDone, onError }: FormSheetProps & { presetNs: string; presetFs: boolean }) {
  const form = useZodForm(backupSchema, { ...FORM_OPTIONS, defaultValues: { ns: presetNs, ttl: 720, fsBackup: presetFs } })
  const v = form.watch()
  const [saving, setSaving] = useState(false)

  const submit = async (values: BackupValues) => {
    if (saving) return
    setSaving(true)
    try {
      const res = await createVeleroBackup({ included_namespaces: parseNs(values.ns), ttl_hours: values.ttl, fs_backup: values.fsBackup }, cluster)
      onDone(`备份 ${res.name} 已开始，状态见备份记录列表`)
    } catch (e) {
      onError(`创建失败：${(e as Error).message}`)
    } finally {
      setSaving(false)
    }
  }

  return (
    <FormSheet title="手动备份" description="立即创建一次备份（名称自动生成）" width={480} onClose={onClose}>
      <Form form={form} onSubmit={submit} onKeyDown={blockEnterInInput}>
        <BackupField name="ns" label="包含的命名空间" description="逗号分隔；* 表示全部命名空间" render={({ field, controlProps }) => (
          <Input {...controlProps} style={MONO_STYLE} value={field.value} onChange={field.onChange} onBlur={field.onBlur} />
        )} />
        <BackupField name="ttl" label="备份保留时长（小时）" render={({ field, controlProps }) => (
          <NumberInput {...controlProps} className="font-mono" min={1} value={field.value} onChange={(n) => field.onChange(n ?? 720)} onBlur={field.onBlur} />
        )} />
        <BackupField name="fsBackup" label="卷数据" render={({ field, controlProps }) => (
          <SwitchRow id={controlProps.id} checked={field.value} onChange={field.onChange} />
        )} />
        <Actions saving={saving} disabled={!v.ns.trim()} submitLabel="开始备份" savingLabel="创建中…" onClose={onClose} />
      </Form>
    </FormSheet>
  )
}

// ===== 新建恢复表单 =====
const restoreSchema = z.object({
  backupName: z.string(),
  ns: z.string(),
  mappings: z.array(z.object({ from: z.string(), to: z.string() })),
  updateExisting: z.boolean(),
})
type RestoreValues = z.infer<typeof restoreSchema>
const RestoreField = FormField as <N extends FieldPath<RestoreValues>>(props: FormFieldProps<RestoreValues, N>) => ReactElement

export function RestoreFormSheet({ cluster, backups, presetBackup, onClose, onDone, onError }: FormSheetProps & { backups: VeleroBackupSummary[]; presetBackup: string }) {
  const completedFirst = backups.toSorted((a, b) => {
    if (a.phase === 'Completed' && b.phase !== 'Completed') return -1
    if (a.phase !== 'Completed' && b.phase === 'Completed') return 1
    return 0
  })
  const form = useZodForm(restoreSchema, { ...FORM_OPTIONS, defaultValues: { backupName: presetBackup, ns: '', mappings: [], updateExisting: false } })
  const v = form.watch()
  const [saving, setSaving] = useState(false)

  const submit = async (values: RestoreValues) => {
    if (saving) return
    const mapping: Record<string, string> = {}
    for (const m of values.mappings) {
      if (m.from.trim() && m.to.trim()) mapping[m.from.trim()] = m.to.trim()
    }
    setSaving(true)
    try {
      const res = await createVeleroRestore(
        {
          backup_name: values.backupName,
          included_namespaces: parseNs(values.ns).length > 0 ? parseNs(values.ns) : undefined,
          namespace_mapping: Object.keys(mapping).length > 0 ? mapping : undefined,
          existing_resource_policy: values.updateExisting ? 'update' : undefined,
        },
        cluster,
      )
      onDone(`恢复任务 ${res.name} 已创建，状态见恢复记录列表`)
    } catch (e) {
      onError(`创建失败：${(e as Error).message}`)
    } finally {
      setSaving(false)
    }
  }

  return (
    <FormSheet title="新建恢复" description="从备份恢复资源到集群" width={520} onClose={onClose}>
      <Form form={form} onSubmit={submit} onKeyDown={blockEnterInInput}>
        <RestoreField name="backupName" label="来源备份" description="仅 Completed 状态的备份建议用于恢复" render={({ field, controlProps }) => (
          <Combobox
            {...controlProps}
            placeholder="请选择备份…"
            value={field.value || null}
            onValueChange={(next) => field.onChange(next ?? '')}
            options={completedFirst.map((b) => ({ value: b.name, label: `${b.name}（${b.phase}）`, disabled: b.phase !== 'Completed' }))}
          />
        )} />
        <RestoreField name="ns" label="只恢复这些命名空间（可选）" description="逗号分隔；留空表示恢复整个备份" render={({ field, controlProps }) => (
          <Input {...controlProps} style={MONO_STYLE} placeholder="留空 = 整个备份" value={field.value} onChange={field.onChange} onBlur={field.onBlur} />
        )} />
        <RestoreField name="mappings" label="命名空间映射（可选）" description="把资源恢复到不同的命名空间，如 prod → prod-restore" render={({ field }) => {
          const rows = field.value
          const patch = (i: number, p: Partial<{ from: string; to: string }>) => field.onChange(rows.map((x, j) => (j === i ? { ...x, ...p } : x)))
          return (
            <div className="flex flex-col gap-2">
              {rows.map((m, i) => (
                <div key={i} className="flex items-center gap-2">
                  <Input style={MONO_STYLE} aria-label={`原命名空间 ${i + 1}`} placeholder="原命名空间" value={m.from} onChange={(e) => patch(i, { from: e.target.value })} />
                  <span className="font-medium text-[var(--cds-text-tertiary)]">→</span>
                  <Input style={MONO_STYLE} aria-label={`新命名空间 ${i + 1}`} placeholder="新命名空间" value={m.to} onChange={(e) => patch(i, { to: e.target.value })} />
                  <CdsButton aria-label={`移除该命名空间映射 ${i + 1}`} size="xs" icon={<X size={14} />} onClick={() => field.onChange(rows.filter((_, j) => j !== i))} />
                </div>
              ))}
              <div>
                <CdsButton icon={<Plus size={14} />} onClick={() => field.onChange([...rows, { from: '', to: '' }])}>
                  添加映射
                </CdsButton>
              </div>
            </div>
          )
        }} />
        <RestoreField name="updateExisting" label="已存在资源处理" render={({ field, controlProps }) => (
          <SwitchRow id={controlProps.id} checked={field.value} onChange={field.onChange} text="update：用备份内容更新已存在的资源" />
        )} />
        <Paragraph type="secondary" size="footnote" className="mb-[18px]">
          不开启 update 时，同名 namespace 中已存在的资源会被跳过（velero 默认行为）。
        </Paragraph>
        <Actions saving={saving} disabled={!v.backupName} submitLabel="开始恢复" savingLabel="创建中…" onClose={onClose} />
      </Form>
    </FormSheet>
  )
}

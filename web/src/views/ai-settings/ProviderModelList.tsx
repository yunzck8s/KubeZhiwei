// 供应商弹层的「模型清单」区块：勾选启用、行内编辑（模型标识 / 显示名称 / 上下文窗口）、思考强度与在线拉取入口。
// 来自迁移前 ProviderModal.tsx 的模型清单标题栏与行列表；行内三个输入经 FormField 挂到 models.N.* 上，校验错误显示在各自输入下方。
import type { ReactElement } from 'react'
import type { FieldPath } from 'react-hook-form'
import { Plus } from 'lucide-react'
import type { Effort } from '../../api/ai'
import { CdsButton, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Checkbox } from '../../components/ui/checkbox'
import { FieldError } from '../../components/ui/field'
import { FormField, type FormFieldProps } from '../../components/ui/form'
import { Input } from '../../components/ui/input'
import { Text } from '../../components/ui/typography'
import { EFFORT_LABEL, EFFORTS } from '../../lib/effortLevels'
import { MONO } from '../../lib/format'
import type { ModalEditableModel, ProviderFormValues } from '../../lib/providerForm'
import { contextWindowSuffix, parseContextWindow } from '../../lib/providerTemplates'

/** 带 ProviderFormValues 字段路径类型的 FormField；ProviderModal 与本文件共用 */
export const ProviderField = FormField as <N extends FieldPath<ProviderFormValues>>(props: FormFieldProps<ProviderFormValues, N>) => ReactElement

// 工厂函数：每次添加都是新对象（含新的 effort_levels 数组），避免多行共享同一引用
const newModel = (): ModalEditableModel => ({
  id: '',
  label: '',
  context_window: '128K',
  effort_levels: ['low', 'medium', 'high', 'max'],
  checked: true,
  manual: true,
})

/** 与 28px 控件同高、垂直居中：行内没有输入框的元素（勾选、标签、按钮）用它对齐有输入框的元素 */
const CELL = 'inline-flex h-[var(--cds-h-control--sm)] items-center'

export function ProviderModelList({
  models,
  onModelsChange,
  editAllModelFields,
  showFetchModels,
  fetching,
  fetchMsg,
  onFetch,
  listError,
  listErrorId,
}: {
  models: ModalEditableModel[]
  /** 整体替换模型清单（调用方负责 setValue 与已提交后的重新校验） */
  onModelsChange: (next: ModalEditableModel[]) => void
  editAllModelFields: boolean
  showFetchModels: boolean
  fetching: boolean
  fetchMsg: string | null
  onFetch: () => void
  /** 「至少勾选一个启用模型」这类清单整体的错误 */
  listError?: string
  listErrorId: string
}) {
  const setModel = (i: number, patch: Partial<ModalEditableModel>) =>
    onModelsChange(models.map((m, idx) => (idx === i ? { ...m, ...patch } : m)))

  const toggleEffort = (i: number, e: Effort) => {
    const levels = models[i].effort_levels ?? []
    const next = levels.includes(e) ? levels.filter((x) => x !== e) : [...levels, e]
    setModel(i, { effort_levels: next.length ? next : levels })
  }

  return (
    <div className="mt-1" aria-describedby={listError ? listErrorId : undefined}>
      <div className="mb-2 flex flex-wrap items-center justify-between gap-2">
        <Text size="footnote" strong>
          模型清单（勾选启用）
        </Text>
        <div className="flex flex-wrap items-center gap-2">
          {fetchMsg && (
            <Text size="caption" type="secondary">
              {fetchMsg}
            </Text>
          )}
          {showFetchModels && (
            <CdsButton size="sm" loading={fetching} title="从供应商接口在线拉取模型列表并追加新模型" onClick={onFetch}>
              {fetching ? '获取中…' : '获取模型列表'}
            </CdsButton>
          )}
          <CdsButton size="sm" icon={<Plus size={14} aria-hidden="true" />} onClick={() => onModelsChange([...models, newModel()])}>
            添加模型
          </CdsButton>
        </div>
      </div>

      <div className="mb-1.5 flex flex-col gap-2">
        {models.map((m, i) => {
          const editableRow = editAllModelFields || Boolean(m.manual)
          const isTeamOnly = Boolean(m.note?.includes('仅团队版'))
          const noteBadge = m.note ? <Badge tone={isTeamOnly ? 'warning' : 'neutral'}>{m.note}</Badge> : null
          return (
            <div key={i} className="flex flex-wrap items-start gap-2 rounded-cds bg-[var(--cds-surface-3)] px-2.5 py-2">
              <span className={CELL}>
                <Checkbox aria-label={`启用模型 ${i + 1}`} checked={m.checked} onCheckedChange={(checked) => setModel(i, { checked })} />
              </span>
              {editableRow ? (
                <>
                  <ProviderField
                    name={`models.${i}.id`}
                    className="w-[155px] flex-none"
                    render={({ field, controlProps }) => (
                      <Input
                        {...controlProps}
                        aria-label={`模型标识 ${i + 1}`}
                        size="small"
                        style={{ fontFamily: MONO }}
                        name={field.name}
                        value={field.value as string}
                        onValueChange={field.onChange}
                        onBlur={field.onBlur}
                        placeholder="模型标识"
                      />
                    )}
                  />
                  <ProviderField
                    name={`models.${i}.label`}
                    className="w-auto min-w-[140px] flex-[1_1_180px]"
                    render={({ field, controlProps }) => (
                      <Input
                        {...controlProps}
                        aria-label={`显示名称 ${i + 1}`}
                        size="small"
                        name={field.name}
                        value={field.value as string}
                        onValueChange={field.onChange}
                        onBlur={field.onBlur}
                        placeholder="显示名称"
                      />
                    )}
                  />
                  <ProviderField
                    name={`models.${i}.context_window`}
                    className="w-[100px] flex-none"
                    render={({ field, controlProps }) => (
                      <Input
                        {...controlProps}
                        aria-label={`上下文窗口 ${i + 1}`}
                        size="small"
                        style={{ fontFamily: MONO }}
                        name={field.name}
                        value={field.value as string}
                        onValueChange={field.onChange}
                        onBlur={field.onBlur}
                        // 未提交时也实时标红非法文本（与迁移前一致）；提交后的错误文案由 FormField 显示
                        status={controlProps.status ?? (m.context_window.trim() !== '' && parseContextWindow(m.context_window) === null ? 'error' : undefined)}
                        placeholder="如 256K / 1M"
                        title="上下文窗口，支持 131072 / 256K / 1M 写法"
                      />
                    )}
                  />
                  {noteBadge && <span className={CELL}>{noteBadge}</span>}
                </>
              ) : (
                <span className="inline-flex min-h-[var(--cds-h-control--sm)] min-w-0 flex-wrap items-center gap-2">
                  <span className="text-body font-semibold">{m.label || m.id}</span>
                  <Mono style={{ color: 'var(--cds-text-tertiary)', fontSize: 11 }}>
                    {m.id}
                    {contextWindowSuffix(parseContextWindow(m.context_window) ?? 0)}
                  </Mono>
                  {noteBadge}
                </span>
              )}
              <span className="flex-1" />
              {EFFORTS.map((e) => (
                <label key={e} className={`${CELL} cursor-pointer gap-1.5`}>
                  <Checkbox checked={(m.effort_levels ?? []).includes(e)} onCheckedChange={() => toggleEffort(i, e)} />
                  <span className="text-footnote font-medium text-[var(--cds-text-secondary)]">{EFFORT_LABEL[e]}</span>
                </label>
              ))}
              {/* 迁移前是无底色的红字按钮（antd danger + text）：ghost 变体 + 错误色文字 */}
              <CdsButton
                size="sm"
                variant="ghost"
                style={{ color: 'var(--cds-error)' }}
                aria-label={`删除模型 ${i + 1}`}
                onClick={() => onModelsChange(models.filter((_, idx) => idx !== i))}
              >
                删除
              </CdsButton>
            </div>
          )
        })}
      </div>
      <FieldError id={listErrorId}>{listError}</FieldError>
    </div>
  )
}

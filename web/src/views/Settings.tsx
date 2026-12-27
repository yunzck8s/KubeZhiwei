// 平台设置页：通知渠道管理。配置文件的地址为默认只读（source=config），
// 平台添加的地址（source=custom）立即生效、可删除；告警通知与 AI 分诊报告扇出到全部地址。
import { useCallback, useEffect, useState } from 'react'
import { Plus } from 'lucide-react'
import { createNotifier, deleteNotifier, getNotifiers } from '../api/notifiers'
import type { NotifierView } from '../api/notifiers'
import { CdsButton, Card, ConfirmationDialog, EmptyState, ErrorState, Loading, Mono, PageHeader, WriteOnly, useCdsConfirm } from '../components/ui'
import { Badge } from '../components/ui/badge'
import type { BadgeProps } from '../components/ui/badge'
import { Field, FieldLabel } from '../components/ui/field'
import { Input } from '../components/ui/input'
import { List, ListItem } from '../components/ui/list'
import { Select } from '../components/ui/select'
import { Paragraph } from '../components/ui/typography'
import { useMessage } from '../components/ui/use-message'
import { isReadonly } from '../api/auth'
import { useOptionalAuth } from '../context/AuthContext'
import { DirectionAwareTabs } from '../components/motion/DirectionAwareTabs'
import { CorootSettingsCard } from './apm/CorootSettingsCard'

// ===== 渠道元信息（Badge 色调 + webhook 示例） =====
const CHANNEL: Record<string, { label: string; tone: BadgeProps['tone']; placeholder: string }> = {
  wechat: {
    label: '企业微信',
    tone: 'success',
    placeholder: 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=…',
  },
  dingtalk: {
    label: '钉钉',
    tone: 'info',
    placeholder: 'https://oapi.dingtalk.com/robot/send?access_token=…',
  },
  feishu: {
    label: '飞书',
    tone: 'interact',
    placeholder: 'https://open.feishu.cn/open-apis/bot/v2/hook/…',
  },
}
const channelOf = (t: string) => CHANNEL[t] ?? { label: t || '未知', tone: 'neutral' as const, placeholder: '' }

const CHANNEL_OPTIONS: { value: NotifierView['type']; label: string }[] = [
  { value: 'wechat', label: '企业微信' },
  { value: 'dingtalk', label: '钉钉' },
  { value: 'feishu', label: '飞书' },
]

const LABEL_CLASS = 'text-footnote font-semibold text-[var(--cds-text-secondary)]'
const URL_FIELD_ID = 'notifier-url'
const URL_REQUIRED_MSG = '请填写 Webhook 地址'
const HAIRLINE_BOTTOM = 'border-b-[length:var(--cds-ring-hairline)] border-b-[var(--cds-border)]'

// ===== 添加地址弹窗（提交中锁定确认按钮） =====
export function NotifierModal({ onClose, onCreated }: { onClose: () => void; onCreated: () => void }) {
  const [type, setType] = useState<NotifierView['type']>('wechat')
  const [url, setUrl] = useState('')
  const [remark, setRemark] = useState('')
  const [submitting, setSubmitting] = useState(false)
  const [urlError, setUrlError] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)

  const submit = async () => {
    if (!url.trim()) {
      // 校验错误放在字段下面并聚焦它；接口失败才用弹窗底部的红字
      setUrlError(URL_REQUIRED_MSG)
      requestAnimationFrame(() => document.getElementById(URL_FIELD_ID)?.focus())
      return
    }
    setSubmitting(true)
    setError(null)
    try {
      await createNotifier({ type, url: url.trim(), remark: remark.trim() })
      onCreated()
      onClose()
    } catch (e) {
      setError((e as Error).message) // 400 时后端 msg 含具体原因（如「该地址已存在」）
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <ConfirmationDialog
      open
      title="添加通知地址"
      size="md"
      confirmLabel="添加"
      cancelLabel="取消"
      confirmLoading={submitting}
      onClose={onClose}
      onConfirm={submit}
    >
      <Paragraph type="secondary" size="footnote" className="mb-3">
        平台添加的地址立即生效，告警通知与 AI 分诊报告会扇出到全部地址
      </Paragraph>
      <div className="flex flex-col gap-3.5">
        <Field>
          <FieldLabel htmlFor="notifier-type" className={LABEL_CLASS}>
            渠道
          </FieldLabel>
          <div className="w-[200px]">
            <Select<NotifierView['type']>
              id="notifier-type"
              value={type}
              options={CHANNEL_OPTIONS}
              onValueChange={(v) => {
                if (v !== null) setType(v)
              }}
            />
          </div>
        </Field>
        <Field invalid={urlError !== null}>
          <FieldLabel htmlFor={URL_FIELD_ID} className={LABEL_CLASS}>
            Webhook 地址
          </FieldLabel>
          <Input
            id={URL_FIELD_ID}
            value={url}
            status={urlError ? 'error' : undefined}
            onValueChange={(v) => {
              setUrl(v)
              setUrlError(null)
            }}
            placeholder={channelOf(type).placeholder}
            autoComplete="off"
            spellCheck={false}
            style={{ fontFamily: 'var(--font-anthropic-mono)' }}
          />
          {urlError && (
            <p role="alert" className="m-0 text-footnote text-[var(--cds-error)]">
              {urlError}
            </p>
          )}
        </Field>
        <Field>
          <FieldLabel htmlFor="notifier-remark" className={LABEL_CLASS}>
            备注
          </FieldLabel>
          <Input id="notifier-remark" value={remark} onValueChange={setRemark} placeholder="选填，如：值班群" />
        </Field>
        {error && (
          <p role="alert" className="m-0 text-footnote text-[var(--cds-error)]">
            {error}
          </p>
        )}
      </div>
    </ConfirmationDialog>
  )
}

// ===== 页面 =====
export function Settings() {
  const auth = useOptionalAuth()
  const canWriteNotifier = auth?.me ? auth.canAccess('platform.notifier.write', { scopeLevel: 'platform' }) : !isReadonly()
  const [items, setItems] = useState<NotifierView[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [modalOpen, setModalOpen] = useState(false)
  const message = useMessage()
  const confirm = useCdsConfirm()

  const load = useCallback(() => {
    getNotifiers()
      .then((d) => {
        setItems(d?.items ?? [])
        setError(null)
      })
      .catch((e: Error) => setError(e.message))
  }, [])
  useEffect(load, [load])

  // 删除确认：采用 CDS ConfirmationDialog
  const remove = (n: NotifierView) => {
    const id = n.id
    if (!id) return
    confirm({
      title: '删除该通知地址？',
      children: <Mono style={{ fontSize: 12, wordBreak: 'break-all' }}>{n.url}</Mono>,
      confirmLabel: '删除',
      cancelLabel: '取消',
      variant: 'danger',
      onConfirm: async () => {
        try {
          await deleteNotifier(id)
          load()
        } catch (e) {
          message.error((e as Error).message)
        }
      },
    })
  }

  return (
    <div className="cds-page-enter">
      <PageHeader title="平台设置" />

      <DirectionAwareTabs
        defaultTab="notifiers"
        aria-label="平台设置分类"
        variant="underline"
        layoutGroupId="platform-settings-tabs"
        tabs={[
          {
            id: 'notifiers',
            label: '通知渠道',
            content: (
              <Card pad="0" style={{ overflow: 'hidden' }}>
                <div className={`flex items-center justify-between px-5 py-4 ${HAIRLINE_BOTTOM}`}>
                  <span className="text-prose font-semibold">
                    通知渠道 <span className="font-normal text-[var(--cds-text-secondary)]">· {items?.length ?? 0} 个地址</span>
                  </span>
                  <WriteOnly perm="platform.notifier.write" scopeLevel="platform">
                    <CdsButton variant="primary" icon={<Plus size={14} aria-hidden="true" />} onClick={() => setModalOpen(true)}>
                      添加地址
                    </CdsButton>
                  </WriteOnly>
                </div>
                <div className={`px-5 py-2.5 ${HAIRLINE_BOTTOM}`}>
                  <span className="text-footnote leading-relaxed text-[var(--cds-text-secondary)]">
                    配置文件的地址为默认不可修改；平台添加的地址立即生效——告警通知与 AI 分诊报告会扇出到全部地址。
                  </span>
                </div>
                {items === null && !error ? (
                  <Loading />
                ) : error ? (
                  <ErrorState message={error} />
                ) : (
                  <List
                    dataSource={items ?? []}
                    rowKey={(n, i) => n.id ?? i}
                    emptyText={<EmptyState variant="alerts" title="暂无通知地址" hint={canWriteNotifier ? '点击右上角「添加地址」配置企业微信 / 钉钉 / 飞书 Webhook。' : undefined} />}
                    renderItem={(n) => {
                      const ch = channelOf(n.type)
                      return (
                        <ListItem
                          className="px-5 py-[13px]"
                          actions={
                            n.source === 'custom' && canWriteNotifier ? (
                              <CdsButton size="sm" variant="secondary" onClick={() => remove(n)}>
                                删除
                              </CdsButton>
                            ) : undefined
                          }
                        >
                          <div className="flex min-w-0 flex-1 items-center gap-3">
                            <Badge tone={ch.tone}>{ch.label}</Badge>
                            <div className="min-w-0 flex-1">
                              <Mono style={{ fontSize: 12, fontWeight: 600, wordBreak: 'break-all' }}>{n.url}</Mono>
                              {n.remark && <div className="mt-[3px] text-caption text-[var(--cds-text-tertiary)]">{n.remark}</div>}
                            </div>
                            {n.source === 'config' ? <Badge>配置文件</Badge> : <Badge tone="info">平台添加</Badge>}
                            {n.source === 'config' && !n.enabled && <Badge>未启用</Badge>}
                          </div>
                        </ListItem>
                      )
                    }}
                  />
                )}
              </Card>
            ),
          },
          {
            id: 'apm',
            label: 'APM 接入',
            content: <CorootSettingsCard />,
          },
        ]}
      />

      {modalOpen && <NotifierModal onClose={() => setModalOpen(false)} onCreated={load} />}
    </div>
  )
}

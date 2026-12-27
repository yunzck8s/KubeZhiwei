// 3.5 待发送附件、激活技能与 @ 上下文引用胶囊排 (AttachmentChips) —— Open Claude UI (CDS 2.0)
// - 待上传文件与剪贴板粘贴图片采用 <AttachmentCard layout="tile" /> (7.5rem 正方形磁贴 + 缩略图预览 + 右上角悬浮移除钮 + 点击唤起 MediaLightboxViewer 画廊)
// - 激活技能 (/skill) 与 @ 上下文引用采用 <AttachmentCard layout="chip" /> 紧凑胶囊交错渐入展示
import { useEffect, useState } from 'react'
import { AttachmentCard, isImageAttachmentName, useMediaLightbox } from '../ui'
import type { MediaLightboxItem } from '../ui'

export interface PendingAttachment {
  /** 本地唯一键（同名文件可重复选，不能用文件名当 key） */
  key: string
  file: File
  /** 可选图片预览地址 */
  previewUrl?: string
}

export interface SelectedSkillChip {
  name: string
  description?: string
}

export interface SelectedMentionChip {
  key: string
  kind: 'file' | 'ns' | 'pod' | 'deploy'
  label: string
  value: string
}

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`
  return `${(n / 1024 / 1024).toFixed(1)} MB`
}

export function AttachmentChips({
  items,
  uploading,
  onRemove,
  skills = [],
  onRemoveSkill,
  mentions = [],
  onRemoveMention,
}: {
  items: PendingAttachment[]
  uploading: boolean
  onRemove: (key: string) => void
  skills?: SelectedSkillChip[]
  onRemoveSkill?: (name: string) => void
  mentions?: SelectedMentionChip[]
  onRemoveMention?: (key: string) => void
}) {
  const { openLightbox } = useMediaLightbox()
  const [blobUrls, setBlobUrls] = useState<Record<string, string>>({})

  useEffect(() => {
    const created: Record<string, string> = {}
    for (const item of items) {
      if (!item.previewUrl && isImageAttachmentName(item.file.name, item.file.type)) {
        try {
          created[item.key] = URL.createObjectURL(item.file)
        } catch {
          // ignore
        }
      }
    }
    const timer = setTimeout(() => {
      setBlobUrls(created)
    }, 0)
    return () => {
      clearTimeout(timer)
      for (const u of Object.values(created)) {
        URL.revokeObjectURL(u)
      }
    }
  }, [items])

  if (items.length === 0 && skills.length === 0 && mentions.length === 0) return null

  const lightboxItems: MediaLightboxItem[] = []
  const lightboxIndexByKey = new Map<string, number>()
  for (const a of items) {
    const url = a.previewUrl ?? blobUrls[a.key]
    if (url) {
      lightboxIndexByKey.set(a.key, lightboxItems.length)
      lightboxItems.push({
        src: url,
        title: `${a.file.name} (${formatBytes(a.file.size)})`,
        alt: a.file.name,
      })
    }
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 8, marginBottom: 8 }}>
      {/* 待发送文件与粘贴图片磁贴行 (CDS 2.0 MessageAttachments 7.5rem Tile) */}
      {items.length > 0 && (
        <div
          data-cds="MessageAttachments"
          style={{
            display: 'flex',
            flexWrap: 'wrap',
            gap: 10,
            paddingTop: 6,
            paddingRight: 6,
          }}
        >
          {items.map((a, idx) => {
            const url = a.previewUrl ?? blobUrls[a.key]
            const lbIdx = lightboxIndexByKey.get(a.key)
            return (
              <AttachmentCard
                key={a.key}
                name={a.file.name}
                size={formatBytes(a.file.size)}
                previewUrl={url}
                uploading={uploading}
                layout="tile"
                index={idx}
                onClick={
                  lbIdx !== undefined
                    ? () => openLightbox(lightboxItems, lbIdx)
                    : undefined
                }
                onRemove={!uploading ? () => onRemove(a.key) : undefined}
              />
            )
          })}
        </div>
      )}

      {/* 激活技能 (/skill) 与 @ 上下文引用紧凑胶囊行 */}
      {(skills.length > 0 || mentions.length > 0) && (
        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>
          {skills.map((sk, idx) => (
            <AttachmentCard
              key={`skill-${sk.name}`}
              name={`/${sk.name}`}
              category="skill"
              badge="SKILL"
              layout="chip"
              index={idx}
              onRemove={!uploading && onRemoveSkill ? () => onRemoveSkill(sk.name) : undefined}
            />
          ))}

          {mentions.map((m, idx) => (
            <AttachmentCard
              key={m.key}
              name={m.label}
              category={m.kind === 'file' ? 'code' : 'k8s'}
              badge={m.kind.toUpperCase()}
              layout="chip"
              index={skills.length + idx}
              onRemove={!uploading && onRemoveMention ? () => onRemoveMention(m.key) : undefined}
            />
          ))}
        </div>
      )}
    </div>
  )
}

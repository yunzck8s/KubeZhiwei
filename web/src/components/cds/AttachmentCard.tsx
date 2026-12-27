// 2.5 附件磁贴与上下文胶囊 (AttachmentCard) · Open Claude UI (CDS 2.0)
// 支持 tile (7.5rem 正方形磁贴 + 右上角悬浮移除钮 + 上传进度条) 与
// chip (紧凑无内框胶囊，严守 1-Border Rule)；内置双向中间智能截断算法（永久锁定扩展名）。
import React, { useState } from 'react'
import { X } from 'lucide-react'

export type AttachmentCategory =
  | 'code'
  | 'pdf'
  | 'image'
  | 'text'
  | 'archive'
  | 'k8s'
  | 'skill'
  | 'general'

export interface AttachmentCardProps {
  name: string
  size?: string
  badge?: string
  category?: AttachmentCategory
  /** 图片缩略图地址（Blob ObjectURL 或会话文件 raw URL） */
  previewUrl?: string
  uploading?: boolean
  uploadProgress?: number
  onRemove?: () => void
  onClick?: () => void
  layout?: 'tile' | 'chip'
  index?: number
  style?: React.CSSProperties
}

/** 判定文件名或 MIME 是否属于可预览图片类型 */
// eslint-disable-next-line react-refresh/only-export-components
export function isImageAttachmentName(name: string, mime?: string): boolean {
  if (mime && mime.toLowerCase().startsWith('image/')) return true
  return /\.(png|jpe?g|gif|webp|svg|bmp|ico)$/i.test(name.trim())
}

/**
 * 双向中间智能截断算法：永久锁定文件后缀扩展名不截断，过长主干从中间折算为 `head…tail`
 */
// eslint-disable-next-line react-refresh/only-export-components
export function truncateFileName(fileName: string, maxLen = 22): { head: string; ext: string } {
  const trimmed = fileName.trim()
  const dotIdx = trimmed.lastIndexOf('.')
  const hasExt = dotIdx > 0 && dotIdx < trimmed.length - 1 && trimmed.length - dotIdx <= 8
  const ext = hasExt ? trimmed.slice(dotIdx) : ''
  const stem = hasExt ? trimmed.slice(0, dotIdx) : trimmed

  const budget = Math.max(6, maxLen - ext.length)
  if (stem.length <= budget) {
    return { head: stem, ext }
  }
  const front = Math.ceil((budget - 1) * 0.6)
  const back = Math.max(2, budget - 1 - front)
  return {
    head: `${stem.slice(0, front)}…${stem.slice(stem.length - back)}`,
    ext,
  }
}

function inferCategory(name: string, explicit?: AttachmentCategory): { category: AttachmentCategory; badge: string } {
  if (explicit) {
    const defaultBadges: Record<AttachmentCategory, string> = {
      code: 'CODE',
      pdf: 'PDF',
      image: 'IMG',
      text: 'TXT',
      archive: 'TAR',
      k8s: 'K8S',
      skill: 'SKILL',
      general: 'FILE',
    }
    return { category: explicit, badge: defaultBadges[explicit] }
  }
  const lower = name.toLowerCase()
  const ext = lower.includes('.') ? lower.slice(lower.lastIndexOf('.') + 1) : ''
  if (['yaml', 'yml', 'json', 'ts', 'tsx', 'js', 'go', 'py', 'sh', 'sql', 'toml'].includes(ext)) {
    return { category: 'code', badge: ext.toUpperCase() }
  }
  if (ext === 'pdf') return { category: 'pdf', badge: 'PDF' }
  if (['png', 'jpg', 'jpeg', 'gif', 'webp', 'svg'].includes(ext)) return { category: 'image', badge: ext.toUpperCase() }
  if (['tar', 'gz', 'tgz', 'zip', 'hprof', 'dump'].includes(ext)) return { category: 'archive', badge: ext.toUpperCase() }
  if (['md', 'txt', 'log', 'csv'].includes(ext)) return { category: 'text', badge: ext.toUpperCase() }
  return { category: 'general', badge: ext ? ext.slice(0, 4).toUpperCase() : 'FILE' }
}

const CATEGORY_TINTS: Record<AttachmentCategory, { bg: string; color: string }> = {
  code: { bg: 'var(--cds-alpha-2)', color: 'var(--cds-text-secondary)' },
  pdf: { bg: 'var(--cds-tint-error)', color: 'var(--cds-error)' },
  image: { bg: 'var(--cds-alpha-2)', color: 'var(--cds-text-secondary)' },
  text: { bg: 'var(--cds-alpha-2)', color: 'var(--cds-text-secondary)' },
  archive: { bg: 'var(--cds-tint-warning)', color: 'var(--cds-warning)' },
  k8s: { bg: 'var(--cds-alpha-2)', color: 'var(--cds-text-secondary)' },
  skill: { bg: 'var(--cds-alpha-2)', color: 'var(--cds-text-primary)' },
  general: { bg: 'var(--cds-alpha-2)', color: 'var(--cds-text-tertiary)' },
}

export function AttachmentCard({
  name,
  size,
  badge: customBadge,
  category: explicitCategory,
  previewUrl,
  uploading = false,
  uploadProgress,
  onRemove,
  onClick,
  layout = 'chip',
  index = 0,
  style,
}: AttachmentCardProps): React.JSX.Element {
  const [hovered, setHovered] = useState(false)
  const [removeActive, setRemoveActive] = useState(false)
  const [failedPreviewUrl, setFailedPreviewUrl] = useState<string | null>(null)
  const { category, badge: autoBadge } = inferCategory(name, explicitCategory)
  const badge = customBadge ?? autoBadge
  const tint = CATEGORY_TINTS[category]
  const showImagePreview = Boolean(previewUrl && failedPreviewUrl !== previewUrl)

  if (layout === 'tile') {
    const { head, ext } = truncateFileName(name, 20)
    return (
      <div
        className="ai-hover-host"
        data-cds={showImagePreview ? 'MessageAttachmentsImage' : 'MessageAttachmentsFile'}
        data-layout="tile"
        title={onClick && showImagePreview ? `${name}（点击放大检视）` : name}
        onClick={onClick}
        onMouseEnter={() => setHovered(true)}
        onMouseLeave={() => setHovered(false)}
        style={{
          position: 'relative',
          width: 'calc(7.5rem * var(--cds-rem-scale, 1))',
          height: 'calc(7.5rem * var(--cds-rem-scale, 1))',
          borderRadius: 'var(--radius-card)',
          background: hovered && onClick ? 'var(--cds-surface-4)' : 'var(--cds-surface-3)',
          padding: showImagePreview ? 0 : '10px 11px',
          display: 'flex',
          flexDirection: 'column',
          justifyContent: 'space-between',
          cursor: onClick ? (showImagePreview ? 'zoom-in' : 'pointer') : 'default',
          animation: `file-thumbnail-grow-in 220ms var(--cds-ease-enter) ${index * 40}ms both`,
          transition:
            'background-color var(--cds-dur-snap) ease, transform var(--cds-dur-snap) ease',
          ...style,
        }}
      >
        {onRemove && (
          <button
            type="button"
            className="ai-hover-actions"
            data-visible={hovered ? 'true' : undefined}
            data-cds-attachment-remove="true"
            aria-label={`移除 ${name}`}
            onClick={(e) => {
              e.stopPropagation()
              onRemove()
            }}
            onMouseDown={() => setRemoveActive(true)}
            onMouseUp={() => setRemoveActive(false)}
            style={{
              position: 'absolute',
              top: -7,
              right: -7,
              zIndex: 3,
              width: 22,
              height: 22,
              borderRadius: '50%',
              border: 'none',
              background: 'var(--cds-surface-popover)',
              boxShadow: 'var(--cds-shadow-sm)',
              color: 'var(--cds-text-secondary)',
              display: 'inline-flex',
              alignItems: 'center',
              justifyContent: 'center',
              cursor: 'pointer',
              fontSize: 11,
              transform: removeActive ? 'scale(0.9)' : 'scale(1)',
              transition: 'opacity var(--cds-dur-fast) ease, transform var(--cds-dur-fast) ease',
            }}
          >
            <X size={11} aria-hidden="true" />
          </button>
        )}

        {showImagePreview ? (
          <div
            style={{
              position: 'absolute',
              inset: 0,
              borderRadius: 'inherit',
              overflow: 'hidden',
              background: 'var(--cds-surface-0)',
            }}
          >
            <img
              src={previewUrl}
              alt={name}
              draggable={false}
              onError={() => {
                if (previewUrl) setFailedPreviewUrl(previewUrl)
              }}
              style={{
                width: '100%',
                height: '100%',
                objectFit: 'cover',
                display: 'block',
                transform: hovered && onClick ? 'scale(1.04)' : 'scale(1)',
                transition: 'transform var(--cds-dur-base) var(--cds-ease-swift)',
              }}
            />
            <div
              style={{
                position: 'absolute',
                left: 0,
                right: 0,
                bottom: 0,
                padding: '6px 8px',
                background: 'rgba(11, 11, 11, 0.72)',
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 4,
                pointerEvents: 'none',
              }}
            >
              <span
                style={{
                  fontSize: 11,
                  fontWeight: 600,
                  letterSpacing: '0.03em',
                  padding: '1px 5px',
                  borderRadius: 4,
                  background: 'rgba(21, 21, 21, 0.78)',
                  color: '#f5f5f3',
                  fontFamily: 'var(--cds-font-mono)',
                }}
              >
                {badge}
              </span>
              {size && (
                <span className="tabular-nums" style={{ fontSize: 11, color: 'rgba(245, 245, 243, 0.9)' }}>
                  {size}
                </span>
              )}
            </div>
          </div>
        ) : (
          <>
            <div
              style={{
                fontSize: 13,
                fontWeight: 'var(--cds-wght-medium, 500)',
                lineHeight: 1.35,
                color: 'var(--cds-text-primary)',
                wordBreak: 'break-all',
              }}
            >
              <span>{head}</span>
              {ext && <span style={{ color: 'var(--cds-text-tertiary)' }}>{ext}</span>}
            </div>

            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 6 }}>
              <span
                style={{
                  fontSize: 11,
                  fontWeight: 600,
                  letterSpacing: '0.03em',
                  padding: '1px 5px',
                  borderRadius: 5,
                  background: tint.bg,
                  color: tint.color,
                  fontFamily: 'var(--cds-font-mono)',
                }}
              >
                {badge}
              </span>
              {size && (
                <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                  {size}
                </span>
              )}
            </div>
          </>
        )}

        {(uploading || (uploadProgress !== undefined && uploadProgress < 100)) && (
          <div
            style={{
              position: 'absolute',
              left: 8,
              right: 8,
              bottom: 5,
              zIndex: 2,
              height: 3,
              borderRadius: 99,
              background: 'var(--cds-alpha-2)',
              overflow: 'hidden',
            }}
          >
            <div
              style={{
                width: `${uploadProgress ?? 45}%`,
                height: '100%',
                background: 'var(--cds-text-primary)',
                transition: 'width 160ms ease',
              }}
            />
          </div>
        )}
      </div>
    )
  }

  const { head, ext } = truncateFileName(name, 24)
  return (
    <div
      data-cds="AttachmentCard"
      data-layout="chip"
      title={name}
      onClick={onClick}
      onMouseEnter={() => setHovered(true)}
      onMouseLeave={() => setHovered(false)}
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        gap: 6,
        height: 28,
        padding: '0 8px 0 6px',
        borderRadius: 8,
        background: hovered && onClick ? 'var(--cds-surface-4)' : 'var(--cds-surface-3)',
        fontSize: 13,
        color: 'var(--cds-text-primary)',
        cursor: onClick ? 'pointer' : 'default',
        animation: `cds-chip-in 200ms var(--cds-ease-enter) ${index * 35}ms both`,
        maxWidth: 260,
        ...style,
      }}
    >
      {showImagePreview ? (
        <img
          src={previewUrl}
          alt={name}
          draggable={false}
          onError={() => {
            if (previewUrl) setFailedPreviewUrl(previewUrl)
          }}
          style={{
            width: 18,
            height: 18,
            borderRadius: 4,
            objectFit: 'cover',
            flexShrink: 0,
          }}
        />
      ) : (
        <span
          style={{
            fontSize: 11,
            fontWeight: 600,
            letterSpacing: '0.03em',
            padding: '1px 5px',
            borderRadius: 4,
            background: tint.bg,
            color: tint.color,
            fontFamily: 'var(--cds-font-mono)',
            flexShrink: 0,
          }}
        >
          {badge}
        </span>
      )}
      <span
        style={{
          overflow: 'hidden',
          textOverflow: 'ellipsis',
          whiteSpace: 'nowrap',
          fontWeight: 500,
        }}
      >
        <span>{head}</span>
        {ext && <span style={{ color: 'var(--cds-text-tertiary)' }}>{ext}</span>}
      </span>
      {size && (
        <span className="tabular-nums" style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', flexShrink: 0 }}>
          {size}
        </span>
      )}
      {onRemove && (
        <button
          type="button"
          aria-label={`移除 ${name}`}
          onClick={(e) => {
            e.stopPropagation()
            onRemove()
          }}
          style={{
            border: 'none',
            background: 'transparent',
            color: 'var(--cds-text-tertiary)',
            cursor: 'pointer',
            padding: 2,
            display: 'inline-flex',
            alignItems: 'center',
            justifyContent: 'center',
            fontSize: 11,
            borderRadius: 4,
            flexShrink: 0,
          }}
        >
          <X size={11} aria-hidden="true" />
        </button>
      )}
    </div>
  )
}

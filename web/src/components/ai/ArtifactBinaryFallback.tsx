// Office / 二进制产物居中交付摘要卡（Surface 3 哑光内块，遵守 CDS 4.0 单闭合边框原则）
import { Download } from 'lucide-react'
import { ArtifactIcon } from './ArtifactIcon'
import { CdsButton } from '../ui'
import { fmtSize, formatTime } from '../../lib/format'
import {
  ARCHIVE_EXT,
  MONO,
  baseName,
  getArtifactDisplayLabel,
  getArtifactIconTone,
  getArtifactSemanticKind,
  normalizeArtifactMtimeIso,
} from './artifactModel'

export interface ArtifactBinaryFallbackProps {
  filePath: string
  size?: number
  mtime?: string | number
  disabled?: boolean
  onDownload: () => void
}

export function ArtifactBinaryFallback({
  filePath,
  size,
  mtime,
  disabled,
  onDownload,
}: ArtifactBinaryFallbackProps) {
  const kind = getArtifactSemanticKind(filePath)
  const tone = getArtifactIconTone(kind)
  const displayLabel = getArtifactDisplayLabel(filePath)
  const isoMtime = normalizeArtifactMtimeIso(mtime)
  const timeText = isoMtime ? formatTime(isoMtime) : ''

  const metaParts: string[] = [displayLabel]
  if (size != null && size > 0) metaParts.push(fmtSize(size))
  if (timeText && timeText !== '—') metaParts.push(timeText)

  return (
    <div
      data-cds="ArtifactBinaryFallback"
      className="h-full min-h-[260px] flex items-center justify-center p-6"
    >
      <div className="w-full max-w-[340px] rounded-[12px] bg-[var(--cds-surface-3)] px-6 py-7 flex flex-col items-center text-center gap-3">
        <div
          className="w-12 h-12 rounded-[12px] inline-flex items-center justify-center shrink-0"
          style={{
            background: kind === 'code' ? 'var(--cds-surface-2)' : tone.bg,
            color: tone.color,
          }}
        >
          <ArtifactIcon kind={ARCHIVE_EXT.test(filePath) ? 'archive' : kind} size={22} />
        </div>

        <div className="w-full min-w-0 flex flex-col items-center gap-1">
          <div
            title={filePath}
            className="w-full truncate text-body font-semibold text-[var(--cds-text-primary)]"
            style={{ fontFamily: MONO }}
          >
            {baseName(filePath)}
          </div>
          <div className="tabular-nums text-footnote text-[var(--cds-text-tertiary)]">
            {metaParts.join(' · ')}
          </div>
        </div>

        <p className="m-0 text-footnote text-[var(--cds-text-secondary)] leading-relaxed">
          浏览器暂不支持直接在线预览此格式，请下载后使用本地应用打开。
        </p>

        <CdsButton
          size="sm"
          variant="primary"
          icon={<Download size={14} aria-hidden="true" />}
          disabled={disabled}
          onClick={onDownload}
          className="mt-1"
        >
          下载到本地打开
        </CdsButton>
      </div>
    </div>
  )
}

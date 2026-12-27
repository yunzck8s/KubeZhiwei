import { Download, FileOutput } from 'lucide-react'
import { fmtSize } from '../../lib/format'
import { PulseRunningDot } from '../../components/ui'
import type { ClassifiedOutputFile } from './zhiweiHudModel'

export interface TurnArtifactBarProps {
  items: ReadonlyArray<ClassifiedOutputFile>
  onOpenArtifact: (path: string) => void
  onDownloadArtifact?: (path: string) => void
}

function baseName(path: string): string {
  return path.split('/').pop() ?? path
}

export function TurnArtifactBar({
  items,
  onOpenArtifact,
  onDownloadArtifact,
}: TurnArtifactBarProps) {
  if (items.length === 0) return null

  return (
    <div
      data-cds="TurnArtifactBar"
      className="zw-turn-artifact-bar"
      aria-label="本轮交付产物"
    >
      <span className="inline-flex items-center gap-1.5 text-caption font-medium text-[var(--cds-text-tertiary)] shrink-0">
        <FileOutput size={12} className="text-[var(--cds-clay)] shrink-0" aria-hidden="true" />
        <span>本轮产物</span>
      </span>

      <div className="flex flex-wrap items-center gap-1.5 min-w-0 flex-1">
        {items.map((item) => {
          const fileName = baseName(item.path)
          const changeLabel =
            item.turnChange === 'created' ? '新建' : item.turnChange === 'updated' ? '更新' : null

          return (
            <span
              key={item.path}
              className="zw-turn-artifact-chip relative overflow-hidden"
            >
              {item.streaming && (
                <span
                  aria-hidden="true"
                  className="pointer-events-none absolute inset-x-0 bottom-0 h-[2px] cds-ai-shimmer bg-[var(--cds-interact)] opacity-80"
                />
              )}
              <button
                type="button"
                onClick={() => onOpenArtifact(item.path)}
                title={`预览 ${item.path}`}
                className="inline-flex items-center gap-1.5 min-w-0 max-w-full px-2 py-1 border-0 bg-transparent text-left cursor-pointer font-[inherit]"
              >
                {item.unread && (
                  <span
                    className="w-1.5 h-1.5 rounded-full bg-[var(--cds-clay)] shrink-0"
                    aria-hidden="true"
                  />
                )}
                {item.streaming ? (
                  <PulseRunningDot />
                ) : (
                  <span className="font-mono text-caption font-semibold text-[var(--cds-text-tertiary)] shrink-0">
                    {item.typeBadge}
                  </span>
                )}
                <span className="text-footnote font-medium text-[var(--cds-text-primary)] truncate max-w-[180px]">
                  {fileName}
                </span>
                {changeLabel && (
                  <span
                    className={
                      item.turnChange === 'created'
                        ? 'px-1.5 py-0 rounded-full text-caption font-medium bg-[var(--cds-tint-brand)] text-[var(--cds-clay)] shrink-0'
                        : 'px-1.5 py-0 rounded-full text-caption font-medium bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)] shrink-0'
                    }
                  >
                    {changeLabel}
                  </span>
                )}
                {item.size != null && item.size > 0 && (
                  <span className="text-caption text-[var(--cds-text-muted)] tabular-nums shrink-0">
                    {fmtSize(item.size)}
                  </span>
                )}
              </button>

              {onDownloadArtifact && !item.streaming && (
                <button
                  type="button"
                  aria-label={`下载 ${fileName}`}
                  title={`下载 ${fileName}`}
                  onClick={() => onDownloadArtifact(item.path)}
                  className="inline-flex items-center justify-center w-6 h-6 mr-0.5 border-0 rounded-[var(--cds-radius-xs)] bg-transparent text-[var(--cds-text-tertiary)] hover:text-[var(--cds-text-primary)] hover:bg-[var(--cds-alpha-2)] cursor-pointer shrink-0 transition-colors motion-reduce:transition-none"
                >
                  <Download size={12} aria-hidden="true" />
                </button>
              )}
            </span>
          )
        })}
      </div>
    </div>
  )
}

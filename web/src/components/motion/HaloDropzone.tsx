// Adapted from Cult UI `halo-dropzone` (MIT) onto KubeZhiwei CDS 4.0 tokens.
// Subtle halo drag-over indicator for composer/upload panels; reduced-motion safe.
import type { ReactNode } from 'react'
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { Upload } from 'lucide-react'
import { cn } from '../../lib/cn'
import { SPRING_TACTILE } from '../../lib/motion'

export interface HaloDropzoneProps {
  active: boolean
  title?: string
  description?: string
  icon?: ReactNode
  className?: string
}

export function HaloDropzone({
  active,
  title = '松开以上传附件',
  description = '支持日志文本、配置文件与图片截图',
  icon,
  className,
}: HaloDropzoneProps) {
  const reduced = useReducedMotion()

  return (
    <AnimatePresence>
      {active && (
        <motion.div
          key="halo-dropzone"
          data-cds="HaloDropzone"
          initial={reduced ? false : { opacity: 0, scale: 0.985 }}
          animate={{ opacity: 1, scale: 1 }}
          exit={reduced ? undefined : { opacity: 0, scale: 0.985 }}
          transition={reduced ? { duration: 0 } : SPRING_TACTILE}
          className={cn(
            'pointer-events-none absolute inset-0 z-30 flex items-center justify-center rounded-[inherit]',
            'bg-[color-mix(in_srgb,var(--cds-surface-2)_88%,transparent)]',
            'ring-2 ring-inset ring-[var(--cds-interact)]',
            'shadow-[inset_0_0_28px_-6px_color-mix(in_srgb,var(--cds-interact)_42%,transparent)]',
            className,
          )}
        >
          <div className="flex flex-col items-center gap-1.5 text-center px-4">
            <span className="inline-flex h-9 w-9 items-center justify-center rounded-full bg-[var(--cds-tint-interact)] text-[var(--cds-interact-text)]">
              {icon ?? <Upload size={16} aria-hidden="true" />}
            </span>
            <span className="text-body font-semibold text-[var(--cds-interact-text)]">
              {title}
            </span>
            {description && (
              <span className="text-caption text-[var(--cds-text-tertiary)]">
                {description}
              </span>
            )}
          </div>
        </motion.div>
      )}
    </AnimatePresence>
  )
}

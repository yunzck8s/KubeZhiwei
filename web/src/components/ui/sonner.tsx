import type { CSSProperties } from 'react'
import { AlertTriangle, CheckCircle2, Info, Loader2, OctagonX } from 'lucide-react'
import { Toaster as Sonner, type ToasterProps } from 'sonner'

import { useOptionalApp } from '@/context/AppContext'

/**
 * KubeZhiwei CDS 4.0 Sonner v2 Toaster.
 * - Default bottom-right (`offset={{ bottom: 20, right: 20 }}`), 4 visible stacked toasts, swipe right/bottom.
 * - Accepts optional `id` / `position` / `offset` / `visibleToasts` so Zhiwei can mount a dedicated
 *   `<Toaster id="ai" position="top-right" offset={{ top: 100, right: 16 }} visibleToasts={3} />`.
 * - `--z-index: var(--cds-z-toast)` (900): above drawers/popovers, strictly below Dialog (1000).
 * - Colors strictly reference `--cds-*` tokens (Gate N3). `use-message.ts` behavior is unchanged.
 */
function Toaster({
  toastOptions,
  style,
  position = 'bottom-right',
  offset = { bottom: 20, right: 20 },
  visibleToasts = 4,
  gap = 10,
  expand = false,
  swipeDirections = ['right', 'bottom'],
  closeButton = true,
  duration = 3000,
  icons,
  ...props
}: ToasterProps) {
  const theme = useOptionalApp()?.resolvedTheme ?? 'light'
  return (
    <Sonner
      theme={theme}
      position={position}
      offset={offset}
      visibleToasts={visibleToasts}
      gap={gap}
      expand={expand}
      swipeDirections={swipeDirections}
      closeButton={closeButton}
      duration={duration}
      className="toaster group"
      icons={{
        success: <CheckCircle2 className="size-4 text-[var(--cds-success)]" />,
        info: <Info className="size-4 text-[var(--cds-info)]" />,
        warning: <AlertTriangle className="size-4 text-[var(--cds-warning)]" />,
        error: <OctagonX className="size-4 text-[var(--cds-error)]" />,
        loading: <Loader2 className="size-4 animate-spin text-[var(--cds-interact)] motion-reduce:animate-none" />,
        ...icons,
      }}
      toastOptions={{
        ...toastOptions,
        classNames: {
          toast: 'cds-popup-glass cds-toast-v2 rounded-cds shadow-popover',
          ...toastOptions?.classNames,
        },
      }}
      style={
        {
          '--normal-bg': 'var(--cds-surface-popover-glass)',
          '--normal-text': 'var(--popover-foreground)',
          '--normal-border': 'var(--border)',
          '--border-radius': 'var(--cds-radius)',
          '--z-index': 'var(--cds-z-toast)',
          '--toast-duration': `${duration}ms`,
          fontFamily: 'inherit',
          ...style,
        } as CSSProperties
      }
      {...props}
    />
  )
}

export { Toaster }

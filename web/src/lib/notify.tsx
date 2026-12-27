import type { ReactNode } from 'react'
import { toast, type ExternalToast } from 'sonner'

export interface NotifyAction {
  label: string
  onClick: () => void
}

export interface NotifyBaseOptions {
  id?: string | number
  description?: ReactNode
  duration?: number
  toasterId?: string
  action?: NotifyAction
  cancel?: NotifyAction
  onDismiss?: () => void
  onAutoClose?: () => void
}

export interface K8sMutationNotifyOptions<T> {
  /** Stable action verb, e.g. `restart`, `scale`, `delete`, `drain`. */
  action: string
  cluster?: string
  namespace?: string
  name?: string
  /** Optional custom dedup id override. Defaults to `k8s-${action}-${cluster}-${ns}-${name}`. */
  id?: string
  toasterId?: string
  loading: ReactNode
  success: ReactNode | ((data: T) => ReactNode | { message: ReactNode; description?: ReactNode; action?: NotifyAction })
  error?: ReactNode | ((err: unknown) => ReactNode | { message: ReactNode; description?: ReactNode; action?: NotifyAction })
  /** Optional deep-link actions appended on success/error. */
  links?: {
    events?: () => void
    logs?: () => void
    aiDiagnose?: () => void
  }
}

export interface UndoableNotifyOptions {
  id?: string | number
  toasterId?: string
  description?: ReactNode
  duration?: number
  undoLabel?: string
  runNowLabel?: string
  onUndo: () => void
  onCommit?: () => void
}

export const NOTIFY_DURATION = {
  copied: 1800,
  success: 3000,
  info: 3000,
  warning: 5000,
  undoable: 6000,
  error: 7000,
  mutationError: 7500,
} as const

/** Standard deep-link action builders for K8s ops notifications (DESIGN §5.2). */
export const notifyLinks = {
  events: (onClick: () => void): NotifyAction => ({ label: '查看事件', onClick }),
  logs: (onClick: () => void): NotifyAction => ({ label: '跳转日志', onClick }),
  aiDiagnose: (onClick: () => void): NotifyAction => ({ label: '让 AI 诊断', onClick }),
}

function buildToastOptions(opts: NotifyBaseOptions | undefined, defaultDuration: number): ExternalToast {
  return {
    id: opts?.id,
    toasterId: opts?.toasterId,
    description: opts?.description,
    duration: opts?.duration ?? defaultDuration,
    action: opts?.action,
    cancel: opts?.cancel,
    onDismiss: opts?.onDismiss,
    onAutoClose: opts?.onAutoClose,
    style: {
      '--toast-duration': `${opts?.duration ?? defaultDuration}ms`,
    } as React.CSSProperties,
  }
}

function formatErrMessage(err: unknown): string {
  if (err instanceof Error && err.message) return err.message
  if (typeof err === 'string' && err) return err
  return '操作失败，请稍后重试'
}

/**
 * Typed KubeZhiwei Sonner v2 notification facade.
 * Keeps `components/ui/use-message.ts` untouched for all 179 legacy callers.
 */
export const notify = {
  success(message: ReactNode, opts?: NotifyBaseOptions) {
    return toast.success(message, buildToastOptions(opts, NOTIFY_DURATION.success))
  },

  info(message: ReactNode, opts?: NotifyBaseOptions) {
    return toast.info(message, buildToastOptions(opts, NOTIFY_DURATION.info))
  },

  warning(message: ReactNode, opts?: NotifyBaseOptions) {
    return toast.warning(message, buildToastOptions(opts, NOTIFY_DURATION.warning))
  },

  error(message: ReactNode, opts?: NotifyBaseOptions) {
    return toast.error(message, buildToastOptions(opts, NOTIFY_DURATION.error))
  },

  /**
   * Deduplicated clipboard toast (`id: 'clipboard'`, `1800ms`) with mono snippet preview.
   */
  copied(snippet?: string, opts?: Omit<NotifyBaseOptions, 'id'>) {
    const trimmed = snippet?.trim()
    const preview = trimmed && trimmed.length > 64 ? `${trimmed.slice(0, 61)}…` : trimmed
    return toast.success('已复制到剪贴板', {
      ...buildToastOptions(
        {
          ...opts,
          id: 'clipboard',
          description:
            opts?.description ??
            (preview ? (
              <span className="font-mono text-caption text-[var(--cds-text-secondary)]">{preview}</span>
            ) : undefined),
        },
        NOTIFY_DURATION.copied,
      ),
    })
  },

  /**
   * Undoable destructive/bulk action toast (`6000ms`, `撤销` + `立即执行`).
   */
  undoable(message: ReactNode, opts: UndoableNotifyOptions) {
    const duration = opts.duration ?? NOTIFY_DURATION.undoable
    let settled = false
    const commit = () => {
      if (settled) return
      settled = true
      opts.onCommit?.()
    }
    const undo = () => {
      if (settled) return
      settled = true
      opts.onUndo()
    }
    return toast(message, {
      ...buildToastOptions(
        {
          id: opts.id,
          toasterId: opts.toasterId,
          description: opts.description,
          duration,
          action: { label: opts.undoLabel ?? '撤销', onClick: undo },
          cancel: opts.onCommit ? { label: opts.runNowLabel ?? '立即执行', onClick: commit } : undefined,
          onAutoClose: commit,
        },
        duration,
      ),
    })
  },

  /**
   * Deduplicated K8s mutation lifecycle toast backed by `toast.promise`.
   * Stable dedup ID: `k8s-${action}-${cluster}-${namespace}-${name}`.
   */
  k8sMutation<T>(promise: Promise<T>, opts: K8sMutationNotifyOptions<T>) {
    const dedupId =
      opts.id ??
      `k8s-${opts.action}-${opts.cluster ?? 'all'}-${opts.namespace ?? 'all'}-${opts.name ?? 'resource'}`
    const defaultLink = opts.links?.events
      ? notifyLinks.events(opts.links.events)
      : opts.links?.logs
        ? notifyLinks.logs(opts.links.logs)
        : undefined
    const errorLink = opts.links?.aiDiagnose
      ? notifyLinks.aiDiagnose(opts.links.aiDiagnose)
      : opts.links?.logs
        ? notifyLinks.logs(opts.links.logs)
        : opts.links?.events
          ? notifyLinks.events(opts.links.events)
          : undefined

    return toast.promise(promise, {
      id: dedupId,
      toasterId: opts.toasterId,
      loading: opts.loading,
      duration: Infinity,
      success: (data) => {
        const res = typeof opts.success === 'function' ? opts.success(data) : opts.success
        const isExtended = typeof res === 'object' && res !== null && 'message' in res
        return {
          message: isExtended ? res.message : res,
          description: isExtended ? res.description : undefined,
          action: isExtended ? (res.action ?? defaultLink) : defaultLink,
          duration: NOTIFY_DURATION.success,
          style: { '--toast-duration': `${NOTIFY_DURATION.success}ms` } as React.CSSProperties,
        }
      },
      error: (err) => {
        const raw = opts.error
          ? typeof opts.error === 'function'
            ? opts.error(err)
            : opts.error
          : formatErrMessage(err)
        const isExtended = typeof raw === 'object' && raw !== null && 'message' in raw
        return {
          message: isExtended ? raw.message : raw,
          description: isExtended ? raw.description : undefined,
          action: isExtended ? (raw.action ?? errorLink) : errorLink,
          duration: NOTIFY_DURATION.mutationError,
          style: { '--toast-duration': `${NOTIFY_DURATION.mutationError}ms` } as React.CSSProperties,
        }
      },
    })
  },
}

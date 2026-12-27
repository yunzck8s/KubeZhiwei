import { useCallback, useState } from 'react'
import { useZhiweiStore } from '../../stores/useZhiweiStore'
import type { SetStateAction } from 'react'
import type { PendingAttachment } from '../../components/ai/AttachmentChips'
import type { QueuedFailedMessage } from '../../components/ai/ChatComposer'

interface UploadState {
  pendingFiles: PendingAttachment[]
  queuedError: QueuedFailedMessage | null
  uploading: boolean
}

const empty: UploadState = { pendingFiles: [], queuedError: null, uploading: false }
type Paths = Record<string, string[]>

// The caller captures a destination before starting I/O. Late restores must never
// target whichever composer happens to be visible at completion.
export function useSessionUploads(userId: string, activeSessionId: string) {
  const [uploads, setUploads] = useState<Record<string, UploadState>>({})
  const [paths, setPaths] = useState<Record<string, Paths>>({})
  const key = useCallback((sid: string) => JSON.stringify([userId, sid]), [userId])
  const setAttachedPathsBySession = useCallback((update: (prev: Paths) => Paths) => {
    setPaths((prev) => ({ ...prev, [userId]: update(prev[userId] ?? {}) }))
  }, [userId])
  const forSession = useCallback((sid: string) => {
    const id = key(sid)
    const update = (fn: (prev: UploadState) => UploadState) =>
      setUploads((all) => ({ ...all, [id]: fn(all[id] ?? empty) }))
    return {
      ...(uploads[id] ?? empty),
      setPendingFiles: (files: SetStateAction<PendingAttachment[]>) =>
        update((prev) => ({ ...prev, pendingFiles: typeof files === 'function' ? files(prev.pendingFiles) : files })),
      setUploading: (uploading: boolean) => update((prev) => ({ ...prev, uploading })),
      setQueuedError: (queuedError: QueuedFailedMessage | null) => update((prev) => ({ ...prev, queuedError })),
      reset: () => {
        update(() => empty)
        setAttachedPathsBySession((prev) => ({ ...prev, [sid]: [] }))
      },
    }
  }, [key, uploads, setAttachedPathsBySession])
  const promoteUploads = useCallback((from: string, to: string) => {
    setUploads((prev) => {
      const next = { ...prev, [key(to)]: prev[key(from)] ?? empty }
      delete next[key(from)]
      return next
    })
  }, [key])

  const setPendingFiles = (files: SetStateAction<PendingAttachment[]>) => {
    const current = useZhiweiStore.getState()
    if (current.userId === userId) forSession(current.activeSessionId).setPendingFiles(files)
  }
  return { ...forSession(activeSessionId), setPendingFiles, forSession, promoteUploads,
    attachedPathsBySession: paths[userId] ?? {}, setAttachedPathsBySession }

}

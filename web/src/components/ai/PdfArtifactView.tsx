import { useEffect, useRef, useState } from 'react'
import { Download, ExternalLink } from 'lucide-react'
import { fetchAgentFileBlob } from '../../api/ai'
import { CdsButton, SkeletonBlock } from '../ui'

const baseName = (p: string) => p.split('/').pop() ?? p

export function PdfArtifactView({
  sessionId,
  path,
  onDownload,
  hideToolbar = false,
  onBlobUrlReady,
}: {
  sessionId: string
  path: string
  onDownload: () => void
  hideToolbar?: boolean
  onBlobUrlReady?: (url: string | null) => void
}) {
  const [blobUrl, setBlobUrl] = useState('')
  const [err, setErr] = useState('')
  const onBlobUrlReadyRef = useRef(onBlobUrlReady)

  useEffect(() => {
    onBlobUrlReadyRef.current = onBlobUrlReady
  }, [onBlobUrlReady])

  useEffect(() => {
    let alive = true
    let objUrl = ''
    fetchAgentFileBlob(sessionId, path)
      .then((blob) => {
        if (!alive) return
        const pdfBlob =
          blob.type === 'application/pdf' ? blob : new Blob([blob], { type: 'application/pdf' })
        objUrl = URL.createObjectURL(pdfBlob)
        setBlobUrl(objUrl)
        onBlobUrlReadyRef.current?.(objUrl)
      })
      .catch((e) => {
        if (alive) {
          setErr((e as Error).message || 'PDF 加载失败')
          onBlobUrlReadyRef.current?.(null)
        }
      })
    return () => {
      alive = false
      if (objUrl) URL.revokeObjectURL(objUrl)
      onBlobUrlReadyRef.current?.(null)
    }
  }, [sessionId, path])

  if (err) {
    return (
      <div style={{ padding: 24, textAlign: 'center' }}>
        <div style={{ color: 'var(--cds-error)', fontSize: 13, fontWeight: 500 }}>
          PDF 预览加载失败：{err}
        </div>
        <CdsButton
          size="sm"
          variant="primary"
          icon={<Download size={13} aria-hidden="true" />}
          onClick={onDownload}
          style={{ marginTop: 12, fontSize: 13, boxShadow: 'none' }}
        >
          下载 PDF 查看
        </CdsButton>
      </div>
    )
  }

  if (!blobUrl) {
    return (
      <div style={{ padding: 20 }}>
        <SkeletonBlock rows={6} label="正在加载 PDF 报告预览..." />
      </div>
    )
  }

  return (
    <div style={{ display: 'flex', flexDirection: 'column', height: '100%', minHeight: 0 }}>
      {!hideToolbar && (
        <div
          style={{
            flex: 'none',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 8,
            padding: '6px 12px',
            background: 'var(--cds-surface-3)',
            borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
            fontSize: 12,
            color: 'var(--cds-text-secondary)',
          }}
        >
          <span>PDF 文档预览（浏览器内置阅读器）</span>
          <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            <CdsButton
              size="xs"
              variant="secondary"
              icon={<ExternalLink size={11} aria-hidden="true" />}
              onClick={() => window.open(blobUrl, '_blank', 'noopener,noreferrer')}
            >
              新窗口打开
            </CdsButton>
            <CdsButton
              size="xs"
              variant="secondary"
              icon={<Download size={11} aria-hidden="true" />}
              onClick={onDownload}
            >
              下载
            </CdsButton>
          </div>
        </div>
      )}
      <iframe
        src={blobUrl}
        title={baseName(path)}
        style={{
          flex: 1,
          width: '100%',
          minHeight: 0,
          border: 'none',
          display: 'block',
          background: 'var(--cds-surface-1)',
        }}
      />
    </div>
  )
}

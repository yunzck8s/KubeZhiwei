// 产物面板的图片预览（从 ArtifactPanel.tsx 拆出，只搬不改，无 antd）
import { useEffect, useState } from 'react'
import { SkeletonBlock, useMediaLightbox } from '../ui'
import { fetchAgentFileBlob } from '../../api/ai'
import { baseName } from './artifactModel'

export function ArtifactImgView({ sessionId, path }: { sessionId: string; path: string }) {
  const { openLightbox } = useMediaLightbox()
  const [url, setUrl] = useState('')
  const [err, setErr] = useState('')
  useEffect(() => {
    let alive = true
    let objUrl = ''
    fetchAgentFileBlob(sessionId, path)
      .then((b) => {
        if (!alive) return
        objUrl = URL.createObjectURL(b)
        setUrl(objUrl)
      })
      .catch((e) => {
        if (alive) setErr((e as Error).message)
      })
    return () => {
      alive = false
      if (objUrl) URL.revokeObjectURL(objUrl)
    }
  }, [sessionId, path])
  if (err) {
    return (
      <div style={{ padding: 20, color: 'var(--cds-error)', fontSize: 13, fontWeight: 500 }}>
        加载失败：{err}
      </div>
    )
  }
  if (!url) {
    return (
      <div style={{ padding: 20 }}>
        <SkeletonBlock rows={5} label="正在加载图片预览..." />
      </div>
    )
  }
  return (
    <div style={{ padding: 16 }}>
      <img
        src={url}
        alt={baseName(path)}
        title="点击进入光标锚点画廊缩放检视"
        onClick={() => openLightbox({ src: url, title: baseName(path) })}
        style={{
          maxWidth: '100%',
          display: 'block',
          margin: '0 auto',
          cursor: 'zoom-in',
          borderRadius: 8,
        }}
      />
    </div>
  )
}

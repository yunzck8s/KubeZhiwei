// 文件树用图标（ArtifactPanel）。统一 stroke=currentColor，便于随文字色变化。
import type { CSSProperties } from 'react'

type IconProps = { size?: number; style?: CSSProperties; strokeWidth?: number }

function S({ size = 17, style, children, strokeWidth = 1.9 }: IconProps & { children: React.ReactNode }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={strokeWidth}
      strokeLinecap="round"
      strokeLinejoin="round"
      style={style}
    >
      {children}
    </svg>
  )
}

export const IconRefresh = (p: IconProps) => (
  <S strokeWidth={2} {...p}>
    <path d="M21 12a9 9 0 1 1-2.6-6.4" />
    <path d="M21 4v5h-5" />
  </S>
)

export const IconFolder = (p: IconProps) => (
  <S {...p}>
    <path d="M20 20a2 2 0 0 0 2-2V8a2 2 0 0 0-2-2h-7.9a2 2 0 0 1-1.69-.9L9.6 3.9A2 2 0 0 0 7.93 3H4a2 2 0 0 0-2 2v13a2 2 0 0 0 2 2z" />
  </S>
)

export const IconFile = (p: IconProps) => (
  <S {...p}>
    <path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z" />
    <path d="M14 2v6h6" />
  </S>
)

// 停止（实心方块）。语义必须是「停」而不是「暂停」——点下去是把 agent 回合硬停掉，
// 不存在恢复；用 PauseOutlined 会让人以为还能继续。
export const IconStop = ({ size = 12, style }: { size?: number; style?: CSSProperties }) => (
  <svg width={size} height={size} viewBox="0 0 24 24" fill="currentColor" style={style} aria-hidden>
    <rect x="5" y="5" width="14" height="14" rx="2.5" />
  </svg>
)

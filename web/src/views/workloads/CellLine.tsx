// 表格单元格里放等宽字体（Mono / MiddleEllipsisMono）时的行盒钉扎：
// 行内等宽字体放进 13px 单元格会把行盒撑到 21px，表格行多出 1px；包进 1lh 高的 flex 行里把行盒钉在一行正文高（DESIGN §3 行高两档）。
import type { ReactNode } from 'react'

export function CellLine({ children }: { children: ReactNode }) {
  return <div className="flex h-[1lh] min-w-0 items-center [&>*]:min-w-0">{children}</div>
}
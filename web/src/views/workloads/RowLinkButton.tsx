// 表格行内的文字链接式操作（原 antd Typography.Link onClick）：ghost 小按钮 + 交互色文字。
// 按钮 24px 高于一行正文，放进 1lh 高的容器里，上下各溢出 2px 而不撑高所在表格行。
import type { ReactNode } from 'react'
import { CdsButton } from '../../components/ui'

export function RowLinkButton({ children, onClick }: { children: ReactNode; onClick: () => void }) {
  return (
    <span className="inline-flex h-[1lh] items-center align-top">
      <CdsButton variant="ghost" size="xs" onClick={onClick} style={{ color: 'var(--cds-interact-text)', paddingInline: 4 }}>
        {children}
      </CdsButton>
    </span>
  )
}

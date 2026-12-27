import { Button as ButtonPrimitive } from '@base-ui/react/button'
import type { VariantProps } from 'class-variance-authority'
import { Loader2 } from 'lucide-react'

import { cn } from '@/lib/cn'
import { buttonVariants } from './button-variants'
import { useReadonly } from './readonly-context'

export type ButtonProps = Omit<ButtonPrimitive.Props, 'className'> &
  VariantProps<typeof buttonVariants> & {
    className?: string
    /** loading：显示旋转图标并禁用（animate-spin，prefers-reduced-motion 下停转） */
    loading?: boolean
    /** 非写操作（取消/关闭/展开/复制/重试/翻页）：不受 ReadonlyContext 禁用，见 readonly-context.ts */
    ignoreReadonly?: boolean
  }

/**
 * shadcn/ui Button（Base UI 版），按 CDS 4.0（DESIGN.md）定义（变体表见 button-variants.ts）：
 * - 变体与 <CdsButton> 对应（含 onContent）；颜色全部来自 --cds-* 令牌；
 * - 固定刻度换成 --cds-h-control* / --cds-font-size-* / --cds-radius（门禁 N7）；
 * - 读取 ReadonlyContext，只读账号一律禁用且不会被显式 disabled={false} 覆盖（门禁 N5）。
 * 与 CdsButton 保持统一：brand 具备陶土色投影抬升；统一按压缩放 0.975（motion-reduce 禁用缩放）。
 */
function Button({ className, variant, size, disabled, loading, ignoreReadonly = false, children, ...props }: ButtonProps) {
  const readonly = useReadonly()
  return (
    <ButtonPrimitive
      data-slot="button"
      data-variant={variant ?? 'secondary'}
      data-size={size ?? 'md'}
      disabled={Boolean(disabled) || Boolean(loading) || (readonly && !ignoreReadonly)}
      className={cn(buttonVariants({ variant, size }), className)}
      {...props}
    >
      {loading ? <Loader2 aria-hidden="true" className="animate-spin motion-reduce:animate-none" /> : null}
      {children}
    </ButtonPrimitive>
  )
}

export { Button }

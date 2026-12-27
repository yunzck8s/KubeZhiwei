// 新建 Deployment 表单的校验模型（zod）。规则与提示文字沿用迁移前 CreateDeployment.tsx 的 validate()，逐条一一对应：
// 原先按顺序返回「第一条错误」并用 toast 提示，现在每条规则挂到对应字段上，显示在字段下方（aria-describedby 关联）。
// 表单值保持字符串（与迁移前的 useState 一致），提交时再 Number()/trim() 转换，保证边界行为不变。
import { z } from 'zod'

// K8s quantity 轻量校验：CPU 如 500m / 0.5 / 1；内存如 512Mi / 1Gi / 134217728
export const CPU_RE = /^\d+(\.\d+)?m?$/
export const MEM_RE = /^\d+(\.\d+)?(Ki|Mi|Gi|Ti|Pi|Ei)?$/
// RFC 1123 子域名（小写字母/数字/中划线）
export const NAME_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/

const intInRange = (raw: string, min: number, max: number) => {
  const n = Number(raw)
  return Number.isInteger(n) && n >= min && n <= max
}

export const labelRowSchema = z.object({ k: z.string(), v: z.string() })

export const createDeploymentSchema = z
  .object({
    name: z.string().refine((v) => NAME_RE.test(v.trim()), '名称必填，仅限小写字母/数字/中划线（RFC 1123）'),
    ns: z.string().min(1, '请选择命名空间'),
    replicas: z.string().refine((v) => intInRange(v, 1, Infinity), '副本数需为不小于 1 的整数'),
    image: z.string().refine((v) => v.trim() !== '', '镜像地址必填'),
    containerPort: z.string().refine((v) => intInRange(v, 1, 65535), '容器端口需为 1-65535 的整数'),
    cpu: z.string().refine((v) => CPU_RE.test(v.trim()), 'CPU 格式不正确，如 500m、0.5、1'),
    memory: z.string().refine((v) => MEM_RE.test(v.trim()), '内存格式不正确，如 512Mi、1Gi'),
    hostNetwork: z.boolean(),
    hostPort: z.boolean(),
    dnsPolicy: z.string(),
    hc: z.boolean(),
    hcPath: z.string(),
    labels: z.array(labelRowSchema).superRefine((rows, ctx) => {
      // 与迁移前相同：只报第一条（至少一行 → 键值都填 → 键不重复），错误挂在 labels 整体上
      const filled = rows.filter((l) => l.k.trim() || l.v.trim())
      if (filled.length === 0) {
        ctx.addIssue({ code: 'custom', message: '至少填写一行标签（将同时作为 selector 与 Pod 标签）' })
      } else if (filled.some((l) => !l.k.trim() || !l.v.trim())) {
        ctx.addIssue({ code: 'custom', message: '标签的键与值均需填写' })
      } else {
        const keys = filled.map((l) => l.k.trim())
        if (new Set(keys).size !== keys.length) ctx.addIssue({ code: 'custom', message: '标签键不能重复' })
      }
    }),
  })
  // 字段联动：健康检查开启时，检查路径必填且以 / 开头（关闭时不校验）
  .superRefine((v, ctx) => {
    if (v.hc && !v.hcPath.trim().startsWith('/')) {
      ctx.addIssue({ code: 'custom', path: ['hcPath'], message: '健康检查路径必填，且以 / 开头' })
    }
  })

export type CreateDeploymentValues = z.input<typeof createDeploymentSchema>

// 新建 Service 表单的校验模型（zod）。规则与提示文字沿用迁移前 CreateService.tsx 的 validate()：
// issue 按 名称 → 命名空间 → 服务端口 → 容器端口 → NodePort → 标签 的固定顺序产生（与旧 validate() 的返回顺序一致，第一条 issue 就是旧版会报的那一条）；页面在各字段下方同时显示全部错误。
import { z } from 'zod'

// RFC 1123 子域名（小写字母/数字/中划线）
export const NAME_RE = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/

export const CREATE_SERVICE_MESSAGES = {
  name: '名称必填，仅限小写字母/数字/中划线（RFC 1123）',
  namespace: '请选择命名空间',
  port: '服务端口需为 1-65535 的整数',
  containerPort: '容器端口需为 1-65535 的整数',
  nodePort: 'NodePort 需在 30000-32767 范围内，或留空自动分配',
  labelsEmpty: '至少填写一行标签（将作为 selector 匹配 Pod）',
  labelsBlank: '标签的键与值均需填写',
  labelsDuplicate: '标签键不能重复',
} as const

const isPort = (v: number | null) => v !== null && Number.isInteger(v) && v >= 1 && v <= 65535

// shortcut: 全部跨字段规则放在一个 superRefine 里，保证 issue 顺序固定且与旧 validate() 一致；字段级规则会受 zod 的短路行为影响顺序。
export const createServiceSchema = z
  .object({
    name: z.string(),
    namespace: z.string(),
    type: z.string(),
    port: z.number().nullable(),
    containerPort: z.number().nullable(),
    nodePort: z.number().nullable(),
    labels: z.array(z.object({ k: z.string(), v: z.string() })),
  })
  .superRefine((f, ctx) => {
    const M = CREATE_SERVICE_MESSAGES
    const add = (path: string, message: string) => ctx.addIssue({ code: 'custom', path: [path], message })
    if (!NAME_RE.test(f.name.trim())) add('name', M.name)
    if (!f.namespace) add('namespace', M.namespace)
    if (!isPort(f.port)) add('port', M.port)
    if (!isPort(f.containerPort)) add('containerPort', M.containerPort)
    if (f.type === 'NodePort' && f.nodePort !== null) {
      if (!Number.isInteger(f.nodePort) || f.nodePort < 30000 || f.nodePort > 32767) add('nodePort', M.nodePort)
    }
    const rows = f.labels.filter((l) => l.k.trim() || l.v.trim())
    if (rows.length === 0) return add('labels', M.labelsEmpty)
    if (rows.some((l) => !l.k.trim() || !l.v.trim())) return add('labels', M.labelsBlank)
    const keys = rows.map((l) => l.k.trim())
    if (new Set(keys).size !== keys.length) add('labels', M.labelsDuplicate)
  })

export type CreateServiceValues = z.input<typeof createServiceSchema>

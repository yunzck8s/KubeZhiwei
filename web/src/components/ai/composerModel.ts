// ChatComposer 的纯模型：指令 / 引用类型、内置斜杠指令表、粘贴文件名规范化（R4-AI-C 从 ChatComposer.tsx 原样搬出，逻辑不变）
import { isImageAttachmentName } from '../ui'
import type { SlashOptionItem } from './ComposerTriggerPopover'

export type ComposerClientCommand = 'new' | 'clear' | 'workspace' | 'ask' | 'auto'

export interface QueuedFailedMessage {
  text: string
  error: string
}

export const MAX_MENTIONS = 256
export const TRAILING_PUNCT_RE = /[.,;:!?'"\u3001\u3002\uFF0C\uFF1B\uFF1A\uFF01\uFF1F\u2026]+$/

export interface SlashOption extends SlashOptionItem {
  clientCmd?: ComposerClientCommand
  promptTemplate?: string
}

export const BUILTIN_SLASH_OPTIONS: SlashOption[] = [
  { id: 'cmd:new', name: 'new', desc: '新建一段空白诊断会话', kind: 'client', clientCmd: 'new' },
  { id: 'cmd:workspace', name: 'workspace', desc: '展开或收起右侧进度与产物面板', kind: 'client', clientCmd: 'workspace' },
  { id: 'cmd:ask', name: 'ask', desc: '切换至「请求批准」模式（写操作与命令始终询问）', kind: 'client', clientCmd: 'ask' },
  { id: 'cmd:auto', name: 'auto', desc: '切换至「帮我批准」模式（仅风险操作请求确认）', kind: 'client', clientCmd: 'auto' },
  { id: 'cmd:clear', name: 'clear', desc: '清空当前输入框与已挂载胶囊', kind: 'client', clientCmd: 'clear' },
  {
    id: 'tpl:investigate',
    name: 'investigate',
    desc: '全面巡检异常工作负载、重启事件与近期活跃告警',
    kind: 'template',
    promptTemplate: '请全面巡检集群内异常工作负载、近期 Warning 事件与活跃告警，定位潜在根因并给出修复建议。',
  },
  {
    id: 'tpl:oom',
    name: 'oom',
    desc: '排查 OOMKilled 容器、内存水位与节点资源瓶颈',
    kind: 'template',
    promptTemplate: '请排查是否存在 OOMKilled 容器或内存接近 Limit 的工作负载，并分析潜在内存泄漏与容量风险。',
  },
  {
    id: 'tpl:network',
    name: 'network',
    desc: '排查 Service / Endpoints / Ingress 连通性与 5xx 流量异常',
    kind: 'template',
    promptTemplate: '请检查 Service 与 Endpoints 映射、Ingress 路由配置及近期接口延迟或 5xx 流量异常。',
  },
]

export interface ScopedWorkloadRef {
  ns: string
  name: string
}

function extFromMime(mime: string): string {
  const sub = (mime.split('/')[1] ?? '').toLowerCase().split(';')[0].trim()
  if (sub === 'jpeg') return 'jpg'
  if (sub === 'svg+xml') return 'svg'
  if (sub && /^[a-z0-9]+$/.test(sub)) return sub
  return 'png'
}

/** 剪贴板粘贴截图默认名规范化，避免多次粘贴覆盖同名 `image.png` */
export function normalizePastedFile(file: File, seq: number): File {
  const rawName = (file.name || '').trim()
  const isGenericClipboardName = !rawName || /^(image|clipboard|screenshot|paste|pasted)?(\.[a-z0-9]+)?$/i.test(rawName)
  if (!isGenericClipboardName) return file
  const dotIdx = rawName.lastIndexOf('.')
  const rawExt = dotIdx > 0 ? rawName.slice(dotIdx + 1).toLowerCase() : ''
  const ext = rawExt || extFromMime(file.type || 'image/png')
  const isImg = (file.type || '').startsWith('image/') || isImageAttachmentName(rawName, file.type)
  const prefix = isImg ? 'pasted-image' : 'pasted-file'
  const d = new Date()
  const pad = (n: number) => String(n).padStart(2, '0') // taste-skill-ignore: clock timestamp
  const stamp = `${d.getFullYear()}${pad(d.getMonth() + 1)}${pad(d.getDate())}-${pad(d.getHours())}${pad(d.getMinutes())}${pad(d.getSeconds())}`
  const nextName = `${prefix}-${stamp}-${seq}.${ext}`
  try {
    return new File([file], nextName, {
      type: file.type || (isImg ? `image/${ext === 'jpg' ? 'jpeg' : ext}` : 'application/octet-stream'),
      lastModified: file.lastModified || Date.now(),
    })
  } catch {
    return file
  }
}

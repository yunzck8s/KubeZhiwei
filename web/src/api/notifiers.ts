// 通知渠道端点封装。映射 controller/notifier.go 注册的路由。
// 配置文件的地址为默认只读（source=config），平台添加的地址（source=custom）可增删。
import { rawGet, rawSend } from './client'

// GET /api/notifiers；url 已被后端掩码（query 变 ?***）
export interface NotifierView {
  id?: string
  type: 'wechat' | 'dingtalk' | 'feishu'
  url: string
  remark?: string
  source: 'config' | 'custom'
  enabled: boolean
  created_at?: string
}

export const getNotifiers = () =>
  rawGet<{ items: NotifierView[]; total: number }>('/api/notifiers')

// 400 时 msg 含具体原因（如「该地址已存在」），由调用方展示
export const createNotifier = (body: { type: NotifierView['type']; url: string; remark?: string }) =>
  rawSend<NotifierView>('POST', '/api/notifiers', body)

export const deleteNotifier = (id: string) =>
  rawSend<null>('DELETE', `/api/notifiers/${encodeURIComponent(id)}`)

// Location 规则草稿纯函数：新建预填（继承 Chart `/` 模板的高级配置）与 proxy_set_header 键值编辑。
import type { ChartDefaultLocation, NginxLocationRule } from '../../api/nginxGateway.ts'

export interface HeaderRow { key: string; value: string }

export function emptyLocation(defaultUpstream: string): NginxLocationRule {
  return {
    path: '/api/',
    modifier: '^~',
    target_type: defaultUpstream ? 'upstream' : 'proxy_url',
    upstream_name: defaultUpstream || undefined,
    proxy_url: defaultUpstream ? undefined : 'http://127.0.0.1:8080',
    websocket: false,
    buffering: true,
  }
}

export function rootDefaultRule(defaults?: ChartDefaultLocation[]): NginxLocationRule | undefined {
  return defaults?.find((d) => d?.rule && d.rule.path === '/' && d.rule.modifier === '')?.rule
}

// 新建 Location 以当前站点 Chart `/` 规则作为代理高级配置模板（包体、三超时、WS、buffering、
// 转发 Header、附加指令），匹配规则沿用安全默认 `/api/` + `^~`，转发目标沿用现有选择逻辑；
// 根模板没有 URI 时不带入重写前缀。模板不可用时返回基础默认草稿，不伪造 Chart 默认值。
export function buildNewLocationDraft(defaultUpstream: string, defaults?: ChartDefaultLocation[]): NginxLocationRule {
  const draft = emptyLocation(defaultUpstream)
  const root = rootDefaultRule(defaults)
  if (!root) return draft
  return {
    ...draft,
    client_max_body_size: root.client_max_body_size ?? draft.client_max_body_size,
    proxy_connect_timeout: root.proxy_connect_timeout ?? draft.proxy_connect_timeout,
    proxy_send_timeout: root.proxy_send_timeout ?? draft.proxy_send_timeout,
    proxy_read_timeout: root.proxy_read_timeout ?? draft.proxy_read_timeout,
    websocket: root.websocket ?? draft.websocket,
    buffering: root.buffering ?? draft.buffering,
    proxy_set_headers: root.proxy_set_headers ? { ...root.proxy_set_headers } : draft.proxy_set_headers,
    extra_directives: root.extra_directives ?? draft.extra_directives,
    proxy_pass_path: root.proxy_pass_path || draft.proxy_pass_path,
  }
}

export function headersToRows(headers?: Record<string, string>): HeaderRow[] {
  return Object.entries(headers ?? {}).map(([key, value]) => ({ key, value }))
}

// 空键行跳过；重名键后写覆盖先写，与对象赋值语义一致；无有效键时返回 undefined 保持字段缺席。
export function rowsToHeaders(rows: HeaderRow[]): Record<string, string> | undefined {
  const record: Record<string, string> = {}
  for (const row of rows) {
    const key = row.key.trim()
    if (!key) continue
    record[key] = row.value
  }
  return Object.keys(record).length > 0 ? record : undefined
}

// 思考正文里偶发的 <<TAG>> / <</TAG>> 控制标记（名称至少 3 个大写字母或数字、下划线）。
// 只删除标记本身，不截断标记后面的正文。live 时再藏住结尾还没写完的半截，
// 避免流式输出把标记一闪而过；已经写成 <<EOF 这种没有 '>' 的 heredoc 尾巴保留。

const COMPLETE_MARKER_RE = /<<\/?[A-Z][A-Z0-9_]{2,}>>/g

function stripTrailingPartialMarker(text: string): string {
  const start = text.lastIndexOf('<<')
  if (start < 0) return text
  const tail = text.slice(start)
  if (tail.includes('\n')) return text
  // <<EOF：shell heredoc 常见定界符，不按控制标记隐藏。
  if (tail === '<<EOF') return text
  if (!/^<<\/?(?:[A-Z][A-Z0-9_]*)?>?$/.test(tail)) return text
  return text.slice(0, start)
}

/** 去掉思考标记。live 为真时同时去掉结尾未闭合的半截标记，再把三个以上连续换行压成两个。 */
export function sanitizeThinking(raw: string, options: { live: boolean }): string {
  let text = raw.replace(COMPLETE_MARKER_RE, '')
  if (options.live) text = stripTrailingPartialMarker(text)
  return text.replace(/\n{3,}/g, '\n\n').trim()
}

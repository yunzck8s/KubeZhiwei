// Markdown 代码围栏的展示口径：无语言或纯文本围栏显示「文本」，至少两行含框线字符时按示意图展示（去行号、不折行）。
// 只有一行分隔线（如日志里的 ────）不算示意图，长日志仍可折行。
// 中文与框线混排时，等宽字体里中文宽度不是正好 2 个拉丁字符，列对齐无法保证。
const PLAIN_LANGS = new Set(['', 'text', 'plaintext', 'txt'])
const BOX_DRAWING = /[\u2500-\u257F]/

export interface CodeFenceDisplay {
  /** 传给高亮器的语言。 */
  language: string
  /** 代码块顶栏标签。 */
  label: string
  /** 框线示意图：去行号、横向滚动不折行。 */
  diagram: boolean
}

export function resolveCodeFenceDisplay(lang: string, code: string): CodeFenceDisplay {
  const normalized = lang === 'a2ui' || lang === 'a2ui-json' ? 'json' : lang
  if (!PLAIN_LANGS.has(normalized)) return { language: normalized, label: normalized, diagram: false }
  const diagram = code.split('\n').filter((line) => BOX_DRAWING.test(line)).length >= 2
  return { language: 'plaintext', label: diagram ? '示意图' : '文本', diagram }
}

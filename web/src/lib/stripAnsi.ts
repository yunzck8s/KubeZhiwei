// 去掉容器 stdout 里的终端转义。Pod 日志面板是纯文本，不是 xterm：
// zerolog ConsoleWriter（NoColor: false）会把 ESC[36m 这类字节写进非 TTY 的 stdout，
// kubelet 原样保存。只剥完整序列；调用方须在「一行已经拼完」之后再调用，
// 避免 WebSocket 帧把 ESC[36m 从中间切开后误伤半截序列。

// 先匹配更长的 CSI（ESC[36m）和 OSC（ESC] … BEL/ST），再匹配其余单字节 Fe。
// `[` 与 `]` 不能放进单字节类，否则会把未写完的颜色码截成残缺的 `36m`。
// OSC 正文在 ESC 处停下：若只排除 BEL，同一行里后一个 ST/BEL 会把中间的正文一起吞掉。
// 不覆盖 ESC(B、ESC 7/8 和 8-bit CSI（U+009B）。把它们并进兜底类会让未完成的 ESC[ 被吃掉一个 `[`。
// 控制字节用字符常量拼进 RegExp，避免 no-control-regex 把源码里的 ESC/BEL 判为不可见字符。
const ESC = '\u001B'
const BEL = '\u0007'
const ANSI_RE = new RegExp(
  `${ESC}(?:\\[[0-?]*[ -/]*[@-~]|\\][^${BEL}${ESC}]*(?:${BEL}|${ESC}\\\\)|[@-Z\\\\^_])`,
  'g',
)

/** 去掉一行日志中的 ANSI 转义；不含 ESC 时原样返回。不剥没有 ESC 的字面量 `[36m`。 */
export function stripAnsi(text: string): string {
  if (!text.includes('\u001B')) return text
  ANSI_RE.lastIndex = 0
  return text.replace(ANSI_RE, '')
}

/**
 * 把新到的日志块拼进未换行的半行，交出已经完整的行（并剥 ANSI）。
 * 半行原样保留：颜色码可能被帧从 ESC 与 `[36m` 中间切开，未换行前不能剥。
 */
export function consumeLogChunk(partial: string, chunk: string): { lines: string[]; partial: string } {
  const parts = (partial + chunk).split('\n')
  const rest = parts.pop() ?? ''
  return { lines: parts.map(stripAnsi), partial: rest }
}

/** 流结束时把剩余半行补成最后一行。此时不会再有后续字节，可以剥。 */
export function flushLogPartial(partial: string): string[] {
  if (!partial) return []
  return [stripAnsi(partial)]
}

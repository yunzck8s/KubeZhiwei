// 把远端路径拼成「写进 SSH 终端」的 cd 命令。路径来自被管主机上的文件名，不可信：
// 文件名可以含 Ctrl-C(\x03) / Ctrl-U(\x15) / ESC / 换行等字节，原样打进 PTY 会被 readline 当成编辑键，
// 截断当前命令行后把后半段当新命令执行。所以：含控制字符一律不发（返回 null）；其余整体放进单引号，内部单引号写成 '\''。
// 单引号内 $() / 反引号 / 反斜杠 / ! 都是字面量，不会被 shell 展开。

// C0（含 \t \n \r \x1b）、DEL、C1：xterm 把 C1 当控制序列处理，一并拒绝
// eslint-disable-next-line no-control-regex
const CONTROL_CHARS = /[\u0000-\u001f\u007f-\u009f]/

export function hasControlChars(text: string): boolean {
  return CONTROL_CHARS.test(text)
}

/** 返回要发给终端的整行命令（含结尾回车）；路径含控制字符时返回 null，调用方应拒绝发送并提示。 */
export function buildCdCommand(path: string): string | null {
  if (hasControlChars(path)) return null
  return `cd -- '${path.replace(/'/g, "'\\''")}'\r`
}

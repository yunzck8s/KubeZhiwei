/**
 * 同步回退写入系统剪贴板（用于非 HTTPS/localhost HTTP 内网环境，必须在用户手势同步调用栈内触发）。
 */
export function legacyCopyToClipboard(text: string): boolean {
  if (!text || typeof document === 'undefined' || !document.body) return false
  const prevActive = document.activeElement as HTMLElement | null
  const ta = document.createElement('textarea')
  ta.value = text
  ta.setAttribute('readonly', '')
  ta.style.position = 'fixed'
  ta.style.top = '-9999px'
  ta.style.left = '-9999px'
  ta.style.opacity = '0'
  ta.style.pointerEvents = 'none'
  document.body.appendChild(ta)
  if (typeof ta.focus === 'function') ta.focus({ preventScroll: true })
  if (typeof ta.select === 'function') ta.select()
  if (typeof ta.setSelectionRange === 'function') ta.setSelectionRange(0, text.length)
  try {
    return document.execCommand('copy')
  } catch {
    return false
  } finally {
    ta.remove()
    if (prevActive && typeof prevActive.focus === 'function') {
      try {
        prevActive.focus({ preventScroll: true })
      } catch {
        // ignore focus restore failure
      }
    }
  }
}

/**
 * 将文本写入系统剪贴板：
 * - HTTPS / localhost 安全上下文优先使用 Async Clipboard API，被拒时回退 execCommand('copy')；
 * - HTTP 非安全上下文直接在用户手势同步调用栈执行 execCommand('copy')；
 * - 真实写入成功返回 true，失败返回 false（绝不伪报成功）。
 */
export async function copyTextToClipboard(text: string): Promise<boolean> {
  if (!text) return false

  if (
    typeof window !== 'undefined' &&
    window.isSecureContext &&
    typeof navigator !== 'undefined' &&
    typeof navigator.clipboard?.writeText === 'function'
  ) {
    try {
      await navigator.clipboard.writeText(text)
      return true
    } catch {
      return legacyCopyToClipboard(text)
    }
  }

  return legacyCopyToClipboard(text)
}

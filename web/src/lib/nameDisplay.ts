// K8s 长标识符首尾保留、中间省略切分纯函数。
// 配合双段 Flex 布局（head: flex 0 1 auto + ellipsis；tail: flex 0 0 auto）：
// - 容器足够宽时：head 不溢出，完整无缝渲染原始全名；
// - 容器受限时：head 末尾自动出现 CSS 省略号 "…"，始终露出末尾区分段（如 Pod 随机串 "-bdcg5" 或序号 "-master-0"）。

export interface MiddleSplitParts {
  head: string
  tail: string
}

/**
 * 将长 K8s 标识符拆分为可省略前缀 `head` 与不可压缩后缀 `tail`。
 * @param raw 原始名称（如 `order-service-7d8f9c6b4-bdcg5`）
 * @param minSplitLen 小于等于此字符数时不拆分（保留整段单节点省略）
 */
export function splitMiddleIdentifier(raw?: string | null, minSplitLen = 16): MiddleSplitParts {
  const name = raw ?? ''
  const cps = Array.from(name)
  if (cps.length <= minSplitLen) {
    return { head: name, tail: '' }
  }

  const lastDash = cps.lastIndexOf('-')
  if (lastDash >= 6) {
    const tailLen = cps.length - lastDash
    // 标准 Pod 随机后缀（如 -bdcg5 长度 6）或适中末段（6..10 码点，含 CronJob 历史 Job 时间戳如 -28910400）
    if (tailLen >= 6 && tailLen <= 10) {
      return {
        head: cps.slice(0, lastDash).join(''),
        tail: cps.slice(lastDash).join(''),
      }
    }
    // 极短末段（如 StatefulSet -0 / -12 或 -pf）：尝试连同前一段保留（如 -master-0）
    if (tailLen < 6) {
      const prevDash = cps.lastIndexOf('-', lastDash - 1)
      if (prevDash >= 6 && cps.length - prevDash <= 10) {
        return {
          head: cps.slice(0, prevDash).join(''),
          tail: cps.slice(prevDash).join(''),
        }
      }
    }
  }

  // 兜底：按码点安全保留末尾 6 个字符（保证至少露出 5+ 位区分字符且不拆散代理对）
  const keep = 6
  return {
    head: cps.slice(0, cps.length - keep).join(''),
    tail: cps.slice(cps.length - keep).join(''),
  }
}

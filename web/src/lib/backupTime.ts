// Velero cron 按服务端时区解释。官方镜像是 UTC，但前端读不到 Pod 的实际时区，本地换算只作近似。

const MINUTES_PER_DAY = 24 * 60

function pad2(n: number): string {
  return String(n).padStart(2, '0')
}

/** 字段是单个整数（允许前导零）且落在闭区间内时返回该整数。 */
function singleIntField(field: string, min: number, max: number): number | null {
  if (!/^\d+$/.test(field)) return null
  const n = Number(field)
  if (!Number.isInteger(n) || n < min || n > max) return null
  return n
}

/**
 * 分、时都是单个整数时，给出 UTC 时刻与本地时刻的近似对照。
 * offsetMin 是本地相对 UTC 的分钟偏移（UTC+8 为 480）。步长、列表、范围等写法返回 null。
 */
export function cronLocalHint(expr: string, offsetMin: number): string | null {
  if (!Number.isFinite(offsetMin)) return null
  const fields = expr.trim().split(/\s+/)
  if (fields.length !== 5) return null
  const minute = singleIntField(fields[0], 0, 59)
  const hour = singleIntField(fields[1], 0, 23)
  if (minute === null || hour === null) return null
  const total = hour * 60 + minute + Math.trunc(offsetMin)
  const mod = ((total % MINUTES_PER_DAY) + MINUTES_PER_DAY) % MINUTES_PER_DAY
  const localHour = Math.floor(mod / 60)
  const localMinute = mod % 60
  return `UTC ${pad2(hour)}:${pad2(minute)} ≈ 本地 ${pad2(localHour)}:${pad2(localMinute)}`
}

/** 浏览器本地时区标签，例如 UTC+8、UTC+5:30、UTC-5。 */
export function localTzLabel(): string {
  const offsetMin = -new Date().getTimezoneOffset()
  const sign = offsetMin >= 0 ? '+' : '-'
  const abs = Math.abs(offsetMin)
  const hours = Math.floor(abs / 60)
  const minutes = abs % 60
  if (minutes === 0) return `UTC${sign}${hours}`
  return `UTC${sign}${hours}:${pad2(minutes)}`
}

import { useEffect, useState } from 'react'

/** 防抖值：输入停止 delay 毫秒后才更新返回，用于搜索关键字触发请求前的防抖。 */
export function useDebouncedValue<T>(value: T, delay = 300): T {
  const [debounced, setDebounced] = useState(value)
  if (!value && debounced !== value) {
    setDebounced(value)
  }
  useEffect(() => {
    if (!value) return
    const t = setTimeout(() => setDebounced(value), delay)
    return () => clearTimeout(t)
  }, [value, delay])
  return !value ? value : debounced
}


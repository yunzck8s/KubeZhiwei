// 资源详情抽屉的 YAML 草稿状态（Services / Storage 共用）。
import { useMemo, useState } from 'react'
import { dumpYaml } from '../lib/yamlDraft'

/** YAML 草稿：obj 变化（重新拉取）时在渲染期重置草稿；baseline 供编辑器做 diff；reset 回到当前 obj */
export function useYamlDraft(obj: object | null) {
  const baseline = useMemo(() => (obj ? dumpYaml(obj) : ''), [obj])
  const [draft, setDraft] = useState(() => (obj ? dumpYaml(obj) : ''))
  const [prev, setPrev] = useState(obj)
  if (prev !== obj) {
    setPrev(obj)
    if (obj) setDraft(dumpYaml(obj))
  }
  return { draft, setDraft, baseline, reset: () => obj && setDraft(baseline) }
}

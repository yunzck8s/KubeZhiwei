// 资源 YAML 草稿的纯函数（hooks/useYamlDraft.ts 与保存前校验共用）。
import * as yaml from 'js-yaml'

export function dumpYaml(obj: unknown): string {
  try {
    return yaml.dump(obj)
  } catch {
    return JSON.stringify(obj, null, 2)
  }
}

/** 保存前的草稿校验：返回错误文案，合法返回 null */
export function yamlDraftError(draft: string): string | null {
  let parsed: unknown
  try {
    parsed = yaml.load(draft)
  } catch (e) {
    return `YAML 解析失败：${(e as Error).message}`
  }
  return !parsed || typeof parsed !== 'object' ? 'YAML 内容无效' : null
}

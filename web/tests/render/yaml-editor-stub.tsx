// 渲染测试用的 YamlEditor 替身（真编辑器依赖 monaco，node 下加载不了）。
// 只复刻真编辑器与只读有关的那一行：readOnly || ReadonlyContext（见 src/components/YamlEditor.tsx 的 locked）。
import { useReadonly } from '../../src/components/ui/readonly-context.ts'

export default function YamlEditor({ value, readOnly = false }: { value: string; readOnly?: boolean }) {
  const scopedReadonly = useReadonly()
  return <textarea data-testid="yaml-editor" readOnly={readOnly || scopedReadonly} defaultValue={value} />
}
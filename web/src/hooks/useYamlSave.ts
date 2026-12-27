// 资源详情抽屉的 YAML 保存：先校验草稿，走通用 applyYaml，按 results[0] 判定成败；成功后调 onApplied（刷新详情 / 列表）。
import { useState } from 'react'
import { applyYaml } from '../api/k8s'
import { useMessage } from '../components/ui/use-message'
import { yamlDraftError } from '../lib/yamlDraft'

export function useYamlSave({ cluster, draft, onApplied }: { cluster: string; draft: string; onApplied?: () => void }) {
  const message = useMessage()
  const [saving, setSaving] = useState(false)

  async function save() {
    const bad = yamlDraftError(draft)
    if (bad) {
      message.error(bad)
      return
    }
    setSaving(true)
    try {
      const resp = await applyYaml(draft, cluster)
      const r0 = resp.results?.[0]
      if (!r0 || r0.action === 'failed') {
        message.error(r0?.error || '应用失败')
        return
      }
      message.success(`已保存并应用 YAML（${r0.action === 'created' ? '已创建' : '已更新'} ${r0.name}）`)
      onApplied?.()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  return { saving, save }
}

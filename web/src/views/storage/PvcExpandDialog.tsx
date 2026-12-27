// PVC 扩容弹窗（来自原 Storage.tsx 的 PvcExpandModal）。
import { useState } from 'react'
import { ConfirmationDialog, Mono } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { NumberInput } from '../../components/ui/number-input'
import { Select } from '../../components/ui/select'
import { Text } from '../../components/ui/typography'
import { useMessage } from '../../components/ui/use-message'
import { expandPVC } from '../../api/k8s'

type Unit = 'Mi' | 'Gi' | 'Ti'
const UNIT_OPTIONS = [
  { value: 'Mi', label: 'Mi' },
  { value: 'Gi', label: 'Gi' },
  { value: 'Ti', label: 'Ti' },
] as const

export function PvcExpandDialog({
  name,
  namespace,
  currentStorage,
  cluster,
  onSuccess,
  onCancel,
}: {
  name: string
  namespace: string
  currentStorage: string
  cluster: string
  onSuccess: () => void
  onCancel: () => void
}) {
  const match = /^(\d+)(Mi|Gi|Ti)?$/.exec(currentStorage.trim())
  const initNum = match ? Math.max(Number(match[1]) + 10, 1) : 20
  const initUnit = (match?.[2] as Unit) || 'Gi'
  const [sizeNum, setSizeNum] = useState<number>(initNum)
  const [unit, setUnit] = useState<Unit>(initUnit)
  const [submitting, setSubmitting] = useState(false)
  const message = useMessage()

  async function submit() {
    if (!sizeNum || sizeNum <= 0) {
      message.error('请输入有效的目标容量数值')
      return
    }
    const target = `${sizeNum}${unit}`
    setSubmitting(true)
    try {
      await expandPVC(name, namespace, target, cluster)
      message.success(`已提交 PVC ${name} 扩容至 ${target}`)
      onSuccess()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <ConfirmationDialog
      open
      title={`扩容 PVC — ${name}`}
      confirmLabel="确认扩容"
      cancelLabel="取消"
      confirmLoading={submitting}
      onClose={onCancel}
      onConfirm={() => void submit()}
    >
      <div className="flex flex-col gap-3">
        <Alert tone="info" showIcon title="PVC 容量仅支持调大不支持缩容（需底层 StorageClass 开启 allowVolumeExpansion）" />
        <div>
          <Text type="secondary" size="footnote">
            当前申请容量：
          </Text>
          <span className="ml-1.5 font-semibold">
            <Mono>{currentStorage}</Mono>
          </span>
        </div>
        <div className="flex items-center gap-2">
          <Text className="flex-none text-body">目标容量：</Text>
          <NumberInput className="w-36" aria-label="目标容量" min={1} value={sizeNum} onChange={(v) => setSizeNum(Number(v) || 1)} />
          <Select<Unit> className="w-24" aria-label="容量单位" value={unit} onValueChange={(v) => v && setUnit(v)} options={UNIT_OPTIONS} />
        </div>
      </div>
    </ConfirmationDialog>
  )
}

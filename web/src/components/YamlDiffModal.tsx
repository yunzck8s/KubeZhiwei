// 4.3 YAML 变更差异审查弹窗 (YamlDiffModal) —— Open Claude UI (CDS 2.0)
// 基于 ConfirmationDialog (size="2xl") + StreamingDiffViewer，在保存并应用 YAML 前对比集群基线与新内容。
import React from 'react'
import { ConfirmationDialog } from './cds/ConfirmationDialog'
import { StreamingDiffViewer } from './cds/StreamingDiffViewer'

export interface YamlDiffModalProps {
  open: boolean
  title?: React.ReactNode
  filename?: string
  oldYaml: string
  newYaml: string
  confirmLabel?: string
  confirmLoading?: boolean
  onClose: () => void
  onConfirm: () => void | Promise<void>
}

export function YamlDiffModal({
  open,
  title = '审查 YAML 变更差异',
  filename = 'manifest.yaml',
  oldYaml,
  newYaml,
  confirmLabel = '确认并应用变更',
  confirmLoading = false,
  onClose,
  onConfirm,
}: YamlDiffModalProps): React.JSX.Element {
  return (
    <ConfirmationDialog
      open={open}
      onClose={onClose}
      onConfirm={onConfirm}
      title={title}
      description="请核对以下 Myers LCS 行级变更差异（Unified / Split），确认无误后将提交至 Kubernetes API Server。"
      size="2xl"
      confirmLabel={confirmLabel}
      confirmLoading={confirmLoading}
    >
      <StreamingDiffViewer
        filename={filename}
        language="yaml"
        oldText={oldYaml}
        newText={newYaml}
        maxHeight={460}
      />
    </ConfirmationDialog>
  )
}

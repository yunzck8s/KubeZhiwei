// IAM 用户角色绑定「主机执行范围（host_scope）」编辑器。
// 仅在绑定角色包含 host.exec.readonly / host.exec.operate / host.ssh.exec 时渲染。
import { useState } from 'react'
import { Server } from 'lucide-react'
import type { HostScopeLike } from '../../lib/iamBindingModel'
import { CdsButton } from '../../components/ui'
import { Input } from '../../components/ui/input'
import { Switch } from '../../components/ui/switch'

export interface HostScopeEditorProps {
  rowNo: number
  value?: HostScopeLike
  defaultCluster?: string
  readOnly?: boolean
  onChange: (next: HostScopeLike) => void
}

function splitCsv(raw: string): string[] {
  return raw
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean)
}

const scopeFields = [
  { key: 'clusters', label: '主机所属集群', placeholder: '如：prod, c1' },
  { key: 'groups', label: '主机分组', placeholder: '如：K8s 节点, 中间件宿主' },
  { key: 'tags', label: '主机标签', placeholder: '如：worker, app' },
  { key: 'host_ids', label: '指定主机 ID', placeholder: '如：host-01, host-02' },
] as const

export function HostScopeEditor({
  rowNo,
  value,
  defaultCluster,
  readOnly = false,
  onChange,
}: HostScopeEditorProps) {
  const scope: HostScopeLike = value ?? {}
  const allHosts = Boolean(scope.all_hosts)
  const allowControlPlane = Boolean(scope.allow_control_plane)
  // 输入期间保留尾逗号与空格，同时让保存按钮始终取得最新的范围。
  const [draft, setDraft] = useState<{ field: keyof HostScopeLike; text: string } | null>(null)

  const patch = (next: Partial<HostScopeLike>) => {
    onChange({ ...scope, ...next })
  }

  const applyClusterNonControlPlanePreset = () => {
    const cluster = (defaultCluster ?? '').trim()
    setDraft(null)
    onChange({
      all_hosts: false,
      clusters: cluster ? [cluster] : scope.clusters ?? [],
      groups: [],
      tags: [],
      host_ids: [],
      allow_control_plane: false,
    })
  }

  const labelClass = 'mb-1 text-caption font-medium text-[var(--cds-text-tertiary)]'

  return (
    <div className="mt-2.5 flex flex-col gap-2.5 rounded-[var(--cds-radius)] bg-[var(--cds-surface-2)] p-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-1.5 text-footnote font-medium text-[var(--cds-text-primary)]">
          <Server size={13} className="text-[var(--cds-interact-text)]" aria-hidden="true" />
          <span>主机执行范围 (host_scope)</span>
        </div>
        {!readOnly && (
          <CdsButton
            size="xs"
            variant="tinted"
            onClick={applyClusterNonControlPlanePreset}
          >
            一键绑定所属集群非控制面节点
          </CdsButton>
        )}
      </div>

      <div className="flex flex-wrap items-center gap-5">
        <div className="flex items-center gap-2">
          <Switch
            size="sm"
            aria-label={`全部主机 ${rowNo}`}
            disabled={readOnly || undefined}
            checked={allHosts}
            onCheckedChange={(checked) => patch({ all_hosts: checked })}
          />
          <span className="text-footnote text-[var(--cds-text-secondary)]">允许全部主机（all_hosts）</span>
        </div>

        <div className="flex items-center gap-2">
          <Switch
            size="sm"
            aria-label={`允许控制面节点 ${rowNo}`}
            disabled={readOnly || undefined}
            checked={allowControlPlane}
            onCheckedChange={(checked) => patch({ allow_control_plane: checked })}
          />
          <span className="text-footnote text-[var(--cds-text-secondary)]">
            允许控制面节点（control_plane）
          </span>
        </div>
      </div>

      {!allHosts && (
        <div className="grid grid-cols-[repeat(auto-fit,minmax(180px,1fr))] gap-2.5">
          {scopeFields.map(({ key, label, placeholder }) => (
            <div key={key}>
              <div className={labelClass}>{label}（逗号分隔）</div>
              <Input
                aria-label={`${label} ${rowNo}`}
                disabled={readOnly || undefined}
                placeholder={placeholder}
                value={draft?.field === key ? draft.text : (scope[key] ?? []).join(', ')}
                onChange={(e) => {
                  const text = e.target.value
                  setDraft({ field: key, text })
                  patch({ [key]: splitCsv(text) })
                }}
                onBlur={() => setDraft(null)}
              />
            </div>
          ))}
        </div>
      )}
    </div>
  )
}

// 从 K8s 节点导入主机弹窗。来自 595661a 的 views/Hosts.tsx 第 125-133 行（状态）、第 414-439 行（handleImportK8sNodes）、
// 第 1537-1606 行（弹窗 JSX）、第 978-988 行（节点列表派生）与「从 K8s 节点导入」按钮的 onClick（打开时选默认凭据、清空已选节点）：antd Select / Input / InputNumber / Checkbox
// 换成 shadcn，importHostsFromK8sNodes 请求体不变。弹窗常驻挂载，凭据 / 端口 / 分组 / 自动探测在多次打开之间保留（与迁移前一致）。
import { useMemo, useState } from 'react'
import { importHostsFromK8sNodes } from '../../api/hosts'
import type { HostCredential } from '../../api/hosts'
import { getAllNodes } from '../../api/k8s'
import { ConfirmationDialog } from '../../components/ui'
import { Checkbox } from '../../components/ui/checkbox'
import { Combobox } from '../../components/ui/combobox'
import { Input } from '../../components/ui/input'
import { NumberInput } from '../../components/ui/number-input'
import { Select } from '../../components/ui/select'
import { useMessage } from '../../components/ui/use-message'
import { HostField } from '../../components/hosts/HostField'
import { useApp } from '../../context/AppContext'
import { useApi } from '../../hooks/useApi'

export function ImportK8sDialog({
  open,
  creds,
  onClose,
  onChanged,
}: {
  open: boolean
  creds: HostCredential[]
  onClose: () => void
  onChanged: () => void
}) {
  const { cluster } = useApp()
  const message = useMessage()
  const [importCredId, setImportCredId] = useState<string>('')
  const [importPort, setImportPort] = useState<number>(22)
  const [importGroup, setImportGroup] = useState<string>('K8s 节点')
  const [importAutoProbe, setImportAutoProbe] = useState<boolean>(true)
  const [importSelectedNodes, setImportSelectedNodes] = useState<string[]>([])
  const [importingNodes, setImportingNodes] = useState<boolean>(false)

  // 每次打开：凭据为空时默认选第一个，已选节点清空（原「从 K8s 节点导入」按钮的 onClick）
  const [prevOpen, setPrevOpen] = useState(false)
  if (open !== prevOpen) {
    setPrevOpen(open)
    if (open) {
      if (!importCredId && creds.length > 0) setImportCredId(creds[0].id)
      setImportSelectedNodes([])
    }
  }

  const k8sNodesQuery = useApi(() => getAllNodes(cluster), [cluster, open], {
    enabled: open,
    resetKey: cluster,
  })
  const availableK8sNodes = useMemo(() => {
    const items = k8sNodesQuery.data?.items ?? []
    return items.map((n) => {
      const name = n.metadata?.name ?? ''
      const ip = n.status?.addresses?.find((a) => a.type === 'InternalIP')?.address ?? ''
      const os = n.status?.nodeInfo?.osImage ?? ''
      return { name, ip, os }
    })
  }, [k8sNodesQuery.data])

  const handleImportK8sNodes = async () => {
    if (!importCredId) {
      message.warning('请先选择一个托管 SSH 凭据（如尚未创建，请先在「凭据库」新建集群节点统一凭据）')
      return
    }
    setImportingNodes(true)
    try {
      const res = await importHostsFromK8sNodes({
        cluster,
        credential_id: importCredId,
        group: importGroup.trim() || 'K8s 节点',
        port: importPort || 22,
        node_names: importSelectedNodes.length > 0 ? importSelectedNodes : undefined,
        auto_probe: importAutoProbe,
      })
      message.success(`成功从 K8s 集群同步导入 ${res.count} 台节点主机`)
      onClose()
      onChanged()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setImportingNodes(false)
    }
  }

  return (
    <ConfirmationDialog
      open={open}
      onClose={onClose}
      onConfirm={handleImportK8sNodes}
      title="从 K8s 集群节点一键同步导入主机"
      description="自动读取当前集群全部 Node 的 InternalIP、操作系统、内核及角色标签，并绑定统一 SSH 凭据（按 IP 幂等去重）"
      confirmLabel="立即同步并纳管"
      confirmLoading={importingNodes}
      confirmDisabled={!importCredId}
      size="lg"
    >
      <div style={{ display: 'flex', flexDirection: 'column', gap: 12 }}>
        <div style={{ display: 'flex', gap: 10 }}>
          <HostField label="绑定托管 SSH 凭据 *" style={{ flex: 2 }}>
            <Select
              placeholder="选择用于登录 K8s 节点的凭据（若为空请先到「凭据库」新建）"
              value={importCredId || null}
              onValueChange={(v) => setImportCredId(v ?? '')}
              options={creds.map((c) => ({
                value: c.id,
                label: `${c.name} (${c.username} · ${c.auth_type === 'private_key' ? '私钥' : '密码'})`,
              }))}
            />
          </HostField>
          <HostField label="目标分组" style={{ flex: 1 }}>
            <Input value={importGroup} onChange={(e) => setImportGroup(e.target.value)} />
          </HostField>
          <HostField label="SSH 端口" style={{ width: 95 }}>
            <NumberInput min={1} max={65535} value={importPort} onChange={(v) => setImportPort(Number(v) || 22)} />
          </HostField>
        </div>

        <HostField label={`选择要导入的 K8s 节点（留空默认导入全部 ${availableK8sNodes.length} 个节点）`}>
          <Combobox
            multiple
            allowClear
            placeholder={`全部集群节点 (${availableK8sNodes.length} 台)`}
            value={importSelectedNodes}
            onValueChange={(vals) => setImportSelectedNodes(vals.map(String))}
            options={availableK8sNodes.map((n) => ({
              value: n.name,
              label: `${n.name} (${n.ip}) · ${n.os}`,
            }))}
          />
        </HostField>

        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
          <Checkbox
            checked={importAutoProbe}
            aria-labelledby="import-auto-probe-label"
            onCheckedChange={setImportAutoProbe}
          />
          <span
            id="import-auto-probe-label"
            style={{ cursor: 'pointer' }}
            onClick={() => setImportAutoProbe((v) => !v)}
          >
            导入后立即并发执行 SSH 握手与 CPU / 内存 / 根分区磁盘水位采集
          </span>
        </div>
      </div>
    </ConfirmationDialog>
  )
}

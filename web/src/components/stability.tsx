// 稳定性保障共享操作面板 —— 「内存诊断」页与「工作负载详情」抽屉复用。
// 控件基于 shadcn 原语（CdsButton / Select / Combobox / Input / Badge / Alert），进度条复用 ui 的 ProgressBar。
import { useEffect, useRef, useState } from 'react'
import type { ReactNode } from 'react'
import { Check, CirclePlus, Download, X } from 'lucide-react'
import {
  dumpDownloadURL,
  getDumpConfig,
  getDumpPresignedURL,
  getDumpStatus,
  triggerDump,
} from '../api/k8s'
import type { DumpRecord, Pod } from '../api/types'
import { dumpFailure } from '../lib/dumpFailure'
import { useApi } from '../hooks/useApi'
import { MiddleEllipsisMono, Mono, ProgressBar } from './ui'
import { CdsButton } from './cds/CdsButton'
import { Alert } from './ui/alert'
import { Badge as UiBadge } from './ui/badge'
import { Combobox } from './ui/combobox'
import { Select } from './ui/select'
import { isReadonly } from '../api/auth'
import { useOptionalAuth } from '../context/AuthContext'
import { observeOperation, startOperation } from '../stores/localOperations'
import { copyTextToClipboard } from '../lib/clipboard'
import { podExecContainerOptions } from '../lib/pod'

export type ToastFn = (msg: string, tone: 'ok' | 'err') => void

// 字段标签（Pod / 容器选择器上方的小标题）
const FIELD_LABEL = 'mb-1.5 text-caption font-medium text-[var(--cds-text-tertiary)]'

/** 信息提示条 */
export function Hint({ children }: { children: ReactNode }) {
  return (
    <Alert tone="info" showIcon>
      {children}
    </Alert>
  )
}

/**
 * 可搜索的名称下拉（Pod / 容器名）：替代 antd `Select showSearch`。
 * shortcut: Combobox 的 option.label 只能是字符串，所以不再有 MiddleEllipsisMono 的中间省略与等宽标签；
 * 过长的名称在输入框里按尾部裁切（用 font-mono 对齐），等原语支持 ReactNode label 再升级。
 */
export function NameCombobox({
  names,
  value,
  onChange,
  label,
  className = 'w-[360px] max-w-full',
}: {
  names: readonly string[]
  value: string
  onChange: (v: string) => void
  /** 可访问名称 */
  label: string
  className?: string
}) {
  return (
    <div className={className}>
      <Combobox
        className="font-mono"
        aria-label={label}
        options={names.map((n) => ({ value: n, label: n }))}
        value={value || null}
        onValueChange={(v) => {
          // 输入框删空会让 Base UI 回传 null：旧版 Select showSearch 无 allowClear，删空不改已选目标，这里同样忽略
          if (v != null) onChange(String(v))
        }}
      />
    </div>
  )
}

// ===== Dump 状态展示辅助 =====
const DUMP_STATUS_LABEL: Record<string, string> = {
  pending: '等待中',
  dumping: '转储中',
  uploading: '上传中',
  completed: '已完成',
  failed: '失败',
}

// Dump 状态 → Badge tone
function dumpTagTone(s?: string): 'success' | 'error' | 'warning' | 'neutral' {
  switch (s) {
    case 'completed':
      return 'success'
    case 'failed':
      return 'error'
    case 'dumping':
    case 'uploading':
      return 'warning'
    default:
      return 'neutral'
  }
}

function dumpProgress(s?: string): number {
  switch (s) {
    case 'pending':
      return 18
    case 'dumping':
      return 48
    case 'uploading':
      return 78
    case 'completed':
    case 'failed':
      return 100
    default:
      return 6
  }
}

// ============================================================
// DumpTriggerPanel —— Pod/容器选择 + 触发转储 + 状态轮询 + 结果区
// ============================================================
export function DumpTriggerPanel({
  cluster,
  namespace,
  pods,
  lockPod,
  presignedDownloadEnabled,
  onToast,
}: {
  cluster: string
  namespace: string
  pods: Pod[]
  /** 固定 Pod（pod 类型工作负载），为 undefined 时展示 Pod 下拉 */
  lockPod?: string
  presignedDownloadEnabled?: boolean
  onToast: ToastFn
}) {
  const auth = useOptionalAuth()
  const canDownloadDump = auth?.me
    ? auth.canAccess('oom.download', { cluster, namespace, scopeLevel: 'namespace' })
    : !isReadonly()
  const dumpCfg = useApi(getDumpConfig, [], { enabled: presignedDownloadEnabled === undefined })
  const canCopyPresigned = presignedDownloadEnabled ?? (dumpCfg.data?.presigned_download_enabled === true)
  // 选择器只存用户显式选择，生效值渲染期派生：锁定场景取 lockPod，
  // 否则显式选择失效（Pod 已不在列表）时兜底第一个（避免 effect 内同步 setState）
  const [podSel, setPodSel] = useState('')
  const [containerSel, setContainerSel] = useState('')
  const podName = lockPod ?? (podSel && pods.some((p) => p.metadata?.name === podSel) ? podSel : (pods[0]?.metadata?.name ?? ''))
  const selectedPod = pods.find((p) => p.metadata?.name === podName)
  const containers = podExecContainerOptions(selectedPod?.spec)
  const container = containerSel && containers.some((c) => c.value === containerSel) ? containerSel : (containers[0]?.value ?? '')
  const [busy, setBusy] = useState(false)
  const [rec, setRec] = useState<DumpRecord | null>(null)
  const timer = useRef<ReturnType<typeof setInterval> | null>(null)

  // 提交期间离开页面时，后续状态由动态岛接管，避免在卸载后重新启动局部轮询。
  const mounted = useRef(false)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
      stopPoll()
    }
  }, [])

  function stopPoll() {
    if (timer.current) {
      clearInterval(timer.current)
      timer.current = null
    }
  }

  async function poll(dumpId: string) {
    try {
      const r = await getDumpStatus(dumpId)
      observeOperation('dump', dumpId, r.status)
      setRec(r)
      if (r.status === 'completed') {
        stopPoll()
        onToast('转储完成！', 'ok')
      } else if (r.status === 'failed') {
        stopPoll()
        onToast(`转储失败：${dumpFailure(r).reason}`, 'err')
      }
    } catch {
      /* 记录可能尚未建立，静默等待下一轮 */
    }
  }

  async function run() {
    if (!podName) {
      onToast('请选择 Pod', 'err')
      return
    }
    stopPoll()
    setBusy(true)
    try {
      const resp = await triggerDump({ cluster, namespace, pod_name: podName, container_name: container || undefined })
      startOperation({
        kind: 'dump', id: resp.dump_id, owner: auth?.me?.user.id ?? '',
        cluster, namespace, target: `${namespace}/${podName}`,
        to: `/diagnosis?dump=${encodeURIComponent(resp.dump_id)}`,
      })
      observeOperation('dump', resp.dump_id, resp.status)
      if (!mounted.current) return
      setRec({ id: resp.dump_id, status: resp.status || 'pending' } as DumpRecord)
      onToast('转储任务已创建', 'ok')
      timer.current = setInterval(() => poll(resp.dump_id), 3000)
      void poll(resp.dump_id)
    } catch (e) {
      onToast(`触发失败：${(e as Error).message}`, 'err')
    } finally {
      setBusy(false)
    }
  }

  async function copyLink() {
    if (!rec?.object_name) return
    try {
      const { url } = await getDumpPresignedURL(rec.object_name)
      const ok = await copyTextToClipboard(url)
      if (ok) {
        onToast('预签名链接已复制（60 分钟有效）', 'ok')
      } else {
        onToast('复制失败，请检查浏览器剪贴板权限', 'err')
      }
    } catch (e) {
      onToast(`获取链接失败：${(e as Error).message}`, 'err')
    }
  }

  async function downloadDump() {
    if (!rec?.object_name) return
    try {
      const url = await dumpDownloadURL(rec.object_name)
      const a = document.createElement('a')
      a.href = url
      a.download = rec.file_name || rec.object_name.split('/').pop() || 'heap.hprof'
      a.rel = 'noopener noreferrer'
      a.click()
    } catch (e) {
      onToast(`下载失败：${(e as Error).message}`, 'err')
    }
  }

  const done = rec?.status === 'completed'
  const running = rec && !done && rec.status !== 'failed'

  return (
    <div>
      <div className="flex flex-wrap items-end gap-3.5">
        {lockPod ? (
          <div className="min-w-0 max-w-full">
            <div className={FIELD_LABEL}>Pod</div>
            <MiddleEllipsisMono text={lockPod} copyable style={{ fontSize: 13, fontWeight: 600 }} />
          </div>
        ) : (
          <div className="min-w-0 max-w-full">
            <div className={FIELD_LABEL}>Pod</div>
            <NameCombobox
              label="Pod"
              names={pods.map((p) => p.metadata?.name ?? '')}
              value={podName}
              onChange={(v) => {
                setPodSel(v)
                setContainerSel('')
              }}
            />
          </div>
        )}
        <div className="w-[190px] max-w-full">
          <div className={FIELD_LABEL}>容器</div>
          <Select aria-label="容器" popupMatchWidth={false} value={container || null} onValueChange={(v) => setContainerSel(v ?? '')} options={containers} />
        </div>
        <CdsButton variant="primary" icon={<CirclePlus size="1em" />} loading={busy || !!running} disabled={busy || !podName || !!running} onClick={run}>
          {running ? '转储中…' : '执行转储'}
        </CdsButton>
      </div>

      {rec && (
        <div className="mt-4 rounded-[10px] bg-[var(--cds-surface-3)] px-4 py-[15px]">
          <div className="flex flex-wrap items-center gap-3.5">
            <span className="text-caption font-medium text-[var(--cds-text-tertiary)]">DUMP ID</span>
            <Mono style={{ fontWeight: 600, fontSize: 12 }}>{rec.id}</Mono>
            <UiBadge tone={dumpTagTone(rec.status)} icon={done ? <Check size="1em" /> : rec.status === 'failed' ? <X size="1em" /> : undefined}>
              {DUMP_STATUS_LABEL[rec.status] ?? rec.status}
            </UiBadge>
            <span className="flex-1" />
            {/* heap dump 可能含敏感数据，无 oom.download 权限不给下载入口（后端同样 403） */}
            {done && canDownloadDump && (
              <>
                <CdsButton variant="tinted" icon={<Download size="1em" />} onClick={() => void downloadDump()}>
                  下载 .hprof
                </CdsButton>
                {canCopyPresigned && <CdsButton onClick={copyLink}>复制预签名链接</CdsButton>}
              </>
            )}
          </div>
          {rec.status === 'failed' && (
            <div className="mt-2.5 text-footnote font-semibold text-[var(--cds-error)]">{dumpFailure(rec).reason} · 任务 ID {rec.id}</div>
          )}
          <div style={{ marginTop: 12 }}>
            <ProgressBar pct={dumpProgress(rec.status)} color={rec.status === 'failed' ? 'var(--cds-error)' : undefined} />
          </div>
        </div>
      )}
    </div>
  )
}

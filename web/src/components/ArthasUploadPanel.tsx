// Arthas 上传面板 —— 终端工具条「上传 Arthas」的浮层，部署预置版本并给出启动/常用命令。
// 控件基于 shadcn 原语（Select / Input / Progress / Alert / CdsButton），色值取 --cds-* 令牌。
import { useEffect, useId, useRef, useState, type ComponentProps } from 'react'
import { Upload, X } from 'lucide-react'
import { listArthasVersions, uploadArthas } from '../api/k8s'
import type { ArthasVersion, ArthasUploadProgress } from '../api/types'
import { copyTextToClipboard } from '../lib/clipboard'
import { CdsButton } from './cds/CdsButton'
import { HaloDropzone } from './motion/HaloDropzone'
import { ReadonlyDisabled } from './ui'
import { Alert } from './ui/alert'
import { Input } from './ui/input'
import { Progress } from './ui/progress'
import { Select } from './ui/select'

type Phase = 'idle' | 'uploading' | 'done'

const QUICK = [
  { k: 'thread', cmd: 'thread -n 3', desc: '最忙的 3 个线程' },
  { k: 'jad', cmd: 'jad com.example.YourClass', desc: '反编译指定类' },
  { k: 'watch', cmd: "watch com.example.YourClass yourMethod '{params,returnObj}' -x 2", desc: '观察方法入参/返回' },
  { k: 'trace', cmd: 'trace com.example.YourClass yourMethod', desc: '追踪调用链路耗时' },
]

function fmtMB(bytes: number): string {
  return (bytes / (1024 * 1024)).toFixed(1) + ' MB'
}

// 字段标签（版本 / 目录 / 命令区块上方的小标题）
const LABEL = 'mb-[5px] block text-caption font-medium tracking-[.02em] text-[var(--cds-text-secondary)]'

function ArthasUploadPanelBody({
  cluster,
  namespace,
  podName,
  container,
  connected,
  onSendCommand,
  onClose,
}: {
  cluster: string
  namespace: string
  podName: string
  container: string
  connected: boolean
  onSendCommand: (cmd: string) => void
  onClose: () => void
}) {
  const versionLabelId = useId()
  const targetDirId = useId()
  const [versions, setVersions] = useState<ArthasVersion[]>([])
  const [versionsErr, setVersionsErr] = useState('')
  const [version, setVersion] = useState('')
  const [targetDir, setTargetDir] = useState('/tmp/arthas')
  const [phase, setPhase] = useState<Phase>('idle')
  const [progress, setProgress] = useState<ArthasUploadProgress | null>(null)
  const [error, setError] = useState('')
  const [copied, setCopied] = useState('')
  const [dragHint, setDragHint] = useState(false)
  const abortRef = useRef<(() => void) | null>(null)
  const copyTimer = useRef<number | undefined>(undefined)

  useEffect(() => {
    let alive = true
    listArthasVersions(cluster)
      .then((vs) => {
        if (!alive) return
        setVersions(vs)
        const rec = vs.find((v) => v.recommended) ?? vs[0]
        if (rec) setVersion(rec.version)
      })
      .catch((e) => alive && setVersionsErr(e instanceof Error ? e.message : '加载版本失败'))
    return () => {
      alive = false
    }
  }, [cluster])

  useEffect(() => {
    return () => {
      abortRef.current?.()
      window.clearTimeout(copyTimer.current)
    }
  }, [])

  const cur = versions.find((v) => v.version === version)

  const flash = (label: string) => {
    setCopied(label)
    window.clearTimeout(copyTimer.current)
    copyTimer.current = window.setTimeout(() => setCopied(''), 1600)
  }

  const copyCmd = (cmd: string, label: string) => {
    void copyTextToClipboard(cmd).then((ok) => {
      if (ok) flash(label)
    })
    if (connected) onSendCommand(cmd)
  }

  const startUpload = () => {
    if (!version || phase === 'uploading') return
    setError('')
    setProgress(null)
    setPhase('uploading')
    abortRef.current = uploadArthas(
      { cluster, namespace, podName, container, version, targetDir },
      {
        onProgress: (p) => setProgress(p),
        onDone: () => setPhase('done'),
        onError: (msg) => {
          setError(msg)
          setPhase('idle')
        },
      },
    )
  }

  const command = `cd ${targetDir} && java -jar arthas-boot.jar`

  return (
    <div
      onDragOver={(e) => {
        if (e.dataTransfer?.types?.includes('Files')) {
          e.preventDefault()
          setDragHint(true)
        }
      }}
      onDragLeave={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node)) setDragHint(false)
      }}
      onDrop={(e) => {
        e.preventDefault()
        setDragHint(false)
      }}
      className="absolute right-0 top-full z-40 mt-2 w-[368px] max-w-[calc(100vw-32px)] overflow-hidden"
      style={{ background: 'var(--cds-surface-popover)', borderRadius: 'var(--radius-card)', boxShadow: 'var(--cds-shadow-popover)' }}
    >
      <HaloDropzone
        active={dragHint}
        title="Arthas 使用服务端预置包"
        description="暂不支持浏览器拖拽上传，请在下方选择预置版本"
      />
      {/* 头部 */}
      <div className="flex items-start justify-between px-4 pb-3 pt-4">
        <div>
          <div className="flex items-center gap-[7px] text-[14px] font-semibold text-foreground">
            <span className="inline-flex size-[22px] shrink-0 items-center justify-center rounded-[6px] bg-[var(--cds-tint-interact)] text-[var(--cds-interact)]">
              <Upload size={14} aria-hidden="true" />
            </span>
            上传 Arthas
          </div>
          <div className="mt-[3px] text-footnote font-semibold text-[var(--cds-text-tertiary)]">从服务端预置版本部署到容器</div>
        </div>
        <CdsButton size="icon" variant="ghost" ignoreReadonly icon={<X size={14} />} onClick={onClose} aria-label="关闭" />
      </div>

      <div className="px-4 pb-4">
        {versionsErr ? (
          <Alert tone="error" showIcon>
            {versionsErr}
          </Alert>
        ) : versions.length === 0 ? (
          <span className="block py-2.5 text-footnote text-[var(--cds-text-secondary)]">服务端暂无预置 Arthas 包（KUBEA_ARTHAS_DIR）。</span>
        ) : (
          <>
            {/* 版本选择 */}
            <span id={versionLabelId} className={LABEL}>ARTHAS 版本</span>
            <Select
              aria-labelledby={versionLabelId}
              className="font-mono"
              value={version || null}
              onValueChange={(v) => setVersion(v ?? '')}
              disabled={phase === 'uploading'}
              options={versions.map((v) => ({
                value: v.version,
                label: `arthas-${v.version}（${fmtMB(v.size)}）${v.recommended ? ' · 推荐版本' : ''}`,
              }))}
            />

            {/* 目标目录 */}
            <label htmlFor={targetDirId} className={`${LABEL} mt-[13px]`}>目标目录</label>
            <Input
              id={targetDirId}
              className="font-mono"
              value={targetDir}
              onChange={(e) => setTargetDir(e.target.value)}
              spellCheck={false}
              disabled={phase === 'uploading'}
            />
            {cur && (
              <span className="mt-[5px] block text-caption text-[var(--cds-text-secondary)]">
                服务端将 <b>{fmtMB(cur.size)}</b> 的包解压到该目录
              </span>
            )}

            {error && (
              <Alert tone="error" showIcon className="mt-3">
                {error}
              </Alert>
            )}

            {/* idle */}
            {phase === 'idle' && (
              <CdsButton variant="primary" className="mt-[14px] w-full" onClick={startUpload} disabled={!version || undefined}>
                开始上传
              </CdsButton>
            )}

            {/* uploading */}
            {phase === 'uploading' && (
              <div className="mt-[14px] rounded-cds bg-[var(--cds-surface-3)] p-3 ring-1 ring-[color-mix(in_srgb,var(--cds-interact)_42%,transparent)] transition-shadow duration-300 motion-safe:animate-pulse">
                <Progress percent={progress?.percent ?? 0} aria-label="上传进度" />
                <div className="mt-1.5 flex items-baseline justify-between">
                  <span className="font-mono text-caption font-medium tabular-nums text-[var(--cds-text-tertiary)]">
                    {(progress?.speed ?? 0).toFixed(1)} MB/s · 剩余 {Math.max(1, Math.round(progress?.eta ?? 1))}s
                  </span>
                  <span className="font-mono text-caption font-semibold text-[var(--cds-interact-text)]">↑ arthas-{version}.tar.gz</span>
                </div>
              </div>
            )}

            {/* done */}
            {phase === 'done' && (
              <>
                <Alert tone="success" showIcon className="mt-[14px]">
                  <span className="text-footnote">
                    已解压到 <b className="font-mono">{targetDir}</b>
                    {connected ? '，点击下方命令直接在终端启动。' : '，复制下方命令到终端启动。'}
                  </span>
                </Alert>

                <div className={`${LABEL} mb-1.5 mt-[14px]`}>启动命令</div>
                {/* 深色代码条：终端命令片段，配「执行/复制」小按钮（色值对齐 tokens.css） */}
                <div className="flex items-center gap-2 rounded-[9px] px-[11px] py-[9px]" style={{ background: 'var(--cds-surface-0)', boxShadow: 'var(--cds-sandbox-shadow)' }}>
                  <code className="flex-1 overflow-hidden text-ellipsis whitespace-nowrap font-mono text-footnote text-[var(--cds-text-secondary)]">{command}</code>
                  <CdsButton size="xs" className="shrink-0" onClick={() => copyCmd(command, '__cmd__')}>
                    {copied === '__cmd__' ? (connected ? '已执行' : '已复制') : connected ? '执行' : '复制'}
                  </CdsButton>
                </div>

                <div className={`${LABEL} mb-[7px] mt-[15px]`}>常用命令 · {connected ? '点击执行' : '点击复制'}</div>
                <div className="grid grid-cols-2 gap-[7px]">
                  {QUICK.map((q) => (
                    <CdsButton
                      key={q.k}
                      className="text-left"
                      style={{ height: 'auto', justifyContent: 'flex-start', padding: '8px 10px' }}
                      onClick={() => copyCmd(q.cmd, q.k)}
                    >
                      <span className="block">
                        <span className="block font-mono text-footnote font-medium text-[var(--cds-interact-text)]">{copied === q.k ? '✓ ' + q.k : q.k}</span>
                        <span className="mt-0.5 block whitespace-normal text-caption font-semibold text-[var(--cds-text-tertiary)]">{q.desc}</span>
                      </span>
                    </CdsButton>
                  ))}
                </div>

                <CdsButton className="mt-[13px] w-full" onClick={() => setPhase('idle')}>
                  重新上传其他版本
                </CdsButton>
              </>
            )}
          </>
        )}
      </div>
    </div>
  )
}

// 后端 arthas 版本 / 上传接口按 pod.exec（命名空间级）放行：没有该权限的账号整个面板只读（版本、目录、上传、命令按钮全禁用），只有「关闭」可点。
export function ArthasUploadPanel(props: ComponentProps<typeof ArthasUploadPanelBody>) {
  return (
    <ReadonlyDisabled perm="pod.exec" cluster={props.cluster} namespace={props.namespace} scopeLevel="namespace">
      <ArthasUploadPanelBody {...props} />
    </ReadonlyDisabled>
  )
}

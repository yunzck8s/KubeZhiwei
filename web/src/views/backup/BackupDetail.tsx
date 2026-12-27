// 备份详情（SplitWorkbench 右栏）：概要 + 日志 / 内容清单 + 从此备份恢复。
import { useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import { getVeleroBackupContents, getVeleroBackupDetail, getVeleroBackupLog } from '../../api/k8s'
import { useApi } from '../../hooks/useApi'
import { CdsButton, CdsMetaGrid, ErrorState, Loading, Mono, Spinner, WriteOnly } from '../../components/ui'
import { StatefulButton } from '../../components/motion/StatefulButton'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { Text } from '../../components/ui/typography'
import { MONO, fmtTime } from '../../lib/format'
import { PhaseBadge } from './backupParts'

type FileView = { kind: 'log' | 'contents'; loading: boolean; content: string; error: string }

export function BackupDetail({
  cluster,
  name,
  refreshSeed,
  onRestore,
}: {
  cluster: string
  name: string
  refreshSeed: number
  onRestore: (backupName: string) => void
}) {
  const [pollTick, setPollTick] = useState(0)
  const detail = useApi(() => getVeleroBackupDetail(name, cluster), [name, cluster, refreshSeed, pollTick], {
    resetKey: `${cluster}/${name}`,
  })
  const [fileView, setFileView] = useState<FileView | null>(null)
  const [prevKey, setPrevKey] = useState(`${cluster}/${name}`)
  if (prevKey !== `${cluster}/${name}`) {
    setPrevKey(`${cluster}/${name}`)
    setFileView(null)
  }

  const loadFile = (kind: 'log' | 'contents') => {
    setFileView({ kind, loading: true, content: '', error: '' })
    const fn = kind === 'log' ? getVeleroBackupLog : getVeleroBackupContents
    return fn(name, cluster)
      .then((content) => setFileView({ kind, loading: false, content, error: '' }))
      .catch((e: Error) => {
        setFileView({ kind, loading: false, content: '', error: e.message })
        throw e
      })
  }

  const spec = (detail.data?.spec ?? {}) as Record<string, unknown>
  const status = (detail.data?.status ?? {}) as Record<string, unknown>
  const phase = String(status.phase ?? '')
  const isActivePhase = phase === 'InProgress' || phase === 'New' || phase === 'Finalizing' || phase === 'Deleting'

  useEffect(() => {
    if (!isActivePhase) return
    const t = setInterval(() => {
      if (document.hidden) return
      setPollTick((x) => x + 1)
    }, 5_000)
    return () => clearInterval(t)
  }, [isActivePhase])

  const summaryRows: [string, ReactNode][] = [
    ['状态', <PhaseBadge key="p" phase={phase} />],
    ['来源策略', <Mono key="s">{String((detail.data?.metadata as Record<string, unknown> | undefined)?.labels ? ((detail.data!.metadata as { labels: Record<string, string> }).labels['velero.io/schedule-name'] ?? '手动') : '手动')}</Mono>],
    ['命名空间', <Mono key="n">{Array.isArray(spec.includedNamespaces) ? (spec.includedNamespaces as string[]).join(', ') : '—'}</Mono>],
    ['TTL', <Mono key="t">{String(spec.ttl ?? '—')}</Mono>],
    ['开始时间', fmtTime(String(status.startTimestamp ?? ''))],
    ['完成时间', fmtTime(String(status.completionTimestamp ?? ''))],
    ['过期时间', fmtTime(String(status.expiration ?? ''))],
    ['错误 / 警告', `${String(status.errors ?? 0)} / ${String(status.warnings ?? 0)}`],
  ]
  const restorable = status.phase === 'Completed'

  return (
    <div>
      {detail.loading && !detail.data ? (
        <Loading />
      ) : detail.error && !detail.data ? (
        <ErrorState message={detail.error} />
      ) : (
        <>
          <CdsMetaGrid
            columns={2}
            size="sm"
            style={{ marginBottom: 20 }}
            items={summaryRows.map(([label, value], i) => ({ key: String(i), label, value }))}
          />
          <div className="mb-[18px] flex items-center justify-between">
            <div className="flex gap-2.5">
              <StatefulButton variant="secondary" size="md" loadingLabel="拉取日志…" successLabel="已加载日志" onClick={() => loadFile('log')}>
                查看日志
              </StatefulButton>
              <StatefulButton variant="secondary" size="md" loadingLabel="拉取清单…" successLabel="已加载清单" onClick={() => loadFile('contents')}>
                查看内容清单
              </StatefulButton>
            </div>
            <WriteOnly>
              <SimpleTooltip title={restorable ? undefined : '仅 Completed 状态的备份可恢复'}>
                <span className="inline-flex">
                  <CdsButton variant="primary" disabled={!restorable} onClick={() => onRestore(name)}>
                    从此备份恢复
                  </CdsButton>
                </span>
              </SimpleTooltip>
            </WriteOnly>
          </div>

          {fileView && (
            <div>
              <Text strong className="mb-2 block text-body">
                {fileView.kind === 'log' ? '备份日志' : '备份内容清单'}
              </Text>
              {fileView.loading ? (
                <div className="flex items-center gap-2.5 p-5 text-[var(--cds-text-tertiary)]">
                  <Spinner size={16} />
                  正在从对象存储拉取（约需几秒）…
                </div>
              ) : fileView.error ? (
                <ErrorState message={fileView.error} />
              ) : (
                <pre
                  className="m-0 max-h-[420px] overflow-auto whitespace-pre-wrap break-all rounded-cds bg-[var(--cds-surface-3)] px-3.5 py-3 text-[11px] leading-[1.6]"
                  style={{ fontFamily: MONO }}
                >
                  {fileView.content || '（内容为空）'}
                </pre>
              )}
            </div>
          )}
        </>
      )}
    </div>
  )
}

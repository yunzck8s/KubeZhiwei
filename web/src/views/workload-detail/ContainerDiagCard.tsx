import { useState } from 'react'
import { Link } from 'react-router-dom'
import { ChevronDown, ChevronRight, FileText, Terminal } from 'lucide-react'
import { CdsButton, ContainerRoleTag, CopyButton, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { AgeCell } from '../../components/list'
import { age, formatDateTime } from '../../lib/format'
import type { ContainerDiag } from '../../lib/pod'
import { INFO_LINK, tagTone } from './detailShared'
import { MONO_FONT } from './workloadDetailModel'

export function ContainerDiagCard({
  diag: c,
  namespace,
  canOpenLog,
  canOpenExec,
  onOpenLog,
  onOpenExec,
}: {
  diag: ContainerDiag
  namespace: string
  canOpenLog: boolean
  canOpenExec: boolean
  onOpenLog: (previous?: boolean) => void
  onOpenExec: () => void
}) {
  const [openDrawer, setOpenDrawer] = useState<null | 'env' | 'mounts'>(null)
  const nsEnc = encodeURIComponent(namespace)
  const totalEnvCount = c.env.length + c.envFrom.length

  return (
    <div className="cds-subcard" style={{ padding: '14px 16px' }}>
      {/* 头部：容器名 + 状态徽章 + 重启数 + 镜像与快捷动作 */}
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <Mono style={{ fontSize: 14, fontWeight: 600 }}>{c.name}</Mono>
          <ContainerRoleTag isSidecar={c.isSidecar} isInit={c.isInit} />
          <Badge tone={tagTone(c.stateTone)}>{c.stateLabel}</Badge>
          {c.restartCount > 0 && (
            <Badge tone="error">
              <span className="tabular-nums">重启 {c.restartCount} 次</span>
            </Badge>
          )}
          {c.startedAt && (
            <span style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
              启动于 <AgeCell ts={c.startedAt} />
            </span>
          )}
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <div
            className="cds-copy-trigger"
            style={{
              gap: 6,
              padding: '4px 10px',
              borderRadius: 6,
              background: 'var(--cds-surface-1)',
              maxWidth: 420,
            }}
          >
            <SimpleTooltip title={c.image}>
              <span className="block min-w-0 overflow-hidden text-ellipsis whitespace-nowrap">
                <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{c.image}</Mono>
              </span>
            </SimpleTooltip>
            <CopyButton text={c.image} size="xxs" iconOnly revealOnHover title="复制镜像地址" />
          </div>
          {canOpenLog && (
            <CdsButton size="sm" icon={<FileText size="1em" />} onClick={() => onOpenLog(false)}>
              日志
            </CdsButton>
          )}
          {canOpenExec && (
            <CdsButton size="sm" icon={<Terminal size="1em" />} onClick={onOpenExec}>
              终端
            </CdsButton>
          )}
        </div>
      </div>

      {/* 上次终止 / OOM 崩溃诊断横幅 */}
      {c.lastTerminated && (
        <div
          style={{
            marginTop: 10,
            padding: '9px 12px',
            borderRadius: 8,
            background: 'var(--cds-tint-error)',
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 12,
            flexWrap: 'wrap',
          }}
        >
          <div style={{ fontSize: 12, color: 'var(--cds-error)', fontWeight: 500 }}>
            <span>上次异常终止：</span>
            <Mono style={{ fontWeight: 600 }}>{c.lastTerminated.reason}</Mono>
            <span className="tabular-nums" style={{ marginLeft: 8 }}>
              退出码 {c.lastTerminated.exitCode}
              {c.lastTerminated.signal ? ` (Signal ${c.lastTerminated.signal})` : ''}
            </span>
            {c.lastTerminated.podName && (
              <Mono style={{ marginLeft: 8, color: 'var(--cds-text-secondary)' }}>
                · Pod {c.lastTerminated.podName}
              </Mono>
            )}
            {c.lastTerminated.finishedAt && (
              <span className="tabular-nums" style={{ marginLeft: 8, color: 'var(--cds-text-secondary)' }}>
                · 结束于 {formatDateTime(c.lastTerminated.finishedAt)}（{age(c.lastTerminated.finishedAt)}前）
              </span>
            )}
            {c.lastTerminated.message && (
              <span style={{ marginLeft: 8, color: 'var(--cds-text-secondary)' }}>— {c.lastTerminated.message}</span>
            )}
          </div>
          {canOpenLog && (
            <CdsButton size="sm" variant="danger" onClick={() => onOpenLog(Boolean(c.lastTerminated?.isPrevious))}>
              {c.lastTerminated.isPrevious ? '查看崩溃前日志' : '查看容器日志'}
            </CdsButton>
          )}
        </div>
      )}

      {/* 4 列核心规格网格：端口 · 资源配额 · 探针 · 启动命令 */}
      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fit, minmax(210px, 1fr))',
          gap: 10,
          marginTop: 12,
          padding: '10px 12px',
          borderRadius: 8,
          background: 'var(--cds-surface-1)',
        }}
      >
        <div>
          <div style={{ fontSize: 11, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 4 }}>
            端口映射 (Ports)
          </div>
          {c.ports.length === 0 ? (
            <Mono style={{ fontSize: 12, color: 'var(--cds-text-muted)' }}>未声明端口</Mono>
          ) : (
            <div className="flex flex-wrap gap-1">
              {c.ports.map((p, idx) => (
                <Badge key={idx} size="sm" tone={p.hostPort ? 'warning' : 'neutral'} style={{ fontFamily: MONO_FONT }}>
                  {p.name ? `${p.name}:` : ''}{p.containerPort}{p.hostPort ? ` (宿主机:${p.hostPort})` : ''}/{p.protocol}
                </Badge>
              ))}
            </div>
          )}
        </div>

        <div>
          <div style={{ fontSize: 11, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 4 }}>
            资源配额 (Requests / Limits)
          </div>
          <Mono style={{ display: 'block', fontSize: 12, color: 'var(--cds-text-secondary)' }}>
            CPU: {c.resources.reqCpu || '—'} / {c.resources.limCpu || '—'}
          </Mono>
          <Mono style={{ display: 'block', fontSize: 12, color: 'var(--cds-text-secondary)', marginTop: 2 }}>
            Mem: {c.resources.reqMem || '—'} / {c.resources.limMem || '—'}
          </Mono>
        </div>

        <div>
          <div style={{ fontSize: 11, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 4 }}>
            健康探针 (Probes)
          </div>
          {c.probes.length === 0 ? (
            <Mono style={{ fontSize: 12, color: 'var(--cds-text-muted)' }}>
              {c.isInit ? 'Init 容器无探针' : '未配置健康探针'}
            </Mono>
          ) : (
            <div className="flex flex-col gap-[3px]">
              {c.probes.map((pr) => (
                <SimpleTooltip key={pr.kind} title={pr.params}>
                  <div style={{ fontSize: 11 }}>
                    <Badge
                      size="sm"
                      tone={pr.kind === 'Liveness' ? 'success' : pr.kind === 'Readiness' ? 'info' : 'neutral'}
                      className="mr-1.5"
                    >
                      {pr.kind}
                    </Badge>
                    <Mono style={{ fontSize: 11, color: 'var(--cds-text-secondary)' }}>
                      {pr.mode} {pr.target}
                    </Mono>
                  </div>
                </SimpleTooltip>
              ))}
            </div>
          )}
        </div>

        <div>
          <div style={{ fontSize: 11, fontWeight: 500, color: 'var(--cds-text-tertiary)', marginBottom: 4 }}>
            拉取策略 & 启动命令 ({c.imagePullPolicy})
          </div>
          {c.command.length === 0 && c.args.length === 0 ? (
            <Mono style={{ fontSize: 12, color: 'var(--cds-text-muted)' }}>使用镜像默认 ENTRYPOINT</Mono>
          ) : (
            <Mono
              style={{
                display: 'block',
                fontSize: 11,
                color: 'var(--cds-text-secondary)',
                wordBreak: 'break-all',
              }}
            >
              {[...c.command, ...c.args].join(' ')}
            </Mono>
          )}
        </div>
      </div>

      {/* 底部折叠切换：环境变量 & 挂载点 */}
      {(totalEnvCount > 0 || c.mounts.length > 0) && (
        <div style={{ marginTop: 10 }}>
          <div className="flex flex-wrap gap-2">
            {totalEnvCount > 0 && (
              <CdsButton
                size="sm"
                variant={openDrawer === 'env' ? 'tinted' : 'secondary'}
                aria-expanded={openDrawer === 'env'}
                icon={openDrawer === 'env' ? <ChevronDown size="1em" /> : <ChevronRight size="1em" />}
                onClick={() => setOpenDrawer((cur) => (cur === 'env' ? null : 'env'))}
              >
                环境变量 ({totalEnvCount})
              </CdsButton>
            )}
            {c.mounts.length > 0 && (
              <CdsButton
                size="sm"
                variant={openDrawer === 'mounts' ? 'tinted' : 'secondary'}
                aria-expanded={openDrawer === 'mounts'}
                icon={openDrawer === 'mounts' ? <ChevronDown size="1em" /> : <ChevronRight size="1em" />}
                onClick={() => setOpenDrawer((cur) => (cur === 'mounts' ? null : 'mounts'))}
              >
                卷挂载点 ({c.mounts.length})
              </CdsButton>
            )}
          </div>

          {/* 环境变量无框折叠区 */}
          <div className="cds-grid-collapse" data-open={openDrawer === 'env' ? 'true' : 'false'}>
            <div className="cds-grid-collapse-inner">
              <div
                style={{
                  marginTop: 8,
                  padding: '10px 12px',
                  borderRadius: 8,
                  background: 'var(--cds-surface-1)',
                  display: 'flex',
                  flexDirection: 'column',
                  gap: 6,
                }}
              >
                {c.envFrom.map((ef, i) => {
                  const to =
                    ef.kind === 'Secret'
                      ? `/config/secret/${nsEnc}/${encodeURIComponent(ef.name)}`
                      : `/config/configmap/${nsEnc}/${encodeURIComponent(ef.name)}`
                  return (
                    <div key={`ef-${i}`} className="flex flex-wrap items-center gap-2">
                      <Badge size="sm" tone={ef.kind === 'Secret' ? 'neutral' : 'info'}>
                        envFrom · {ef.kind}
                      </Badge>
                      <Link to={to} className={INFO_LINK}>
                        <Mono style={{ fontSize: 12, fontWeight: 600 }}>{ef.name}</Mono>
                      </Link>
                      {ef.prefix && <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>prefix={ef.prefix}</Mono>}
                    </div>
                  )
                })}
                {c.env.map((e, i) => (
                  <div
                    key={`e-${i}`}
                    className="flex flex-wrap items-baseline justify-between gap-3"
                    style={{
                      padding: '4px 0',
                      borderBottom: i < c.env.length - 1 ? 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' : 'none',
                    }}
                  >
                    <Mono style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-primary)' }}>{e.name}</Mono>
                    <div style={{ minWidth: 0, flex: 1, textAlign: 'right' }}>
                      {e.kind === 'configMapKeyRef' ? (
                        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                          <Badge size="sm" tone="info">ConfigMap</Badge>
                          <Link to={`/config/configmap/${nsEnc}/${encodeURIComponent(e.refName ?? '')}`} className={INFO_LINK}>
                            <Mono style={{ fontSize: 12 }}>{e.refName}</Mono>
                          </Link>
                          <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>→ {e.refKey}</Mono>
                        </span>
                      ) : e.kind === 'secretKeyRef' ? (
                        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                          <Badge size="sm" tone="neutral">Secret</Badge>
                          <Link to={`/config/secret/${nsEnc}/${encodeURIComponent(e.refName ?? '')}`} className={INFO_LINK}>
                            <Mono style={{ fontSize: 12 }}>{e.refName}</Mono>
                          </Link>
                          <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>→ {e.refKey}</Mono>
                        </span>
                      ) : e.kind === 'fieldRef' || e.kind === 'resourceFieldRef' ? (
                        <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                          <Badge size="sm" tone="warning">{e.kind}</Badge>
                          <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{e.value}</Mono>
                        </span>
                      ) : (
                        <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)', wordBreak: 'break-all' }}>
                          {e.value || '""'}
                        </Mono>
                      )}
                    </div>
                  </div>
                ))}
              </div>
            </div>
          </div>

          {/* 挂载点无框折叠区 */}
          <div className="cds-grid-collapse" data-open={openDrawer === 'mounts' ? 'true' : 'false'}>
            <div className="cds-grid-collapse-inner">
              <div
                style={{
                  marginTop: 8,
                  padding: '10px 12px',
                  borderRadius: 8,
                  background: 'var(--cds-surface-1)',
                  display: 'flex',
                  flexDirection: 'column',
                  gap: 6,
                }}
              >
                {c.mounts.map((m, i) => (
                  <div key={i} className="flex flex-wrap items-center justify-between gap-2.5">
                    <div className="flex items-center gap-2">
                      <Badge size="sm" tone={m.readOnly ? 'warning' : 'success'}>
                        {m.readOnly ? 'RO' : 'RW'}
                      </Badge>
                      <Mono style={{ fontSize: 12, fontWeight: 600 }}>{m.mountPath}</Mono>
                      {m.subPath && <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>(subPath: {m.subPath})</Mono>}
                    </div>
                    <Mono style={{ fontSize: 12, color: 'var(--cds-text-tertiary)' }}>卷：{m.name}</Mono>
                  </div>
                ))}
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  )
}

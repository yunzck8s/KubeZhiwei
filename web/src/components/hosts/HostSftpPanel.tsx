import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ArrowUp,
  Download,
  FileText,
  FolderOpen,
  FolderPlus,
  Pencil,
  RefreshCw,
  Search,
  Trash2,
  Upload,
} from 'lucide-react'
import {
  sftpDownloadUrl,
  sftpListDir,
  sftpMkdir,
  sftpReadFile,
  sftpRemove,
  sftpRename,
  sftpUploadFile,
  sftpWriteFile,
} from '../../api/hosts'
import type { SFTPFileEntry } from '../../api/hosts'
import { CdsButton, ConfirmationDialog, EmptyState, ErrorState, Mono, ReadonlyDisabled, WriteOnly, useCdsConfirm } from '../ui'
import { Badge } from '../ui/badge'
import { DataTable } from '../ui/data-table'
import type { DataColumn } from '../ui/data-table-model'
import { Input } from '../ui/input'
import { Textarea } from '../ui/textarea'
import { SimpleTooltip } from '../ui/tooltip'
import { useMessage } from '../ui/use-message'
import { formatDateTime } from '../../lib/format'
import { buildCdCommand } from '../../lib/shellQuote'
import { isReadonly } from '../../api/auth'
import { useOptionalAuth } from '../../context/AuthContext'
import { HostField } from './HostField'

function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB', 'TB']
  let val = bytes
  let idx = 0
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024
    idx++
  }
  return `${idx === 0 ? val : val.toFixed(1)} ${units[idx]}`
}

function joinRemotePath(dir: string, name: string): string {
  const base = dir.endsWith('/') ? dir.slice(0, -1) : dir
  return `${base}/${name}`.replace(/\/+/g, '/')
}

function parentRemotePath(dir: string): string {
  const clean = dir.replace(/\/+$/, '')
  if (!clean || clean === '') return '/'
  const idx = clean.lastIndexOf('/')
  if (idx <= 0) return '/'
  return clean.slice(0, idx)
}

const QUICK_PATHS = ['/root', '/var/log', '/etc', '/opt', '/tmp']
const MONO_FONT = "'JetBrains Mono Variable', monospace"

export interface HostSftpPanelProps {
  hostId?: string
  hostName?: string
  hostIp?: string
  onInjectCommand?: (cmd: string) => void
}

export function HostSftpPanel({ hostId, hostName, hostIp, onInjectCommand }: HostSftpPanelProps) {
  const message = useMessage()
  const confirm = useCdsConfirm()
  // 与 <WriteOnly perm=host.sftp.write scopeLevel=platform> 同一判定：后端上传 / 改名 / 删除 / 写文件都要 host.sftp.write。
  // 拖拽上传没有按钮可包，只能在处理函数里自己判断（否则只有 host.sftp.read 的账号拖一下就会发出上传请求）。
  const auth = useOptionalAuth()
  const canWriteFiles = auth?.me ? auth.canAccess('host.sftp.write', { scopeLevel: 'platform' }) : !isReadonly()
  const fileInputRef = useRef<HTMLInputElement | null>(null)

  const [currentPath, setCurrentPath] = useState<string>('/root')
  const [pathInput, setPathInput] = useState<string>('/root')
  const [items, setItems] = useState<SFTPFileEntry[]>([])
  const [loading, setLoading] = useState<boolean>(false)
  const [hasLoaded, setHasLoaded] = useState<boolean>(false)
  const [error, setError] = useState<string | null>(null)
  const [search, setSearch] = useState<string>('')
  const [uploading, setUploading] = useState<boolean>(false)

  // 在线编辑 / 预览弹窗
  const [editorOpen, setEditorOpen] = useState<boolean>(false)
  const [editorPath, setEditorPath] = useState<string>('')
  const [editorContent, setEditorContent] = useState<string>('')
  const [editorTruncated, setEditorTruncated] = useState<boolean>(false)
  const [editorLoading, setEditorLoading] = useState<boolean>(false)
  const [editorSaving, setEditorSaving] = useState<boolean>(false)
  const [dragOver, setDragOver] = useState<boolean>(false)

  // 新建文件夹弹窗
  const [mkdirOpen, setMkdirOpen] = useState<boolean>(false)
  const [newDirName, setNewDirName] = useState<string>('')

  // 重命名弹窗
  const [renameTarget, setRenameTarget] = useState<SFTPFileEntry | null>(null)
  const [renameValue, setRenameValue] = useState<string>('')

  const loadDirectory = useCallback(
    async (targetPath: string) => {
      if (!hostId) return
      setLoading(true)
      setError(null)
      try {
        const res = await sftpListDir(hostId, targetPath)
        setCurrentPath(res.path)
        setPathInput(res.path)
        setItems(res.items ?? [])
        setHasLoaded(true)
      } catch (e) {
        const msg = (e as Error).message
        // 若首次默认 /root 无权限或不存在，自动回退到 /
        if (!hasLoaded && targetPath === '/root') {
          try {
            const fallback = await sftpListDir(hostId, '/')
            setCurrentPath(fallback.path)
            setPathInput(fallback.path)
            setItems(fallback.items ?? [])
            setHasLoaded(true)
            return
          } catch (e2) {
            setError((e2 as Error).message)
          }
        } else {
          setError(msg)
        }
      } finally {
        setLoading(false)
      }
    },
    [hostId, hasLoaded],
  )

  const [prevHostId, setPrevHostId] = useState(hostId)
  if (prevHostId !== hostId) {
    setPrevHostId(hostId)
    setCurrentPath('/root')
    setPathInput('/root')
    setItems([])
    setHasLoaded(false)
    setError(null)
    setSearch('')
  }

  useEffect(() => {
    if (hostId) {
      // eslint-disable-next-line react-hooks/set-state-in-effect
      void loadDirectory(currentPath)
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hostId])

  const breadcrumbs = useMemo(() => {
    const parts = currentPath.split('/').filter(Boolean)
    const crumbs: { label: string; path: string }[] = [{ label: '/', path: '/' }]
    let acc = ''
    for (const part of parts) {
      acc += `/${part}`
      crumbs.push({ label: part, path: acc })
    }
    return crumbs
  }, [currentPath])

  const filteredItems = useMemo(() => {
    const q = search.trim().toLowerCase()
    if (!q) return items
    return items.filter((it) => it.name.toLowerCase().includes(q))
  }, [items, search])

  const handleOpenFile = useCallback(
    async (entry: SFTPFileEntry) => {
      if (!hostId) return
      if (entry.is_dir) {
        void loadDirectory(entry.path)
        return
      }
      setEditorPath(entry.path)
      setEditorContent('')
      setEditorTruncated(false)
      setEditorOpen(true)
      setEditorLoading(true)
      try {
        const res = await sftpReadFile(hostId, entry.path, 1024 * 1024, 0)
        setEditorContent(res.content)
        setEditorTruncated(Boolean(res.truncated))
      } catch (e) {
        message.error((e as Error).message)
        setEditorOpen(false)
      } finally {
        setEditorLoading(false)
      }
    },
    [hostId, loadDirectory, message],
  )

  const handleSaveFile = async () => {
    if (!hostId || !editorPath.trim() || editorTruncated) return
    setEditorSaving(true)
    try {
      await sftpWriteFile(hostId, editorPath.trim(), editorContent)
      message.success('文件已保存到远程主机')
      setEditorOpen(false)
      void loadDirectory(currentPath)
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setEditorSaving(false)
    }
  }

  const uploadSingleFile = async (file: File) => {
    if (!hostId) return
    setUploading(true)
    try {
      const res = await sftpUploadFile(hostId, currentPath, file)
      message.success(`已上传至 ${res.path}`)
      void loadDirectory(currentPath)
    } catch (err) {
      message.error((err as Error).message)
    } finally {
      setUploading(false)
    }
  }

  const handleUploadChange = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0]
    e.target.value = ''
    if (!file) return
    await uploadSingleFile(file)
  }

  const handleDropFiles = async (e: React.DragEvent<HTMLDivElement>) => {
    e.preventDefault()
    e.stopPropagation()
    setDragOver(false)
    if (!canWriteFiles) return
    const file = e.dataTransfer?.files?.[0]
    if (!file) return
    await uploadSingleFile(file)
  }

  const handleCreateDir = async () => {
    if (!hostId || !newDirName.trim()) return
    const target = joinRemotePath(currentPath, newDirName.trim())
    try {
      await sftpMkdir(hostId, target)
      message.success(`已创建目录 ${target}`)
      setMkdirOpen(false)
      setNewDirName('')
      void loadDirectory(currentPath)
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  const handleRenameSubmit = async () => {
    if (!hostId || !renameTarget || !renameValue.trim()) return
    const newPath = renameValue.trim().startsWith('/')
      ? renameValue.trim()
      : joinRemotePath(currentPath, renameValue.trim())
    try {
      await sftpRename(hostId, renameTarget.path, newPath)
      message.success('重命名成功')
      setRenameTarget(null)
      setRenameValue('')
      void loadDirectory(currentPath)
    } catch (e) {
      message.error((e as Error).message)
    }
  }

  // 远端目录名不可信（S-1）：含控制字符时一个字节都不发给终端，只提示
  const injectCd = useCallback(
    (path: string) => {
      const cmd = buildCdCommand(path)
      if (cmd === null) {
        message.warning('该路径含控制字符，为防止截断终端命令行，已拒绝发送。请在终端里手动处理。')
        return
      }
      onInjectCommand?.(cmd)
    },
    [message, onInjectCommand],
  )

  const handleDeleteEntry = useCallback(
    (entry: SFTPFileEntry) => {
      if (!hostId) return
      confirm({
        title: `删除远程${entry.is_dir ? '文件夹' : '文件'}`,
        description: (
          <span>
            确定要从主机 <Mono>{hostName || hostIp}</Mono> 删除路径 <Mono>{entry.path}</Mono> 吗？该操作不可恢复。
          </span>
        ),
        confirmLabel: '确认删除',
        variant: 'danger',
        onConfirm: async () => {
          try {
            await sftpRemove(hostId, entry.path)
            message.success(`已删除 ${entry.name}`)
            void loadDirectory(currentPath)
          } catch (e) {
            message.error((e as Error).message)
          }
        },
      })
    },
    [confirm, currentPath, hostId, hostIp, hostName, loadDirectory, message],
  )

  const columns = useMemo<DataColumn<SFTPFileEntry>[]>(
    () => [
      {
        title: '名称',
        key: 'name',
        minWidth: 180,
        render: (_: unknown, record: SFTPFileEntry) => (
          <SimpleTooltip title={record.path}>
            <button
              type="button"
              onClick={() => void handleOpenFile(record)}
              style={{
                display: 'flex',
                alignItems: 'center',
                gap: 8,
                maxWidth: '100%',
                background: 'transparent',
                border: 'none',
                padding: 0,
                cursor: 'pointer',
                textAlign: 'left',
                font: 'inherit',
              }}
            >
              {record.is_dir ? (
                <FolderOpen size={15} aria-hidden="true" style={{ color: 'var(--cds-info)', flexShrink: 0 }} />
              ) : (
                <FileText size={14} aria-hidden="true" style={{ color: 'var(--cds-text-secondary)', flexShrink: 0 }} />
              )}
              <span
                style={{
                  minWidth: 0,
                  overflow: 'hidden',
                  textOverflow: 'ellipsis',
                  whiteSpace: 'nowrap',
                  fontSize: 13,
                  fontWeight: record.is_dir ? 500 : 400,
                  color: record.is_dir ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)',
                }}
              >
                {record.name}
              </span>
            </button>
          </SimpleTooltip>
        ),
      },
      {
        title: '大小',
        key: 'size',
        width: 84,
        render: (_: unknown, record: SFTPFileEntry) =>
          record.is_dir ? (
            <span style={{ color: 'var(--cds-text-muted)', fontSize: 12 }}>—</span>
          ) : (
            <Mono style={{ fontSize: 12, color: 'var(--cds-text-secondary)' }}>{formatBytes(record.size)}</Mono>
          ),
      },
      {
        title: '权限',
        key: 'mode',
        width: 96,
        render: (_: unknown, record: SFTPFileEntry) => (
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{record.mode}</Mono>
        ),
      },
      {
        title: '修改时间',
        key: 'mod_time',
        width: 140,
        render: (_: unknown, record: SFTPFileEntry) => (
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{formatDateTime(record.mod_time)}</Mono>
        ),
      },
      {
        title: '操作',
        key: 'actions',
        // 文件行 4 个控件（预览、下载、改名、删除）实测宽 144px + 单元格左右内边距 24px = 168px；
        // 去掉 fixed: 'right' 恢复非固定横向滚动，避免默认右栏宽度下粘性列遮挡「权限」列。
        width: 168,
        align: 'right',
        render: (_: unknown, record: SFTPFileEntry) => (
          <span style={{ display: 'flex', justifyContent: 'flex-end', alignItems: 'center', gap: 2, height: '1lh' }}>
            {!record.is_dir && (
              <>
                <SimpleTooltip title="在线预览 / 编辑">
                  <CdsButton
                    aria-label="在线预览或编辑该文件"
                    size="xs"
                    variant="ghost"
                    icon={<Pencil size={14} aria-hidden="true" />}
                    onClick={() => void handleOpenFile(record)}
                  />
                </SimpleTooltip>
                <SimpleTooltip title="下载到本地">
                  <CdsButton
                    aria-label="下载到本地"
                    size="xs"
                    variant="ghost"
                    icon={<Download size={14} aria-hidden="true" />}
                    onClick={async () => {
                      if (!hostId) return
                      try {
                        const url = await sftpDownloadUrl(hostId, record.path)
                        const a = document.createElement('a')
                        a.href = url
                        a.download = record.name
                        a.rel = 'noopener noreferrer'
                        a.click()
                      } catch (err) {
                        message.error((err as Error).message || '下载失败')
                      }
                    }}
                  />
                </SimpleTooltip>
              </>
            )}
            {record.is_dir && onInjectCommand && (
              <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
                <SimpleTooltip title="在终端进入此目录 (cd)">
                  <CdsButton
                    aria-label="切换到该目录"
                    size="xs"
                    variant="ghost"
                    style={{ color: 'var(--cds-info)' }}
                    onClick={() => injectCd(record.path)}
                  >
                    cd
                  </CdsButton>
                </SimpleTooltip>
              </ReadonlyDisabled>
            )}
            <WriteOnly perm="host.sftp.write" scopeLevel="platform">
              <SimpleTooltip title="重命名">
                <CdsButton
                  size="xs"
                  variant="ghost"
                  onClick={() => {
                    setRenameTarget(record)
                    setRenameValue(record.name)
                  }}
                >
                  改名
                </CdsButton>
              </SimpleTooltip>
              <SimpleTooltip title="删除">
                <CdsButton
                  aria-label="删除该条目"
                  size="xs"
                  variant="ghost"
                  icon={<Trash2 size={14} aria-hidden="true" style={{ color: 'var(--cds-error)' }} />}
                  onClick={() => void handleDeleteEntry(record)}
                />
              </SimpleTooltip>
            </WriteOnly>
          </span>
        ),
      },
    ],
    [handleDeleteEntry, handleOpenFile, hostId, injectCd, message, onInjectCommand],
  )

  if (!hostId) {
    return (
      <div style={{ padding: 24 }}>
        <EmptyState title="尚未选择活跃终端主机" hint="请先在左侧打开或选中一个主机 SSH 会话，即可实时浏览与管理该主机的远程文件。" />
      </div>
    )
  }

  const isInitialLoading = loading && !hasLoaded

  return (
    <div style={{ display: 'flex', flexDirection: 'column', height: '100%', minHeight: 0 }}>
      {/* 顶部路径栏与快捷目录 */}
      <div
        style={{
          padding: '10px 12px',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
          background: 'var(--cds-surface-2)',
        }}
      >
        <div style={{ display: 'flex', alignItems: 'center', gap: 6, marginBottom: 8 }}>
          <SimpleTooltip title="上级目录">
            <CdsButton
              aria-label="返回上级目录"
              size="xs"
              variant="secondary"
              icon={<ArrowUp size={14} aria-hidden="true" />}
              disabled={currentPath === '/' || loading}
              onClick={() => void loadDirectory(parentRemotePath(currentPath))}
            />
          </SimpleTooltip>
          <div style={{ flex: 1, minWidth: 0 }}>
            <Input
              size="sm"
              aria-label="远程目录路径"
              value={pathInput}
              onChange={(e) => setPathInput(e.target.value)}
              onPressEnter={() => void loadDirectory(pathInput)}
              placeholder="/root"
              style={{ fontFamily: MONO_FONT, fontSize: 12 }}
            />
          </div>
          <CdsButton size="xs" variant="secondary" onClick={() => void loadDirectory(pathInput)} loading={loading}>
            跳转
          </CdsButton>
          {onInjectCommand && (
            <ReadonlyDisabled perm="host.ssh.exec" scopeLevel="platform">
              <SimpleTooltip title="在当前 SSH 终端中切换到此目录">
                <CdsButton
                  size="xs"
                  variant="secondary"
                  onClick={() => injectCd(currentPath)}
                >
                  终端同步 cd
                </CdsButton>
              </SimpleTooltip>
            </ReadonlyDisabled>
          )}
        </div>

        {/* 面包屑 + 常用路径胶囊 */}
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', flexWrap: 'wrap', gap: 6 }}>
          <div style={{ display: 'flex', alignItems: 'center', flexWrap: 'wrap', gap: 4 }}>
            {breadcrumbs.map((crumb, idx) => (
              <span key={crumb.path} style={{ display: 'inline-flex', alignItems: 'center', gap: 4 }}>
                {idx > 0 && <span style={{ color: 'var(--cds-text-muted)', fontSize: 11 }}>/</span>}
                <button
                  type="button"
                  onClick={() => void loadDirectory(crumb.path)}
                  style={{
                    border: 'none',
                    background: crumb.path === currentPath ? 'var(--cds-surface-3)' : 'transparent',
                    color: crumb.path === currentPath ? 'var(--cds-text-primary)' : 'var(--cds-text-secondary)',
                    fontSize: 12,
                    fontWeight: crumb.path === currentPath ? 500 : 400,
                    padding: '1px 6px',
                    borderRadius: 4,
                    cursor: 'pointer',
                  }}
                >
                  <Mono>{crumb.label}</Mono>
                </button>
              </span>
            ))}
          </div>
          <div style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
            {QUICK_PATHS.map((qp) => (
              <Badge
                key={qp}
                size="sm"
                tone={currentPath === qp ? 'warning' : 'neutral'}
                pressed={currentPath === qp}
                onClick={() => void loadDirectory(qp)}
              >
                <Mono>{qp}</Mono>
              </Badge>
            ))}
          </div>
        </div>
      </div>

      {/* 操作工具栏 */}
      <div
        style={{
          display: 'flex',
          justifyContent: 'space-between',
          alignItems: 'center',
          flexWrap: 'wrap',
          gap: 8,
          padding: '8px 12px',
          borderBottom: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
        }}
      >
        <div style={{ width: 170 }}>
          <Input
            allowClear
            size="sm"
            aria-label="过滤当前目录文件名"
            prefix={<Search size={14} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />}
            placeholder="过滤当前目录文件名…"
            value={search}
            onChange={(e) => setSearch(e.target.value)}
            onClear={() => setSearch('')}
          />
        </div>
        <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
          <WriteOnly perm="host.sftp.write" scopeLevel="platform">
            <input
              ref={fileInputRef}
              type="file"
              aria-label="选择要上传的文件"
              tabIndex={-1}
              style={{ display: 'none' }}
              onChange={(e) => void handleUploadChange(e)}
            />
            <CdsButton
              size="xs"
              variant="secondary"
              icon={<Upload size={14} aria-hidden="true" />}
              loading={uploading}
              onClick={() => fileInputRef.current?.click()}
            >
              上传
            </CdsButton>
            <CdsButton
              size="xs"
              variant="secondary"
              icon={<FolderPlus size={14} aria-hidden="true" />}
              onClick={() => {
                setNewDirName('')
                setMkdirOpen(true)
              }}
            >
              新建目录
            </CdsButton>
            <CdsButton
              size="xs"
              variant="secondary"
              icon={<Pencil size={14} aria-hidden="true" />}
              onClick={() => {
                setEditorPath(joinRemotePath(currentPath, 'untitled.conf'))
                setEditorContent('')
                setEditorTruncated(false)
                setEditorOpen(true)
              }}
            >
              新建文件
            </CdsButton>
          </WriteOnly>
          <SimpleTooltip title="刷新目录">
            <CdsButton
              aria-label="刷新目录"
              size="xs"
              variant="secondary"
              icon={<RefreshCw size={14} aria-hidden="true" className={loading ? 'animate-spin motion-reduce:animate-none' : undefined} />}
              onClick={() => void loadDirectory(currentPath)}
            />
          </SimpleTooltip>
        </div>
      </div>

      {/* 文件列表区（支持拖拽文件上传） */}
      <div
        className="cds-scroll-mask-y"
        onDragOver={(e) => {
          e.preventDefault()
          e.stopPropagation()
          if (canWriteFiles && !dragOver) setDragOver(true)
        }}
        onDragLeave={(e) => {
          e.preventDefault()
          e.stopPropagation()
          setDragOver(false)
        }}
        onDrop={(e) => void handleDropFiles(e)}
        style={{
          flex: 1,
          overflowY: 'auto',
          minHeight: 0,
          position: 'relative',
          outline: dragOver ? '2px dashed var(--cds-interact)' : undefined,
          outlineOffset: -4,
        }}
      >
        {dragOver && canWriteFiles && (
          <div
            style={{
              position: 'sticky',
              top: 0,
              zIndex: 5,
              padding: '8px 12px',
              background: 'var(--cds-tint-interact)',
              color: 'var(--cds-interact-text)',
              fontSize: 12,
              textAlign: 'center',
            }}
          >
            松开鼠标即可上传文件至 <Mono>{currentPath}</Mono>
          </div>
        )}
        {error ? (
          <div style={{ padding: 12 }}>
            <ErrorState message={error} retry={() => void loadDirectory(currentPath)} />
          </div>
        ) : (
          <DataTable<SFTPFileEntry>
            rowKey="path"
            size="small"
            tableLayout="fixed"
            columns={columns}
            data={filteredItems}
            pagination={false}
            isInitialLoading={isInitialLoading}
            skeletonRows={6}
            scroll={{ x: 668 }}
            emptyText={
              <EmptyState
                title="当前目录为空"
                hint={canWriteFiles ? '可点击上方「上传」、拖拽文件至此或「新建文件」管理远程主机文件' : '该目录下没有文件或文件夹'}
              />
            }
          />
        )}
      </div>

      {/* 在线文件编辑/预览弹窗：确认钮（写入远端）对只读账号锁住，取消与文件内容预览不受影响 */}
      <ConfirmationDialog
        open={editorOpen}
        onClose={() => setEditorOpen(false)}
        confirmLoading={editorSaving}
        title="远程文件在线预览与编辑"
        description={
          <span>
            主机 <Mono>{hostName || hostIp}</Mono> · 支持 UTF-8 配置文件与日志查看编辑（保存后实时写入远端路径）
          </span>
        }
        size="xl"
        footer={
          <>
            <CdsButton variant="secondary" size="md" disabled={editorSaving} onClick={() => setEditorOpen(false)}>
              取消
            </CdsButton>
            <ReadonlyDisabled perm="host.sftp.write" scopeLevel="platform">
              <CdsButton
                variant="brand"
                size="md"
                loading={editorSaving}
                disabled={editorLoading || editorTruncated || !editorPath.trim() || undefined}
                onClick={() => void handleSaveFile()}
              >
                {editorTruncated ? '大文件仅预览' : '保存修改'}
              </CdsButton>
            </ReadonlyDisabled>
          </>
        }
      >
        <div style={{ display: 'flex', flexDirection: 'column', gap: 10 }}>
          {editorTruncated && (
            <div
              style={{
                padding: '8px 12px',
                borderRadius: 6,
                background: 'var(--cds-tint-warning)',
                color: 'var(--cds-warning)',
                fontSize: 12,
              }}
            >
              该文件体积超过 1 MiB，当前仅展示前 1 MiB 截断预览。为防止截断内容覆盖原文件，已禁用在线保存，请下载完整文件或通过终端编辑。
            </div>
          )}
          <HostField label="远程文件绝对路径">
            <Input
              value={editorPath}
              disabled={editorTruncated}
              onChange={(e) => setEditorPath(e.target.value)}
              style={{ fontFamily: MONO_FONT, fontSize: 12 }}
            />
          </HostField>
          <HostField label="文件内容">
            <Textarea
              rows={16}
              value={editorLoading ? '正在从远程主机读取文件内容…' : editorContent}
              disabled={editorLoading}
              readOnly={editorTruncated}
              onChange={(e) => setEditorContent(e.target.value)}
              style={{
                fontFamily: "'JetBrains Mono Variable', 'JetBrains Mono', monospace",
                fontSize: 12,
                lineHeight: 1.55,
                background: 'var(--cds-surface-0)',
              }}
            />
          </HostField>
        </div>
      </ConfirmationDialog>

      {/* 新建目录弹窗 */}
      <ConfirmationDialog
        open={mkdirOpen}
        onClose={() => setMkdirOpen(false)}
        onConfirm={handleCreateDir}
        title="新建远程目录"
        description={
          <span>
            将在 <Mono>{currentPath}</Mono> 下创建新文件夹
          </span>
        }
        confirmLabel="创建"
        confirmDisabled={!newDirName.trim()}
        size="sm"
      >
        <Input
          aria-label="文件夹名称"
          placeholder="输入文件夹名称，如 backup-2026"
          value={newDirName}
          onChange={(e) => setNewDirName(e.target.value)}
          onPressEnter={() => void handleCreateDir()}
        />
      </ConfirmationDialog>

      {/* 重命名弹窗 */}
      <ConfirmationDialog
        open={Boolean(renameTarget)}
        onClose={() => setRenameTarget(null)}
        onConfirm={handleRenameSubmit}
        title="重命名或移动路径"
        description={
          renameTarget ? (
            <span>
              原路径：<Mono>{renameTarget.path}</Mono>
            </span>
          ) : undefined
        }
        confirmLabel="确认改名"
        confirmDisabled={!renameValue.trim()}
        size="sm"
      >
        <Input
          aria-label="新名称或完整绝对路径"
          placeholder="输入新名称或完整绝对路径"
          value={renameValue}
          onChange={(e) => setRenameValue(e.target.value)}
          onPressEnter={() => void handleRenameSubmit()}
        />
      </ConfirmationDialog>
    </div>
  )
}

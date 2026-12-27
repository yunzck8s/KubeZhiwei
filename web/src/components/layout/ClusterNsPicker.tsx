// 顶栏命名空间选择器。
// 触发器展示当前命名空间；点击弹出面板：搜索 → 全部 → ★常用 → 其余。
// 数据来自 useApp（真实后端）；★常用存 localStorage；支持新建/删除命名空间。
// 键盘：搜索框内 ↑/↓ 移动高亮、Enter 选中（IME 组词中不响应）、Esc 关闭（Popover 内置，焦点回到触发器）。
import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import type { KeyboardEvent, MouseEvent, PointerEvent, ReactNode } from 'react'
import { Check, ChevronDown, Plus, Star, Trash2, X } from 'lucide-react'
import { motion, useReducedMotion } from 'motion/react'
import { SPRING_TACTILE } from '../../lib/motion'
import { useApp } from '../../context/AppContext'
import { useOptionalAuth } from '../../context/AuthContext'
import { createNamespace, deleteNamespace } from '../../api/k8s'
import { isReadonly } from '../../api/auth'
import { CdsButton, ConfirmationDialog, Mono, WriteOnly, type ConfirmationDialogProps } from '../ui'
import { Input } from '../ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '../ui/popover'
import { useMessage } from '../ui/use-message'
import { publishSyncEvent, useSyncChannel } from '../../lib/broadcast'

const ALL = '' // 命名空间为空串 = 全部命名空间

// 系统命名空间：不渲染删除入口（后端同样会拒绝删除）
const SYSTEM_NS = new Set(['kube-system', 'kube-public', 'kube-node-lease', 'default'])

function favKeyFor(cluster: string): string {
  return `kubea.ns.fav.${cluster || 'default'}`
}

function loadFavs(cluster: string): string[] {
  try {
    const raw = localStorage.getItem(favKeyFor(cluster))
    return raw ? (JSON.parse(raw) as string[]) : []
  } catch {
    return []
  }
}

function saveFavs(cluster: string, next: string[]) {
  try {
    localStorage.setItem(favKeyFor(cluster), JSON.stringify(next))
  } catch {
    /* ignore */
  }
}

// 触发器（集群 / 命名空间两个胶囊）共用的盒模型；button 默认的字体与前景色要显式继承
const TRIGGER_STYLE = {
  display: 'flex',
  alignItems: 'center',
  height: 'var(--cds-h-control)',
  // 1px 描边用 border 而不是行内 box-shadow：行内阴影会压住 :focus-visible 的焦点环（padding 少 1px 保持总宽不变）；
  // 颜色交由 TRIGGER_CLASS 控制以匹配 .cds-topnav-search / .cds-topnav-user 的悬停与展开交互边框高亮
  borderWidth: 1,
  borderStyle: 'solid',
  borderRadius: 'var(--cds-radius)',
  background: 'var(--cds-surface-2)',
  cursor: 'pointer',
  padding: '0 9px',
  gap: 8,
  fontSize: 12,
  fontFamily: 'inherit',
  color: 'inherit',
} as const

const TRIGGER_CLASS =
  'cds-btn-squish cds-ns-picker border-[var(--cds-alpha-2)] hover:border-[color-mix(in_srgb,var(--cds-interact)_40%,transparent)] data-[popup-open]:border-[color-mix(in_srgb,var(--cds-interact)_40%,transparent)] aria-expanded:border-[color-mix(in_srgb,var(--cds-interact)_40%,transparent)] motion-reduce:transition-none'

const PANEL_HEAD_STYLE = {
  display: 'flex',
  justifyContent: 'space-between',
  margin: '0 8px 6px',
  fontSize: 11,
  fontWeight: 500,
  color: 'var(--cds-text-tertiary)',
} as const

export function ClusterNsPicker() {
  const { clusters, cluster, setCluster, namespace, setNamespace, namespaceOptions, refresh } = useApp()
  const auth = useOptionalAuth()
  const message = useMessage()
  const [clusterOpen, setClusterOpen] = useState(false)
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  // 键盘高亮项（命名空间名；ALL = 「全部命名空间」行；null = 无高亮）
  const [activeNs, setActiveNs] = useState<string | null>(null)
  const [favs, setFavs] = useState<string[]>(() => loadFavs(cluster))
  const [prevCluster, setPrevCluster] = useState(cluster)
  const [createOpen, setCreateOpen] = useState(false)
  const [delNs, setDelNs] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)
  const inputRef = useRef<HTMLInputElement>(null)
  const triggerRef = useRef<HTMLButtonElement>(null)
  const listRef = useRef<HTMLDivElement>(null)
  const clusterListRef = useRef<HTMLDivElement>(null)

  if (prevCluster !== cluster) {
    setPrevCluster(cluster)
    setFavs(loadFavs(cluster))
    setQuery('')
    setActiveNs(null)
    setOpen(false)
    setClusterOpen(false)
  }

  const canWriteNs = auth?.me ? auth.hasClusterPerm(cluster, 'cluster.namespace.write') : !isReadonly()
  const allNsRestricted = Boolean(auth?.me && cluster && !auth.allNamespacesAllowed(cluster))
  const allNsPanelLabel = allNsRestricted ? '全部已授权命名空间' : '全部命名空间'
  const allNsTriggerLabel = allNsRestricted ? '全部已授权' : '全部'

  const [draggingFav, setDraggingFav] = useState<string | null>(null)
  const [dropTargetFav, setDropTargetFav] = useState<string | null>(null)
  const dragStateRef = useRef<{
    name: string
    pointerId: number
    startX: number
    startY: number
    active: boolean
  } | null>(null)

  useSyncChannel(
    useCallback(
      (evt) => {
        if (evt.type === 'ns_favs_reordered') {
          setFavs(loadFavs(cluster))
        }
      },
      [cluster],
    ),
  )

  // namespaceOptions[0] 为「全部命名空间」哨兵（v=''），其余为真实命名空间。
  const allNs = useMemo(() => namespaceOptions.filter((o) => o.v !== ALL).map((o) => o.v), [namespaceOptions])
  const q = query.trim().toLowerCase()
  const visible = useMemo(() => allNs.filter((n) => !q || n.toLowerCase().includes(q)), [allNs, q])
  // 按 favs 持久化顺序排列常用命名空间，确保指针拖拽重排生效
  const favRows = useMemo(() => favs.filter((n) => visible.includes(n)), [favs, visible])
  const otherRows = visible.filter((n) => !favs.includes(n))
  const allNsSelected = namespace === ALL
  // 键盘可达的行，顺序与屏幕一致：全部 → 常用 → 其余
  const navRows = useMemo(() => [ALL, ...favRows, ...otherRows], [favRows, otherRows])
  const optionId = (ns: string) => `kubea-ns-opt-${navRows.indexOf(ns)}`

  useEffect(() => {
    if (activeNs === null) return
    listRef.current?.querySelector('[data-active="true"]')?.scrollIntoView?.({ block: 'nearest' })
  }, [activeNs])

  function moveActive(delta: 1 | -1) {
    const cur = activeNs === null ? -1 : navRows.indexOf(activeNs)
    const next = cur === -1 ? (delta === 1 ? 0 : navRows.length - 1) : (cur + delta + navRows.length) % navRows.length
    setActiveNs(navRows[next])
  }
  // Enter：有高亮选高亮；没有高亮但已输入过滤词，选第一个匹配项（不选「全部」行）
  function pickByEnter() {
    if (activeNs !== null && navRows.includes(activeNs)) pickNs(activeNs)
    else if (q && navRows.length > 1) pickNs(navRows[1])
  }
  function onSearchKeyDown(e: KeyboardEvent<HTMLInputElement>) {
    // IME 组词中的上下键 / 候选选择不能当导航用
    if (e.nativeEvent.isComposing || e.keyCode === 229) return
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      moveActive(e.key === 'ArrowDown' ? 1 : -1)
    }
  }

  function toggleFav(n: string, e: MouseEvent) {
    e.stopPropagation()
    const next = favs.includes(n) ? favs.filter((x) => x !== n) : [...favs, n]
    setFavs(next)
    saveFavs(cluster, next)
    publishSyncEvent({ type: 'ns_favs_reordered', favs: next })
  }
  // 程序性收起面板：受控 open 被代码置 false 时 Base UI 不回调 onOpenChange，
  // 所以搜索词与键盘高亮必须在这里一并清掉，否则再次打开时回车会选中上一次的高亮行（审查 M-1）
  function closePanel() {
    setOpen(false)
    setQuery('')
    setActiveNs(null)
  }
  function pickNs(n: string) {
    setNamespace(n)
    closePanel()
  }
  // 弹窗（新建 / 删除）与面板互斥：先收起面板，避免焦点在面板与弹窗之间来回抢
  function askDelete(n: string, e: MouseEvent) {
    e.stopPropagation()
    closePanel()
    setDelNs(n)
  }

  const onFavPointerDown = (name: string, e: PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return
    dragStateRef.current = {
      name,
      pointerId: e.pointerId,
      startX: e.clientX,
      startY: e.clientY,
      active: false,
    }
    // 不在 pointerdown 时捕获指针：捕获后 click 会被重定向到本包裹层，
    // 行内选中 / 星标 / 删除的 onClick 全部收不到。越过拖拽死区后再捕获。
  }

  const onFavPointerMove = (e: PointerEvent<HTMLDivElement>) => {
    const st = dragStateRef.current
    if (!st || st.pointerId !== e.pointerId) return
    if (!st.active) {
      // 4px 移动死区：微抖仍视为普通点击
      if (Math.hypot(e.clientX - st.startX, e.clientY - st.startY) < 4) return
      st.active = true
      setDraggingFav(st.name)
      try {
        e.currentTarget.setPointerCapture(e.pointerId)
      } catch {
        // ignore
      }
    }
    const hit = document.elementFromPoint(e.clientX, e.clientY)
    const rowEl = hit?.closest('[data-fav-ns]') as HTMLElement | null
    const targetName = rowEl?.getAttribute('data-fav-ns') ?? null
    if (targetName && targetName !== st.name) {
      setDropTargetFav(targetName)
    }
  }

  const onFavPointerUp = (e: PointerEvent<HTMLDivElement>) => {
    const st = dragStateRef.current
    if (!st || st.pointerId !== e.pointerId) return
    try {
      e.currentTarget.releasePointerCapture(e.pointerId)
    } catch {
      // ignore
    }
    const wasActive = st.active
    const source = st.name
    const target = dropTargetFav
    dragStateRef.current = null
    setDraggingFav(null)
    setDropTargetFav(null)

    if (wasActive && target && source !== target) {
      const fromIdx = favs.indexOf(source)
      const toIdx = favs.indexOf(target)
      if (fromIdx < 0 || toIdx < 0) return
      const next = [...favs]
      next.splice(fromIdx, 1)
      next.splice(toIdx, 0, source)
      setFavs(next)
      saveFavs(cluster, next)
      publishSyncEvent({ type: 'ns_favs_reordered', favs: next })
    }
  }

  // 新建命名空间：成功后刷新列表并选中新 ns
  async function confirmCreateNs(name: string, labels: Record<string, string>) {
    // 弹窗开着时权限可能被收回：提交前再核对一次（后端同样会拒，这里让用户立刻看到原因）
    if (!canWriteNs) {
      message.error('当前账号没有该集群的命名空间写权限')
      return
    }
    setBusy(true)
    try {
      await createNamespace(name, Object.keys(labels).length > 0 ? labels : undefined, cluster)
      message.success(`已创建命名空间 ${name}`)
      setCreateOpen(false)
      closePanel()
      refresh()
      setNamespace(name)
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
    }
  }
  // 删除命名空间：成功后刷新列表；若删的是当前选中 ns 则重置为「全部」，并清理 ★常用 残留
  async function confirmDeleteNs() {
    if (!delNs) return
    if (!canWriteNs) {
      message.error('当前账号没有该集群的命名空间写权限')
      return
    }
    setBusy(true)
    try {
      await deleteNamespace(delNs, cluster)
      message.success(`已删除命名空间 ${delNs}`)
      if (delNs === namespace) setNamespace(ALL)
      setFavs((cur) => {
        if (!cur.includes(delNs)) return cur
        const next = cur.filter((x) => x !== delNs)
        saveFavs(cluster, next)
        return next
      })
      setDelNs(null)
      refresh()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  // 集群面板没有搜索框：行本身可聚焦，↑/↓/Home/End 在行间移动，Enter / 空格选中
  function onClusterListKeyDown(e: KeyboardEvent<HTMLDivElement>) {
    const rows = [...(clusterListRef.current?.querySelectorAll<HTMLElement>('[role="option"]') ?? [])]
    const cur = rows.indexOf(document.activeElement as HTMLElement)
    if (rows.length === 0 || cur === -1) return
    const to =
      e.key === 'ArrowDown' ? (cur + 1) % rows.length
      : e.key === 'ArrowUp' ? (cur - 1 + rows.length) % rows.length
      : e.key === 'Home' ? 0
      : e.key === 'End' ? rows.length - 1
      : -1
    if (to === -1) return
    e.preventDefault()
    rows[to].focus()
  }

  return (
    <>
      {clusters.length > 1 && (
        <Popover open={clusterOpen} onOpenChange={setClusterOpen}>
          <PopoverTrigger className={TRIGGER_CLASS} title="切换目标集群" style={TRIGGER_STYLE}>
            <span className="cds-ns-picker-prefix" style={{ color: 'var(--cds-text-tertiary)', fontWeight: 400 }}>集群</span>
            <span
              className="cds-ns-picker-value"
              style={{ fontWeight: 500, color: 'var(--cds-text-primary)', fontFamily: 'var(--font-anthropic-mono)' }}
            >
              {cluster || clusters[0]}
            </span>
            <Chevron open={clusterOpen} />
          </PopoverTrigger>
          <PopoverContent
            data-cds="Dialog"
            align="start"
            sideOffset={6}
            className="w-[240px] min-w-0 overflow-hidden rounded-[14px] p-0"
            initialFocus={() =>
              clusterListRef.current?.querySelector<HTMLElement>('[role="option"][tabindex="0"]') ??
              clusterListRef.current?.querySelector<HTMLElement>('[role="option"]') ??
              true
            }
          >
            <div style={{ padding: '10px 10px 8px' }}>
              <div style={PANEL_HEAD_STYLE}>
                <span>集群 CLUSTER</span>
                <span className="tabular-nums">{clusters.length}</span>
              </div>
              <div
                ref={clusterListRef}
                role="listbox"
                aria-label="集群"
                onKeyDown={onClusterListKeyDown}
                style={{ maxHeight: 260, overflowY: 'auto' }}
              >
                {clusters.map((c) => {
                  const active = c === cluster
                  return (
                    <PickerRow
                      key={c}
                      selected={active}
                      focusable={active || !clusters.includes(cluster)}
                      onClick={() => {
                        setCluster(c)
                        setClusterOpen(false)
                      }}
                    >
                      <Mono style={{ flex: 1, fontSize: 12, fontWeight: active ? 600 : 400 }}>{c}</Mono>
                      {active && <Check size={12} style={{ color: 'var(--cds-interact)' }} />}
                    </PickerRow>
                  )
                })}
              </div>
            </div>
          </PopoverContent>
        </Popover>
      )}
      <Popover
        open={open}
        onOpenChange={(v) => {
          setOpen(v)
          if (!v) {
            setQuery('')
            setActiveNs(null)
          }
        }}
      >
        <PopoverTrigger ref={triggerRef} className={TRIGGER_CLASS} style={TRIGGER_STYLE}>
          <span className="cds-ns-picker-prefix" style={{ color: 'var(--cds-text-tertiary)', fontWeight: 400 }}>命名空间</span>
          <span
            className="cds-ns-picker-value"
            style={{ fontWeight: 500, color: 'var(--cds-text-primary)', fontFamily: 'var(--font-anthropic-sans)' }}
          >
            {allNsSelected ? allNsTriggerLabel : namespace}
          </span>
          <Chevron open={open} />
        </PopoverTrigger>
        <PopoverContent
          data-cds="Dialog"
          align="start"
          sideOffset={6}
          className="w-[360px] min-w-0 overflow-hidden rounded-[14px] p-0"
          initialFocus={inputRef}
          // 因打开「新建 / 删除」弹窗而收起面板时，不把焦点还给触发器，否则会抢走弹窗里的焦点
          finalFocus={() => !(createOpen || delNs !== null)}
        >
          {/* 命名空间搜索 */}
          <div style={{ padding: '12px 12px 8px' }}>
            <div style={PANEL_HEAD_STYLE}>
              <span>命名空间 NAMESPACE</span>
              <span className="tabular-nums">
                {visible.length} / {allNs.length}
              </span>
            </div>
            <Input
              ref={inputRef}
              size="sm"
              allowClear
              value={query}
              onChange={(e) => {
                setQuery(e.target.value)
                setActiveNs(null)
              }}
              onClear={() => {
                setQuery('')
                setActiveNs(null)
                inputRef.current?.focus()
              }}
              onKeyDown={onSearchKeyDown}
              onPressEnter={pickByEnter}
              role="combobox"
              aria-label="过滤命名空间"
              aria-expanded
              aria-controls="kubea-ns-listbox"
              aria-autocomplete="list"
              aria-activedescendant={activeNs !== null && navRows.includes(activeNs) ? optionId(activeNs) : undefined}
              placeholder="输入以过滤命名空间…"
            />
          </div>

          <div
            ref={listRef}
            id="kubea-ns-listbox"
            role="listbox"
            aria-label="命名空间"
            style={{ maxHeight: 300, overflowY: 'auto', padding: '0 12px 8px' }}
          >
            <PickerRow
              id={optionId(ALL)}
              selected={allNsSelected}
              active={activeNs === ALL}
              onClick={() => pickNs(ALL)}
            >
              <span style={{ flex: 1, fontWeight: 500, fontSize: 13 }}>{allNsPanelLabel}</span>
              {allNsSelected && <Check size={12} style={{ color: 'var(--cds-interact)' }} />}
            </PickerRow>

            {favRows.length > 0 && (
              <div role="presentation" style={{ fontSize: 11, fontWeight: 600, color: 'var(--cds-warning)', padding: '8px 8px 4px' }}>
                ★ 常用
              </div>
            )}
            {favRows.map((n) => (
              <div
                key={n}
                role="presentation"
                data-fav-ns={n}
                onPointerDown={(e) => onFavPointerDown(n, e)}
                onPointerMove={onFavPointerMove}
                onPointerUp={onFavPointerUp}
                onPointerCancel={onFavPointerUp}
                style={{
                  position: 'relative',
                  transform: draggingFav === n ? 'rotate(-1.5deg) scale(1.015)' : undefined,
                  boxShadow: draggingFav === n ? 'var(--cds-shadow-md)' : undefined,
                  borderTop: dropTargetFav === n ? '2px solid var(--cds-interact)' : '2px solid transparent',
                  borderRadius: 'var(--cds-radius)',
                  transition: 'transform 120ms var(--cds-ease-swift), box-shadow 120ms ease',
                }}
              >
                <NsRow
                  id={optionId(n)}
                  name={n}
                  selected={n === namespace}
                  active={activeNs === n}
                  fav
                  deletable={!SYSTEM_NS.has(n) && canWriteNs}
                  onSelect={() => {
                    if (!draggingFav) pickNs(n)
                  }}
                  onFav={(e) => toggleFav(n, e)}
                  onDelete={(e) => askDelete(n, e)}
                />
              </div>
            ))}

            {otherRows.length > 0 && (
              <div role="presentation" style={{ fontSize: 11, fontWeight: 600, color: 'var(--cds-text-muted)', padding: '8px 8px 4px' }}>
                全部
              </div>
            )}
            {otherRows.map((n) => (
              <NsRow
                key={n}
                id={optionId(n)}
                name={n}
                selected={n === namespace}
                active={activeNs === n}
                fav={false}
                deletable={!SYSTEM_NS.has(n) && canWriteNs}
                onSelect={() => pickNs(n)}
                onFav={(e) => toggleFav(n, e)}
                onDelete={(e) => askDelete(n, e)}
              />
            ))}
            {allNs.length === 0 && (
              <div style={{ fontSize: 12, color: 'var(--cds-text-muted)', padding: '8px' }}>无命名空间</div>
            )}
          </div>

          {/* 新建命名空间入口 */}
          <WriteOnly perm="cluster.namespace.write" cluster={cluster} scopeLevel="cluster">
            <div style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)', padding: '6px 12px' }}>
              <PickerRow
                role="button"
                selected={false}
                focusable
                onClick={() => {
                  closePanel()
                  setCreateOpen(true)
                }}
              >
                <Plus size={12} style={{ color: 'var(--cds-interact)' }} />
                <span style={{ flex: 1, fontWeight: 500, fontSize: 13, color: 'var(--cds-interact)' }}>新建命名空间</span>
              </PickerRow>
            </div>
          </WriteOnly>
        </PopoverContent>
      </Popover>

      <CreateNsModal open={createOpen} busy={busy} finalFocus={triggerRef} onCancel={() => setCreateOpen(false)} onConfirm={confirmCreateNs} />

      <ConfirmationDialog
        open={delNs !== null}
        title={`删除命名空间 ${delNs ?? ''}`}
        description="将删除该命名空间及其中全部资源，不可恢复。"
        confirmLabel="删除"
        cancelLabel="取消"
        variant="danger"
        confirmLoading={busy}
        finalFocus={triggerRef}
        onConfirm={confirmDeleteNs}
        onClose={() => setDelNs(null)}
      />
    </>
  )
}

function Chevron({ open }: { open: boolean }) {
  const reduce = useReducedMotion()
  return (
    <motion.span
      aria-hidden="true"
      animate={{ rotate: open ? 180 : 0 }}
      transition={reduce ? { duration: 0 } : SPRING_TACTILE}
      className="inline-flex items-center justify-center"
      style={{ color: 'var(--cds-text-tertiary)' }}
    >
      <ChevronDown size={10} />
    </motion.span>
  )
}

// 面板行的共同外观：悬停 / 键盘高亮用 ghost 填充，选中态用交互色 tint（与原 antd controlItemBg* 同位）
const ROW_CLASS =
  'flex cursor-pointer items-center gap-2 rounded-[var(--cds-radius)] px-2 py-1.5 mb-px outline-none transition-[background-color,color] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] motion-reduce:transition-none focus-visible:bg-[var(--cds-fill-ghost-hover)]'
function rowTone(selected: boolean, active: boolean): string {
  return selected
    ? 'bg-[var(--cds-tint-interact)]'
    : active
      ? 'bg-[var(--cds-fill-ghost-hover)]'
      : 'hover:bg-[var(--cds-fill-ghost-hover)]'
}

function PickerRow({
  id,
  role = 'option',
  selected,
  active = false,
  focusable,
  onClick,
  children,
}: {
  id?: string
  /** 列表项是 option；listbox 之外的独立入口（新建命名空间）用 button，避免 option 脱离 listbox */
  role?: 'option' | 'button'
  selected: boolean
  /** 搜索框驱动的键盘高亮（焦点仍在输入框） */
  active?: boolean
  /** 行自身可聚焦（集群面板：无搜索框，靠行间 ↑/↓ 漫游） */
  focusable?: boolean
  onClick: () => void
  children: ReactNode
}) {
  return (
    <div
      id={id}
      role={role}
      aria-selected={role === 'option' ? selected : undefined}
      data-active={active ? 'true' : undefined}
      tabIndex={focusable ? 0 : focusable === false ? -1 : undefined}
      onClick={onClick}
      onKeyDown={(e) => {
        if (focusable !== undefined && (e.key === 'Enter' || e.key === ' ')) {
          e.preventDefault()
          onClick()
        }
      }}
      className={`${ROW_CLASS} ${rowTone(selected, active)}`}
    >
      {children}
    </div>
  )
}

function NsRow({
  id,
  name,
  selected,
  active,
  fav,
  deletable,
  onSelect,
  onFav,
  onDelete,
}: {
  id: string
  name: string
  selected: boolean
  active: boolean
  fav: boolean
  deletable: boolean
  onSelect: () => void
  onFav: (e: MouseEvent) => void
  onDelete: (e: MouseEvent) => void
}) {
  return (
    <div
      id={id}
      role="option"
      aria-selected={selected}
      data-active={active ? 'true' : undefined}
      onClick={onSelect}
      className={`group ${ROW_CLASS} ${rowTone(selected, active)}`}
    >
      <span
        style={{
          flex: 1,
          fontFamily: 'var(--font-anthropic-mono)',
          fontSize: 12,
          minWidth: 0,
          overflow: 'hidden',
          textOverflow: 'ellipsis',
          whiteSpace: 'nowrap',
        }}
      >
        {name}
      </span>
      {deletable && (
        <button
          type="button"
          tabIndex={-1}
          onClick={onDelete}
          title="删除命名空间"
          aria-label={`删除命名空间 ${name}`}
          className="hidden flex-none cursor-pointer items-center border-0 bg-transparent p-0 transition-[transform,opacity] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] hover:scale-110 active:scale-90 motion-reduce:transition-none motion-reduce:hover:scale-100 motion-reduce:active:scale-100 group-hover:inline-flex"
          style={{ color: 'var(--cds-error)' }}
        >
          <Trash2 size={12} />
        </button>
      )}
      <button
        type="button"
        tabIndex={-1}
        onClick={onFav}
        title={fav ? '取消常用' : '设为常用'}
        aria-label={fav ? `取消常用 ${name}` : `设为常用 ${name}`}
        className="inline-flex flex-none cursor-pointer items-center justify-center border-0 bg-transparent p-0 transition-[color,transform] duration-[var(--cds-dur-snap)] ease-[var(--cds-ease-swift)] hover:scale-110 active:scale-90 motion-reduce:transition-none motion-reduce:hover:scale-100 motion-reduce:active:scale-100"
        style={{ width: 18, color: fav ? 'var(--cds-warning)' : 'var(--cds-text-muted)' }}
      >
        <Star size={12} fill={fav ? 'currentColor' : 'none'} />
      </button>
      {selected && <Check size={12} style={{ color: 'var(--cds-interact)' }} />}
    </div>
  )
}

// 新建命名空间弹窗：名称必填（RFC 1123 label），标签键值对可选
function CreateNsModal({
  open,
  busy,
  finalFocus,
  onCancel,
  onConfirm,
}: {
  open: boolean
  busy: boolean
  finalFocus: ConfirmationDialogProps['finalFocus']
  onCancel: () => void
  onConfirm: (name: string, labels: Record<string, string>) => void
}) {
  const [name, setName] = useState('')
  const [labelRows, setLabelRows] = useState<{ k: string; v: string }[]>([])
  const trimmed = name.trim()
  // RFC 1123 label：小写字母/数字/-，首尾须为字母或数字，最长 63
  const valid = trimmed.length > 0 && trimmed.length <= 63 && /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(trimmed)

  function submit() {
    const labels: Record<string, string> = {}
    for (const r of labelRows) {
      const k = r.k.trim()
      if (k) labels[k] = r.v.trim()
    }
    onConfirm(trimmed, labels)
  }

  return (
    <ConfirmationDialog
      open={open}
      title="新建命名空间"
      confirmLabel="创建"
      cancelLabel="取消"
      confirmLoading={busy}
      confirmDisabled={!valid}
      finalFocus={finalFocus}
      onConfirm={submit}
      onClose={onCancel}
      size="sm"
    >
      <div style={{ fontSize: 12, color: 'var(--cds-text-muted)', marginBottom: 16 }}>
        创建一个新的 Namespace
      </div>
      <div style={{ fontSize: 12, fontWeight: 600, marginBottom: 6 }}>名称（RFC 1123：小写字母 / 数字 / -，≤63 字符）</div>
      <Input
        autoFocus
        value={name}
        onChange={(e) => setName(e.target.value)}
        placeholder="如 team-alpha"
        status={trimmed !== '' && !valid ? 'error' : undefined}
      />
      {trimmed !== '' && !valid && (
        <div style={{ fontSize: 12, color: 'var(--cds-error)', marginTop: 4 }}>仅允许小写字母、数字与 -，且首尾须为字母或数字</div>
      )}

      <div style={{ fontSize: 12, fontWeight: 600, margin: '14px 0 6px' }}>标签（可选）</div>
      {labelRows.map((r, i) => (
        <div key={i} style={{ display: 'flex', gap: 8, marginBottom: 8 }}>
          <Input
            value={r.k}
            onChange={(e) => setLabelRows(labelRows.map((x, j) => (j === i ? { ...x, k: e.target.value } : x)))}
            placeholder="键"
          />
          <Input
            value={r.v}
            onChange={(e) => setLabelRows(labelRows.map((x, j) => (j === i ? { ...x, v: e.target.value } : x)))}
            placeholder="值"
          />
          <CdsButton
            variant="secondary"
            size="icon"
            aria-label="移除该标签行"
            icon={<X size={13} />}
            onClick={() => setLabelRows(labelRows.filter((_, j) => j !== i))}
            style={{ flex: 'none', width: 'var(--cds-h-control)', height: 'var(--cds-h-control)' }}
          />
        </div>
      ))}
      <CdsButton variant="secondary" size="sm" icon={<Plus size={13} />} onClick={() => setLabelRows([...labelRows, { k: '', v: '' }])}>
        添加标签
      </CdsButton>
    </ConfirmationDialog>
  )
}

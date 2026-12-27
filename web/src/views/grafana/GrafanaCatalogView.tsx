import { useMemo, useState } from 'react'
import { ExternalLink, FolderOpen, Search, Star } from 'lucide-react'
import type {
  GrafanaDashboardSummary,
  GrafanaFolderItem,
  GrafanaSceneHint,
} from '../../api/grafana'
import { CdsButton, Card, EmptyState, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { Input } from '../../components/ui/input'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { GENERAL_FOLDER_UID } from './grafanaModel'

const SCENE_CHIPS: { value: GrafanaSceneHint | '__all__'; label: string }[] = [
  { value: '__all__', label: '全部场景' },
  { value: 'cluster', label: '集群总览' },
  { value: 'node', label: '主机节点' },
  { value: 'pod', label: '容器 / Pod' },
  { value: 'namespace', label: '命名空间' },
]

const SCENE_TAG_TEXT: Record<string, string> = {
  cluster: '集群',
  node: '节点',
  pod: 'Pod',
  namespace: '命名空间',
}

// 卡片右上角的 24px 方形图标钮（antd small text 钮同尺寸）
const ICON_BTN_STYLE = { width: 'var(--cds-h-control--xs)', paddingInline: 0 } as const

export interface GrafanaCatalogViewProps {
  folders: GrafanaFolderItem[]
  dashboards: GrafanaDashboardSummary[]
  activeUid: string
  favoriteUids: string[]
  externalBaseUrl: string
  onSelectDashboard: (uid: string) => void
  onToggleFavorite: (uid: string) => void
}

export function GrafanaCatalogView({
  folders,
  dashboards,
  activeUid,
  favoriteUids,
  externalBaseUrl,
  onSelectDashboard,
  onToggleFavorite,
}: GrafanaCatalogViewProps) {
  const [keyword, setKeyword] = useState('')
  const [folderFilter, setFolderFilter] = useState<string>('__all__')
  const [sceneFilter, setSceneFilter] = useState<GrafanaSceneHint | '__all__'>('__all__')

  const favSet = useMemo(() => new Set(favoriteUids), [favoriteUids])

  const filtered = useMemo(() => {
    const q = keyword.trim().toLowerCase()
    return dashboards.filter((d) => {
      if (folderFilter !== '__all__' && (d.folderUid || GENERAL_FOLDER_UID) !== folderFilter) {
        return false
      }
      if (sceneFilter !== '__all__' && !(d.sceneHints ?? []).includes(sceneFilter)) {
        return false
      }
      if (!q) return true
      return (
        d.title.toLowerCase().includes(q) ||
        (d.folderTitle || '').toLowerCase().includes(q) ||
        d.uid.toLowerCase().includes(q) ||
        (d.tags ?? []).some((t) => t.toLowerCase().includes(q))
      )
    })
  }, [dashboards, folderFilter, sceneFilter, keyword])

  const favoriteItems = useMemo(
    () => filtered.filter((d) => favSet.has(d.uid)),
    [filtered, favSet],
  )

  const groupedByFolder = useMemo(() => {
    const map = new Map<string, { uid: string; title: string; items: GrafanaDashboardSummary[] }>()
    for (const d of filtered) {
      const fUid = d.folderUid || GENERAL_FOLDER_UID
      const fTitle = d.folderTitle || 'General'
      const existing = map.get(fUid)
      if (existing) {
        existing.items.push(d)
      } else {
        map.set(fUid, { uid: fUid, title: fTitle, items: [d] })
      }
    }
    return Array.from(map.values())
  }, [filtered])

  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
      {/* 目录筛选工具条 */}
      <Card style={{ padding: '12px 16px' }}>
        <div
          style={{
            display: 'flex',
            alignItems: 'center',
            justifyContent: 'space-between',
            gap: 12,
            flexWrap: 'wrap',
          }}
        >
          <Input
            allowClear
            prefix={<Search size="1em" aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />}
            placeholder="按标题、标签、目录或 UID 检索监控大盘…"
            aria-label="检索监控大盘"
            value={keyword}
            onChange={(e) => setKeyword(e.target.value)}
            onClear={() => setKeyword('')}
            className="w-[320px] max-w-full"
          />

          <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
            {SCENE_CHIPS.map((chip) => {
              const active = sceneFilter === chip.value
              return (
                <button
                  key={chip.value}
                  type="button"
                  onClick={() => setSceneFilter(chip.value)}
                  style={{
                    height: 28,
                    padding: '0 10px',
                    borderRadius: 6,
                    border: 'none',
                    fontSize: 12,
                    fontWeight: active ? 600 : 400,
                    background: active ? 'var(--cds-tint-interact)' : 'var(--cds-alpha-1)',
                    color: active ? 'var(--cds-interact-text)' : 'var(--cds-text-secondary)',
                    cursor: 'pointer',
                  }}
                >
                  {chip.label}
                </button>
              )
            })}
          </div>
        </div>

        {folders.length > 1 && (
          <div
            style={{
              marginTop: 10,
              paddingTop: 10,
              borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
              display: 'flex',
              alignItems: 'center',
              gap: 6,
              flexWrap: 'wrap',
            }}
          >
            <FolderChip
              active={folderFilter === '__all__'}
              title="全部目录"
              count={dashboards.length}
              onClick={() => setFolderFilter('__all__')}
            />
            {folders.map((f) => (
              <FolderChip
                key={f.uid}
                active={folderFilter === f.uid}
                title={f.title}
                count={f.count}
                onClick={() => setFolderFilter(f.uid)}
              />
            ))}
          </div>
        )}
      </Card>

      {filtered.length === 0 ? (
        <Card>
          <EmptyState
            title="没有符合筛选条件的监控大盘"
            hint="请尝试清空关键词或切换其他目录与场景分类"
          />
        </Card>
      ) : (
        <>
          {favoriteItems.length > 0 && (
            <FolderSection
              title="常用收藏置顶"
              count={favoriteItems.length}
              items={favoriteItems}
              activeUid={activeUid}
              favSet={favSet}
              externalBaseUrl={externalBaseUrl}
              onSelectDashboard={onSelectDashboard}
              onToggleFavorite={onToggleFavorite}
            />
          )}

          {groupedByFolder.map((group) => (
            <FolderSection
              key={group.uid}
              title={group.title}
              count={group.items.length}
              items={group.items}
              activeUid={activeUid}
              favSet={favSet}
              externalBaseUrl={externalBaseUrl}
              onSelectDashboard={onSelectDashboard}
              onToggleFavorite={onToggleFavorite}
            />
          ))}
        </>
      )}
    </div>
  )
}

function FolderChip({
  active,
  title,
  count,
  onClick,
}: {
  active: boolean
  title: string
  count: number
  onClick: () => void
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      style={{
        display: 'inline-flex',
        alignItems: 'center',
        gap: 5,
        height: 26,
        padding: '0 10px',
        borderRadius: 6,
        border: 'none',
        fontSize: 12,
        fontWeight: active ? 600 : 400,
        background: active ? 'var(--cds-tint-interact)' : 'var(--cds-alpha-1)',
        color: active ? 'var(--cds-interact-text)' : 'var(--cds-text-secondary)',
        cursor: 'pointer',
      }}
    >
      <FolderOpen size={11} aria-hidden="true" />
      <span>{title}</span>
      <span className="tabular-nums" style={{ fontSize: 11, opacity: 0.72 }}>
        {count}
      </span>
    </button>
  )
}

function FolderSection({
  title,
  count,
  items,
  activeUid,
  favSet,
  externalBaseUrl,
  onSelectDashboard,
  onToggleFavorite,
}: {
  title: string
  count: number
  items: GrafanaDashboardSummary[]
  activeUid: string
  favSet: Set<string>
  externalBaseUrl: string
  onSelectDashboard: (uid: string) => void
  onToggleFavorite: (uid: string) => void
}) {
  return (
    <div>
      <div
        style={{
          display: 'flex',
          alignItems: 'center',
          gap: 8,
          marginBottom: 10,
          padding: '0 2px',
        }}
      >
        <span style={{ fontSize: 13, fontWeight: 600, color: 'var(--cds-text-secondary)' }}>
          {title}
        </span>
        <span
          className="tabular-nums"
          style={{
            fontSize: 11,
            color: 'var(--cds-text-tertiary)',
            padding: '1px 6px',
            borderRadius: 999,
            background: 'var(--cds-alpha-1)',
          }}
        >
          {count}
        </span>
      </div>

      <div
        style={{
          display: 'grid',
          gridTemplateColumns: 'repeat(auto-fill, minmax(290px, 1fr))',
          gap: 12,
        }}
      >
        {items.map((item) => {
          const isCurrent = item.uid === activeUid
          const starred = favSet.has(item.uid)
          const rawExternal =
            externalBaseUrl && item.url
              ? `${externalBaseUrl.replace(/\/$/, '')}${item.url.startsWith('/') ? '' : '/'}${item.url}`
              : ''

          return (
            <Card
              key={item.uid}
              onClick={() => onSelectDashboard(item.uid)}
              style={{
                padding: '14px 16px',
                cursor: 'pointer',
                boxShadow: isCurrent
                  ? '0 0 0 1px var(--cds-interact), var(--cds-panel-shadow)'
                  : undefined,
              }}
            >
              <div
                style={{
                  display: 'flex',
                  alignItems: 'flex-start',
                  justifyContent: 'space-between',
                  gap: 8,
                }}
              >
                <div style={{ minWidth: 0, flex: 1 }}>
                  <div
                    style={{
                      fontSize: 14,
                      fontWeight: 600,
                      color: 'var(--cds-text-primary)',
                      lineHeight: 1.4,
                      wordBreak: 'break-word',
                    }}
                  >
                    {item.title}
                  </div>
                  <div
                    style={{
                      fontSize: 12,
                      color: 'var(--cds-text-tertiary)',
                      marginTop: 4,
                      display: 'flex',
                      alignItems: 'center',
                      gap: 8,
                    }}
                  >
                    <span>{item.folderTitle || 'General'}</span>
                    <Mono style={{ fontSize: 11 }}>{item.uid.slice(0, 14)}</Mono>
                  </div>
                </div>

                <div style={{ display: 'flex', alignItems: 'center', gap: 2, flexShrink: 0 }}>
                  {rawExternal && (
                    <SimpleTooltip title="在 Grafana 原站打开">
                      <CdsButton
                        variant="ghost"
                        size="xs"
                        style={ICON_BTN_STYLE}
                        aria-label={`在原站打开 ${item.title}`}
                        icon={<ExternalLink size={12} aria-hidden="true" />}
                        onClick={(e) => {
                          e.stopPropagation()
                          window.open(rawExternal, '_blank', 'noopener,noreferrer')
                        }}
                      />
                    </SimpleTooltip>
                  )}
                  <SimpleTooltip title={starred ? '取消收藏' : '收藏置顶'}>
                    <CdsButton
                      variant="ghost"
                      size="xs"
                      style={ICON_BTN_STYLE}
                      aria-label={starred ? `取消收藏 ${item.title}` : `收藏 ${item.title}`}
                      icon={
                        starred ? (
                          <Star size={14} aria-hidden="true" fill="currentColor" style={{ color: 'var(--cds-warning)' }} />
                        ) : (
                          <Star size={14} aria-hidden="true" style={{ color: 'var(--cds-text-tertiary)' }} />
                        )
                      }
                      onClick={(e) => {
                        e.stopPropagation()
                        onToggleFavorite(item.uid)
                      }}
                    />
                  </SimpleTooltip>
                </div>
              </div>

              {((item.sceneHints?.length ?? 0) > 0 || (item.tags?.length ?? 0) > 0) && (
                <div
                  style={{
                    display: 'flex',
                    alignItems: 'center',
                    gap: 6,
                    flexWrap: 'wrap',
                    marginTop: 10,
                  }}
                >
                  {(item.sceneHints ?? []).map((hint) => (
                    <Badge key={`scene-${hint}`} tone="info" size="sm">
                      {SCENE_TAG_TEXT[hint] ?? hint}
                    </Badge>
                  ))}
                  {(item.tags ?? []).slice(0, 3).map((tag) => (
                    <Badge key={tag} size="sm">
                      {tag}
                    </Badge>
                  ))}
                </div>
              )}
            </Card>
          )
        })}
      </div>
    </div>
  )
}

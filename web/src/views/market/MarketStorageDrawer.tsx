import { useId, useState } from 'react'
import { Brush, Eye, Save, Trash2 } from 'lucide-react'
import { runMarketStorageCleanup, updateMarketStorageSettings } from '../../api/marketStorage'
import type {
  MarketStorageGCCandidate,
  MarketStorageGCResult,
  MarketStorageOverview,
  MarketStorageSettings,
} from '../../api/marketStorage'
import { CDS_DARK_SERIES_PALETTE, CDS_LIGHT_SERIES_PALETTE } from '../../components/echartTheme'
import {
  CdsButton,
  ConfirmationDialog,
  Mono,
  ReadonlyDisabled,
  SegmentedControl,
  SkeletonBlock,
  StatusDot,
  WriteOnly,
} from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { Checkbox } from '../../components/ui/checkbox'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { NumberInput } from '../../components/ui/number-input'
import { Sheet, SheetBody, SheetContent, SheetFooter, SheetHeader, SheetTitle } from '../../components/ui/sheet'
import { Switch } from '../../components/ui/switch'
import { SimpleTooltip } from '../../components/ui/tooltip'
import { Text } from '../../components/ui/typography'
import { useMessage } from '../../components/ui/use-message'
import { useApp } from '../../context/AppContext'
import { useAuth } from '../../context/AuthContext'
import { formatBytes, formatDateTime } from '../../lib/format'
import { tagColorToTone } from './marketTagTone'

export interface MarketStorageDrawerProps {
  open: boolean
  overview: MarketStorageOverview | null
  loading?: boolean
  onClose: () => void
  onChanged: () => void
}

interface StoragePolicyFormState {
  image_retention_days: number
  retention_clock_mode: 'last_used_at' | 'created_at'
  protect_unsynced_images: boolean
  protect_tool_images: boolean
  raw_bundle_cleanup_mode: 'after_parse' | 'ttl_hours'
  raw_bundle_retention_hours: number
  gc_interval_hours: number
  quota_warn_gib: number
}

const RETENTION_PRESETS: Array<{ label: string; days: number }> = [
  { label: '7天', days: 7 },
  { label: '14天', days: 14 },
  { label: '30天', days: 30 },
  { label: '永久(0)', days: 0 },
]

const KIND_LABELS: Record<string, { label: string; color: string }> = {
  image_archive: { label: '镜像归档', color: 'blue' },
  raw_bundle: { label: '原始离线包', color: 'purple' },
  staging_part: { label: '分片缓存', color: 'default' },
  orphan_object: { label: '孤儿对象', color: 'orange' },
}

function toPolicyForm(settings?: MarketStorageSettings | null): StoragePolicyFormState {
  const clockRaw = (settings?.retention_clock_mode ?? 'last_used_at').trim().toLowerCase()
  const rawCleanupMode = settings?.raw_bundle_cleanup_mode
    ? settings.raw_bundle_cleanup_mode.trim().toLowerCase()
    : settings?.auto_cleanup_raw_bundles === false
      ? 'ttl_hours'
      : 'after_parse'
  return {
    image_retention_days: settings?.image_retention_days ?? 7,
    retention_clock_mode: clockRaw === 'created_at' ? 'created_at' : 'last_used_at',
    protect_unsynced_images: settings?.protect_unsynced_images ?? true,
    protect_tool_images: settings?.protect_tool_images ?? true,
    raw_bundle_cleanup_mode: rawCleanupMode === 'ttl_hours' ? 'ttl_hours' : 'after_parse',
    raw_bundle_retention_hours: settings?.raw_bundle_retention_hours ?? 24,
    gc_interval_hours: settings?.gc_interval_hours ?? 6,
    quota_warn_gib: settings?.quota_warn_gib ?? 15,
  }
}

const sectionTitleClass = 'text-body font-semibold text-[var(--cds-text-primary)]'
const labelClass = 'mb-1 block text-footnote font-medium text-[var(--cds-text-secondary)]'

export function MarketStorageDrawer({
  open,
  overview,
  loading = false,
  onClose,
  onChanged,
}: MarketStorageDrawerProps) {
  const message = useMessage()
  const { resolvedTheme } = useApp()
  const auth = useAuth()
  const canWrite = auth.me ? auth.canAccess('market.write', { scopeLevel: 'platform' }) : false
  const uid = useId()
  const ids = {
    days: `${uid}-days`,
    clock: `${uid}-clock`,
    unsynced: `${uid}-unsynced`,
    tool: `${uid}-tool`,
    rawMode: `${uid}-rawmode`,
    rawHours: `${uid}-rawhours`,
    gc: `${uid}-gc`,
    quota: `${uid}-quota`,
  }

  const syncKey = `${open ? '1' : '0'}:${overview?.settings?.updated_at ?? ''}:${overview?.settings?.image_retention_days ?? ''}:${overview?.settings?.retention_clock_mode ?? ''}:${overview?.settings?.raw_bundle_cleanup_mode ?? ''}:${overview?.settings?.protect_unsynced_images ? '1' : '0'}:${overview?.settings?.protect_tool_images ? '1' : '0'}`
  const [prevSyncKey, setPrevSyncKey] = useState(syncKey)
  const [form, setForm] = useState<StoragePolicyFormState>(() => toPolicyForm(overview?.settings))
  const [saving, setSaving] = useState(false)
  const [dryRunning, setDryRunning] = useState(false)
  const [cleaning, setCleaning] = useState(false)
  const [includeUnsynced, setIncludeUnsynced] = useState(false)
  const [previewOpen, setPreviewOpen] = useState(false)
  const [gcResult, setGcResult] = useState<MarketStorageGCResult | null>(null)
  const [confirmCleanupOpen, setConfirmCleanupOpen] = useState(false)

  if (prevSyncKey !== syncKey) {
    setPrevSyncKey(syncKey)
    setForm(toPolicyForm(overview?.settings))
    if (!open) {
      setPreviewOpen(false)
      setConfirmCleanupOpen(false)
    }
  }

  const palette = resolvedTheme === 'light' ? CDS_LIGHT_SERIES_PALETTE : CDS_DARK_SERIES_PALETTE
  const bd = overview?.breakdown
  const imageBytes = overview?.image_bytes ?? bd?.image_archives_bytes ?? 0
  const chartBytes = overview?.chart_bytes ?? bd?.charts_bytes ?? 0
  const stackBytes = overview?.stack_bytes ?? bd?.stack_bytes ?? 0
  const rawBundleBytes = overview?.raw_bundle_bytes ?? bd?.raw_bundles_bytes ?? 0
  const stagingBytes = overview?.staging_bytes ?? bd?.staging_bytes ?? 0
  const totalBytes =
    overview?.total_bytes ??
    bd?.total_bytes ??
    imageBytes + chartBytes + stackBytes + rawBundleBytes + stagingBytes

  const segments = [
    { key: 'images', label: '镜像归档', bytes: imageBytes, color: palette[0] },
    { key: 'charts', label: 'Helm Charts', bytes: chartBytes, color: palette[1] },
    { key: 'stacks', label: 'Stack 编排', bytes: stackBytes, color: palette[2] },
    { key: 'raw', label: '原始离线包', bytes: rawBundleBytes, color: palette[3] },
    { key: 'staging', label: '分片缓存', bytes: stagingBytes, color: palette[7] },
  ]

  const archiveCount = overview?.image_archive_count ?? bd?.image_archive_count ?? 0
  const pinnedCount = overview?.pinned_archive_count ?? bd?.pinned_archive_count ?? 0
  const evictedCount = overview?.evicted_archive_count ?? bd?.evicted_image_count ?? 0
  const reclaimableBytes = overview?.reclaimable_bytes ?? bd?.pending_raw_cleanup_bytes ?? 0
  const reclaimableArchives = overview?.reclaimable_archives ?? 0
  const quotaWarnBytes = overview?.quota_warn_bytes ?? 0
  const usagePct =
    typeof overview?.usage_ratio === 'number' && quotaWarnBytes > 0
      ? Math.round(overview.usage_ratio * 100)
      : quotaWarnBytes > 0
        ? Math.round((totalBytes / quotaWarnBytes) * 100)
        : null

  async function handleSavePolicy() {
    setSaving(true)
    try {
      await updateMarketStorageSettings({
        image_retention_days: form.image_retention_days,
        retention_clock_mode: form.retention_clock_mode,
        protect_unsynced_images: form.protect_unsynced_images,
        protect_tool_images: form.protect_tool_images,
        raw_bundle_cleanup_mode: form.raw_bundle_cleanup_mode,
        auto_cleanup_raw_bundles: form.raw_bundle_cleanup_mode === 'after_parse',
        raw_bundle_retention_hours: form.raw_bundle_retention_hours,
        gc_interval_hours: form.gc_interval_hours,
        quota_warn_gib: form.quota_warn_gib,
      })
      message.success('应用市场存储留存策略已保存')
      onChanged()
    } catch (e) {
      message.error((e as Error).message || '保存存储策略失败')
    } finally {
      setSaving(false)
    }
  }

  async function handleDryRun() {
    setDryRunning(true)
    try {
      const res = await runMarketStorageCleanup({
        dry_run: true,
        include_unsynced: includeUnsynced,
      })
      setGcResult(res)
      setPreviewOpen(true)
      const count = res.candidates?.length ?? 0
      message.info(
        count > 0
          ? `预检完成：发现 ${count} 个可回收对象，预计释放 ${formatBytes(res.freed_bytes)}`
          : '预检完成：当前暂无满足淘汰条件的存储对象',
      )
    } catch (e) {
      message.error((e as Error).message || '存储回收预检失败')
    } finally {
      setDryRunning(false)
    }
  }

  async function handleExecuteCleanup() {
    setCleaning(true)
    try {
      const res = await runMarketStorageCleanup({
        dry_run: false,
        include_unsynced: includeUnsynced,
      })
      setGcResult(res)
      setPreviewOpen(true)
      setConfirmCleanupOpen(false)
      if ((res.errors?.length ?? 0) > 0) {
        message.warning(
          `清理部分完成（释放 ${formatBytes(res.freed_bytes)}），但有 ${res.errors!.length} 项失败`,
        )
      } else {
        message.success(
          `清理完成：淘汰 ${res.evicted_archives} 份镜像归档、清理 ${res.cleaned_raw_bundles} 个原始包，共释放 ${formatBytes(res.freed_bytes)}`,
        )
      }
      onChanged()
    } catch (e) {
      message.error((e as Error).message || '执行存储清理失败')
    } finally {
      setCleaning(false)
    }
  }

  const candidateColumns: DataColumn<MarketStorageGCCandidate>[] = [
    {
      key: 'kind',
      title: '类型',
      width: 105,
      render: (_, r) => {
        const meta = KIND_LABELS[r.kind] ?? { label: r.kind, color: 'default' }
        return <Tag tone={tagColorToTone(meta.color)}>{meta.label}</Tag>
      },
    },
    {
      key: 'object',
      title: '对象 / 应用',
      minWidth: 200,
      render: (_, r) => (
        <div className="min-w-0">
          <div className="text-footnote font-medium text-[var(--cds-text-primary)]">
            {r.display_name || r.app_id || r.object_key}
          </div>
          <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{r.object_key}</Mono>
          {r.image_names && r.image_names.length > 0 && (
            <div className="mt-0.5 text-caption text-[var(--cds-text-secondary)]">
              {r.image_names.slice(0, 2).join(', ')}
              {r.image_names.length > 2 ? ` 等 ${r.image_names.length} 个镜像` : ''}
            </div>
          )}
        </div>
      ),
    },
    {
      key: 'size',
      title: '体积',
      width: 95,
      align: 'right',
      render: (_, r) => <Mono style={{ fontSize: 12 }}>{formatBytes(r.size_bytes)}</Mono>,
    },
    {
      key: 'reason',
      title: '淘汰原因 / 最近使用',
      width: 180,
      render: (_, r) => (
        <div className="text-caption text-[var(--cds-text-secondary)]">
          <div>{r.reason || '超过留存周期'}</div>
          {r.last_used_at && (
            <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
              {formatDateTime(r.last_used_at)}
            </Mono>
          )}
        </div>
      ),
    },
  ]

  const lastGc = overview?.last_gc
  const toggleRow = (id: string, title: string, hint: string, checked: boolean, onChange: (v: boolean) => void) => (
    <div
      className="flex min-w-0 flex-[1_1_260px] items-center justify-between px-3 py-2"
      style={{ borderRadius: 'var(--cds-radius, 8px)', background: 'var(--cds-surface-3)' }}
    >
      <div className="pr-2.5">
        <div id={id} className="text-footnote font-medium text-[var(--cds-text-primary)]">{title}</div>
        <Text type="secondary" size="caption">{hint}</Text>
      </div>
      <Switch aria-labelledby={id} checked={checked} onCheckedChange={onChange} />
    </div>
  )

  return (
    <>
      <Sheet open={open} onOpenChange={(next) => !next && onClose()}>
        <SheetContent width={736}>
          <SheetHeader>
            <SheetTitle>
              <span className="flex flex-wrap items-center gap-2">
                <span>应用市场存储水位与留存策略</span>
                {overview?.bucket && (
                  <Tag tone={tagColorToTone('blue')}>
                    <Mono>{overview.bucket}</Mono>
                  </Tag>
                )}
                {overview?.over_warn_quota && <Tag tone={tagColorToTone('warning')}>超出告警阈值</Tag>}
              </span>
            </SheetTitle>
          </SheetHeader>
          <SheetBody>
            <div className="flex flex-col gap-[18px]">
              {overview?.over_warn_quota && (
                <Alert
                  tone="warning"
                  showIcon
                  title={`S3 存储总占用 ${formatBytes(totalBytes)} 已达到或超过告警阈值 (${formatBytes(quotaWarnBytes)})`}
                  description="建议先执行 Dry-Run 预检确认可淘汰的过期镜像归档，或适当调小留存天数。"
                />
              )}

              {/* Section 1: Storage Watermark Overview */}
              <div className="p-3.5" style={{ borderRadius: 'var(--radius-card)', background: 'var(--cds-surface-3)' }}>
                <div className="mb-2.5 flex flex-wrap items-center justify-between gap-2">
                  <span className={sectionTitleClass}>S3 对象存储水位分布</span>
                  <div className="flex flex-wrap items-center gap-3 tabular-nums">
                    <span className="text-footnote text-[var(--cds-text-secondary)]">
                      总计 <Mono className="font-semibold" style={{ color: 'var(--cds-text-primary)' }}>{formatBytes(totalBytes)}</Mono>
                      {usagePct !== null && (
                        <Mono style={{ color: overview?.over_warn_quota ? 'var(--cds-warning)' : 'var(--cds-text-tertiary)' }}>
                          {' '}({usagePct}% / {formatBytes(quotaWarnBytes)})
                        </Mono>
                      )}
                    </span>
                    <span className="text-footnote text-[var(--cds-text-secondary)]">
                      可回收{' '}
                      <Mono className="font-semibold" style={{ color: reclaimableBytes > 0 ? 'var(--cds-interact-text)' : 'var(--cds-text-primary)' }}>
                        {formatBytes(reclaimableBytes)}
                      </Mono>
                      {reclaimableArchives > 0 && <Mono style={{ color: 'var(--cds-text-tertiary)' }}> ({reclaimableArchives} 归档)</Mono>}
                    </span>
                  </div>
                </div>

                {loading && !overview ? (
                  <SkeletonBlock rows={3} label="正在统计 S3 存储水位…" />
                ) : (
                  <>
                    <div
                      role="img"
                      aria-label="应用市场存储占用分布条"
                      className="mb-3 flex h-2.5 gap-px overflow-hidden rounded-full"
                      style={{ background: 'var(--cds-alpha-2)' }}
                    >
                      {totalBytes > 0 &&
                        segments.map((seg) => {
                          if (seg.bytes <= 0) return null
                          const pct = Math.max(1, (seg.bytes / totalBytes) * 100)
                          return (
                            <SimpleTooltip key={seg.key} title={`${seg.label}: ${formatBytes(seg.bytes)} (${pct.toFixed(1)}%)`}>
                              <div
                                className="h-full"
                                style={{
                                  width: `${pct}%`,
                                  background: seg.color,
                                  transition: 'width 180ms var(--cds-ease-swift)',
                                }}
                              />
                            </SimpleTooltip>
                          )
                        })}
                    </div>

                    <div className="mb-2.5 flex flex-wrap gap-3.5 tabular-nums">
                      {segments.map((seg) => (
                        <div key={seg.key} className="flex items-center gap-1.5 text-footnote">
                          <span className="size-2 shrink-0 rounded-[2px]" style={{ background: seg.color }} />
                          <span className="text-[var(--cds-text-secondary)]">{seg.label}</span>
                          <Mono className="font-medium" style={{ color: 'var(--cds-text-primary)' }}>
                            {formatBytes(seg.bytes)}
                          </Mono>
                        </div>
                      ))}
                    </div>

                    <div
                      className="flex flex-wrap items-center justify-between gap-2 pt-2.5 text-footnote tabular-nums"
                      style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}
                    >
                      <div className="flex flex-wrap gap-3.5">
                        <StatusDot kind="ready" label={<>在库归档 <Mono>{archiveCount}</Mono></>} />
                        <StatusDot kind="running" label={<>已 Pin 固定 <Mono>{pinnedCount}</Mono></>} />
                        <StatusDot kind="muted" label={<>已淘汰归档 <Mono>{evictedCount}</Mono></>} />
                      </div>
                      <span className="text-[var(--cds-text-tertiary)]">
                        {lastGc ? (
                          <>
                            最近 GC：<Mono>{formatDateTime(lastGc.run_at)}</Mono> · 释放{' '}
                            <Mono style={{ color: 'var(--cds-text-primary)' }}>{formatBytes(lastGc.freed_bytes)}</Mono>
                            {' '}({lastGc.evicted_archives} 归档 / {lastGc.cleaned_raw_bundles} 原始包)
                          </>
                        ) : (
                          '尚未执行过存储 GC'
                        )}
                      </span>
                    </div>
                  </>
                )}
              </div>

              {/* Section 2: Retention Policy Form */}
              <div className="flex flex-col gap-3">
                <span className={sectionTitleClass}>留存与自动回收策略</span>
                <ReadonlyDisabled perm="market.write" scopeLevel="platform">
                  <div className="flex flex-col gap-3">
                    <div>
                      <label htmlFor={ids.days} className={labelClass}>镜像 tar 归档留存天数 (0 表示永久留存)</label>
                      <div className="flex flex-wrap items-center gap-2">
                        <div className="w-[130px]">
                          <NumberInput
                            id={ids.days}
                            min={0}
                            max={3650}
                            value={form.image_retention_days}
                            onChange={(v) =>
                              setForm((prev) => ({
                                ...prev,
                                image_retention_days: typeof v === 'number' ? v : 0,
                              }))
                            }
                            suffix="天"
                          />
                        </div>
                        <div className="flex flex-wrap gap-1.5">
                          {RETENTION_PRESETS.map((preset) => (
                            <CdsButton
                              key={preset.days}
                              size="xs"
                              variant={form.image_retention_days === preset.days ? 'tinted' : 'secondary'}
                              onClick={() => setForm((prev) => ({ ...prev, image_retention_days: preset.days }))}
                            >
                              {preset.label}
                            </CdsButton>
                          ))}
                        </div>
                      </div>
                    </div>

                    <div>
                      <span id={ids.clock} className={labelClass}>留存计时基准 (retention_clock_mode)</span>
                      <SegmentedControl<'last_used_at' | 'created_at'>
                        size="sm"
                        disabled={!canWrite || undefined}
                        value={form.retention_clock_mode}
                        onChange={(v) => setForm((prev) => ({ ...prev, retention_clock_mode: v }))}
                        options={[
                          { value: 'last_used_at', label: '按最近使用时间续期 (last_used_at)' },
                          { value: 'created_at', label: '按首次入库时间固定 (created_at)' },
                        ]}
                      />
                    </div>

                    <div className="flex flex-wrap gap-4">
                      {toggleRow(
                        ids.unsynced,
                        '保护未同步至任何集群仓库的镜像',
                        '防止尚未推送到 Harbor/Zot 的冷门包被自动淘汰',
                        form.protect_unsynced_images,
                        (v) => setForm((prev) => ({ ...prev, protect_unsynced_images: v })),
                      )}
                      {toggleRow(
                        ids.tool,
                        '永久保护前置工具镜像 (tool_image)',
                        '对 Flyway/迁移工具镜像豁免存储 GC 淘汰',
                        form.protect_tool_images,
                        (v) => setForm((prev) => ({ ...prev, protect_tool_images: v })),
                      )}
                    </div>

                    <div className="flex flex-wrap items-end gap-3">
                      <div className="flex-[1_1_280px]">
                        <span id={ids.rawMode} className={labelClass}>原始离线包清理模式 (raw_bundle_cleanup_mode)</span>
                        <SegmentedControl<'after_parse' | 'ttl_hours'>
                          size="sm"
                          disabled={!canWrite || undefined}
                          value={form.raw_bundle_cleanup_mode}
                          onChange={(v) => setForm((prev) => ({ ...prev, raw_bundle_cleanup_mode: v }))}
                          options={[
                            { value: 'after_parse', label: '解析完成后清理' },
                            { value: 'ttl_hours', label: '按 TTL 保留' },
                          ]}
                        />
                      </div>
                      <div className="flex-[0_1_180px]">
                        <label htmlFor={ids.rawHours} className={labelClass}>原始包保留时长 (小时)</label>
                        <NumberInput
                          id={ids.rawHours}
                          min={0}
                          max={8760}
                          disabled={form.raw_bundle_cleanup_mode === 'after_parse' || undefined}
                          value={form.raw_bundle_retention_hours}
                          onChange={(v) => setForm((prev) => ({ ...prev, raw_bundle_retention_hours: typeof v === 'number' ? v : 0 }))}
                          suffix="h"
                        />
                      </div>
                    </div>

                    <div className="flex flex-wrap gap-3">
                      <div className="flex-[1_1_200px]">
                        <label htmlFor={ids.gc} className={labelClass}>后台定时 GC 周期 (1~720 小时)</label>
                        <NumberInput
                          id={ids.gc}
                          min={1}
                          max={720}
                          value={form.gc_interval_hours}
                          onChange={(v) => setForm((prev) => ({ ...prev, gc_interval_hours: typeof v === 'number' ? v : 6 }))}
                          suffix="小时"
                        />
                      </div>
                      <div className="flex-[1_1_200px]">
                        <label htmlFor={ids.quota} className={labelClass}>存储水位告警阈值 (0 为关闭)</label>
                        <NumberInput
                          id={ids.quota}
                          min={0}
                          max={102400}
                          value={form.quota_warn_gib}
                          onChange={(v) => setForm((prev) => ({ ...prev, quota_warn_gib: typeof v === 'number' ? v : 0 }))}
                          suffix="GiB"
                        />
                      </div>
                    </div>
                  </div>
                </ReadonlyDisabled>
              </div>

              {/* Section 3: Dry-Run Preview & Manual GC */}
              <div
                className="flex flex-col gap-2.5 pt-3"
                style={{ borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)' }}
              >
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex flex-wrap items-center gap-2.5">
                    <span className={sectionTitleClass}>存储垃圾回收预检与清理</span>
                    {/* 后端对 cleanup（含 dry_run）一律要 market.write，没有该权限的账号看不到预检入口与它的参数勾选 */}
                    <WriteOnly perm="market.write" scopeLevel="platform">
                      <label className="inline-flex items-center gap-2 text-footnote text-[var(--cds-text-secondary)]">
                        <Checkbox checked={includeUnsynced} onCheckedChange={setIncludeUnsynced} />
                        包含未同步集群的过期归档
                      </label>
                    </WriteOnly>
                  </div>
                  <div className="flex items-center gap-2">
                    <WriteOnly perm="market.write" scopeLevel="platform">
                      <CdsButton size="xs" variant="tinted" icon={<Eye size={14} aria-hidden="true" />} loading={dryRunning} onClick={() => void handleDryRun()}>
                        Dry-Run 预检
                      </CdsButton>
                      <CdsButton size="xs" variant="danger" icon={<Brush size={14} aria-hidden="true" />} loading={cleaning} onClick={() => setConfirmCleanupOpen(true)}>
                        立即执行清理
                      </CdsButton>
                    </WriteOnly>
                  </div>
                </div>

                <div className="cds-grid-collapse" data-open={previewOpen ? 'true' : 'false'}>
                  <div className="cds-grid-collapse-inner">
                    {gcResult && (
                      <div className="flex flex-col gap-2.5 p-3" style={{ borderRadius: 'var(--radius-card)', background: 'var(--cds-surface-3)' }}>
                        <div className="flex flex-wrap items-center justify-between gap-2 tabular-nums">
                          <div className="flex items-center gap-2">
                            <Tag tone={tagColorToTone(gcResult.dry_run ? 'blue' : 'success')}>
                              {gcResult.dry_run ? 'Dry-Run 预检清单' : '本次清理结果'}
                            </Tag>
                            <Mono style={{ fontSize: 12 }}>
                              预计/实际释放 {formatBytes(gcResult.freed_bytes)} · 镜像归档 {gcResult.evicted_archives} · 原始包 {gcResult.cleaned_raw_bundles}
                            </Mono>
                          </div>
                          {(gcResult.skipped_locked || gcResult.skipped_unsynced) ? (
                            <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>
                              保护跳过: 进行中任务 {gcResult.skipped_locked ?? 0} / 未同步镜像 {gcResult.skipped_unsynced ?? 0}
                            </Mono>
                          ) : null}
                        </div>
                        {(gcResult.candidates?.length ?? 0) === 0 ? (
                          <Text type="secondary" size="footnote">
                            当前策略下无待回收对象（受 Pin 固定、进行中任务或保护开关约束）。
                          </Text>
                        ) : (
                          <DataTable<MarketStorageGCCandidate>
                            size="small"
                            tableLayout="fixed"
                            rowKey={(r) => r.object_key}
                            columns={candidateColumns}
                            data={gcResult.candidates ?? []}
                            pagination={false}
                            scroll={{ x: 105 + 200 + 95 + 180, y: 240 }}
                          />
                        )}
                      </div>
                    )}
                  </div>
                </div>
              </div>
            </div>
          </SheetBody>
          <SheetFooter className="justify-between">
            <Text type="secondary" size="footnote">
              {overview?.settings?.updated_at
                ? `策略更新于 ${formatDateTime(overview.settings.updated_at)}${overview.settings.updated_by ? ` (${overview.settings.updated_by})` : ''}`
                : '支持无状态多副本安全清理与 S3 归档去重统计'}
            </Text>
            <div className="flex gap-2">
              <CdsButton onClick={onClose}>关闭</CdsButton>
              <WriteOnly perm="market.write" scopeLevel="platform">
                <CdsButton variant="primary" icon={<Save size={14} aria-hidden="true" />} loading={saving} onClick={() => void handleSavePolicy()}>
                  保存策略
                </CdsButton>
              </WriteOnly>
            </div>
          </SheetFooter>
        </SheetContent>
      </Sheet>

      <ConfirmationDialog
        open={confirmCleanupOpen}
        onClose={() => setConfirmCleanupOpen(false)}
        onConfirm={() => void handleExecuteCleanup()}
        variant="danger"
        confirmLoading={cleaning}
        icon={<Trash2 size={16} aria-hidden="true" />}
        title="确认执行应用市场存储清理"
        confirmLabel="立即清理"
      >
        <div className="flex flex-col gap-2">
          <Alert
            tone="warning"
            showIcon
            title="将从 S3 对象存储删除满足淘汰条件的镜像 tar 归档、过期原始离线包与孤儿分片"
            description="已同步到集群 Harbor/Zot 仓库的镜像与 Chart 编排元数据均保留；被淘汰归档可通过集群间仓库接力或补传离线包恢复。"
          />
          {includeUnsynced && (
            <Alert
              tone="error"
              showIcon
              title="已勾选「包含未同步集群的过期归档」：尚未推送到任何集群仓库的过期镜像 tar 也将被删除。"
            />
          )}
          <div className="px-3 py-2" style={{ borderRadius: 6, background: 'var(--cds-surface-3)' }}>
            <Mono style={{ fontSize: 12 }}>
              当前策略：留存 {form.image_retention_days === 0 ? '永久' : `${form.image_retention_days} 天`} ·
              计时基准 {form.retention_clock_mode} ·
              预估可回收 {formatBytes(gcResult?.freed_bytes ?? reclaimableBytes)}
            </Mono>
          </div>
        </div>
      </ConfirmationDialog>
    </>
  )
}

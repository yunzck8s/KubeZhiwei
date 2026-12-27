import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import type { MarketAppSummary, MarketImageArtifact } from '../src/api/market.ts'
import {
  classifyMarketCatalogTab,
  filterDeployableMarketApps,
  filterSupportAssetApps,
  formatImageRetentionBadge,
  groupImageArtifactsByArchive,
  isStackAppSummary,
  sumDeduplicatedArchiveBytes,
} from '../src/lib/marketStorageModel.ts'

const __dirname = dirname(fileURLToPath(import.meta.url))
const WEB_ROOT = resolve(__dirname, '..')

function readWebFile(relPath: string): string {
  return readFileSync(resolve(WEB_ROOT, relPath), 'utf8')
}

test('groupImageArtifactsByArchive deduplicates multi-image tars like vm-stack-amd64.tar', () => {
  const tarSize = 1_288_490_188
  const images: MarketImageArtifact[] = [
    {
      id: 'img-1',
      image_name: 'victoriametrics/victoria-metrics',
      image_tag: 'v1.142.0',
      digest: 'sha256:aaa',
      arch: 'amd64',
      os: 'linux',
      tar_object_key: 'market/apps/vmks/images/vm-stack-amd64.tar',
      tar_size: tarSize,
      tar_status: 'stored',
      expires_at: '2026-12-10T00:00:00Z',
    },
    {
      id: 'img-2',
      image_name: 'victoriametrics/vmagent',
      image_tag: 'v1.142.0',
      digest: 'sha256:bbb',
      arch: 'amd64',
      os: 'linux',
      tar_object_key: 'market/apps/vmks/images/vm-stack-amd64.tar',
      tar_size: tarSize,
      tar_status: 'stored',
      expires_at: '2026-12-10T00:00:00Z',
    },
    {
      id: 'img-3',
      image_name: 'grafana/grafana',
      image_tag: '11.2.0',
      digest: 'sha256:ccc',
      arch: 'amd64',
      os: 'linux',
      tar_object_key: 'market/apps/vmks/images/vm-stack-amd64.tar',
      tar_size: tarSize,
      tar_status: 'pinned',
      expires_at: '2026-12-12T00:00:00Z',
    },
    {
      id: 'img-4',
      image_name: 'busybox',
      image_tag: '1.36',
      digest: 'sha256:ddd',
      arch: 'amd64',
      os: 'linux',
      tar_object_key: 'market/apps/vmks/images/busybox-amd64.tar',
      tar_size: 4_500_000,
      tar_status: 'evicted',
      tar_evicted_at: '2026-12-01T00:00:00Z',
    },
    {
      id: 'img-5',
      image_name: 'oci-only/helper',
      image_tag: '1.0.0',
      digest: 'sha256:eee',
      arch: 'amd64',
      os: 'linux',
      size: 12_000_000,
    },
  ]

  const groups = groupImageArtifactsByArchive(images)
  assert.equal(groups.length, 3)

  const vmGroup = groups[0]
  assert.equal(vmGroup.tar_object_key, 'market/apps/vmks/images/vm-stack-amd64.tar')
  assert.equal(vmGroup.archive_name, 'vm-stack-amd64.tar')
  assert.equal(vmGroup.tar_size, tarSize)
  assert.equal(vmGroup.images.length, 3)
  assert.equal(vmGroup.shared_count, 3)
  assert.equal(vmGroup.tar_status, 'pinned')
  assert.equal(vmGroup.expires_at, '2026-12-12T00:00:00Z')

  const evictedGroup = groups[1]
  assert.equal(evictedGroup.tar_status, 'evicted')
  assert.equal(evictedGroup.tar_size, 4_500_000)

  const ociGroup = groups[2]
  assert.equal(ociGroup.tar_object_key, '')
  assert.equal(ociGroup.tar_size, 12_000_000)
  assert.equal(ociGroup.archive_name, 'oci-only/helper:1.0.0')

  // Evicted group is excluded from active deduplicated storage total, and multi-image tar counted once
  assert.equal(sumDeduplicatedArchiveBytes(groups), tarSize + 12_000_000)
  assert.deepEqual(groupImageArtifactsByArchive([]), [])
})

test('formatImageRetentionBadge covers pinned, evicted, <24h warning, N days left, overdue, and permanent=0', () => {
  const nowMs = Date.parse('2026-12-03T12:00:00Z')

  const pinned = formatImageRetentionBadge({ tar_status: 'pinned', expires_at: '2026-12-04T00:00:00Z' }, 7, nowMs)
  assert.equal(pinned.dotKind, 'info')
  assert.equal(pinned.label, '永久固定')

  const evicted = formatImageRetentionBadge(
    { tar_status: 'evicted', tar_evicted_at: '2026-12-02T08:00:00Z' },
    7,
    nowMs,
  )
  assert.equal(evicted.dotKind, 'muted')
  assert.equal(evicted.label, '已淘汰')
  assert.match(evicted.tooltip, /2026-12-02T08:00:00Z/)

  const permanent = formatImageRetentionBadge({ tar_status: 'stored' }, 0, nowMs)
  assert.equal(permanent.dotKind, 'ready')
  assert.equal(permanent.label, '永久留存')

  const under24h = formatImageRetentionBadge(
    { tar_status: 'stored', expires_at: '2026-12-03T18:30:00Z' },
    7,
    nowMs,
  )
  assert.equal(under24h.dotKind, 'warning')
  assert.equal(under24h.label, '剩余 7 小时')

  const overdue = formatImageRetentionBadge(
    { tar_status: 'stored', expires_at: '2026-12-03T11:00:00Z' },
    7,
    nowMs,
  )
  assert.equal(overdue.dotKind, 'warning')
  assert.equal(overdue.label, '即将清理')

  const fiveDaysLeft = formatImageRetentionBadge(
    { tar_status: 'stored', expires_at: '2026-12-08T12:00:00Z' },
    7,
    nowMs,
  )
  assert.equal(fiveDaysLeft.dotKind, 'ready')
  assert.equal(fiveDaysLeft.label, '剩余 5 天')

  // Falls back to last_used_at + retentionDays when expires_at is omitted
  const fromLastUsed = formatImageRetentionBadge(
    { tar_status: 'stored', last_used_at: '2026-11-29T12:00:00Z' },
    7,
    nowMs,
  )
  assert.equal(fromLastUsed.dotKind, 'ready')
  assert.equal(fromLastUsed.label, '剩余 3 天')
})

test('classifyMarketCatalogTab, isStackAppSummary, and catalog filters partition deployable vs support assets', () => {
  const apps: MarketAppSummary[] = [
    {
      id: 'vmks-stack',
      display_name: 'VictoriaMetrics 可观测套件',
      category: 'observability',
      app_type: 'stack',
      runtime_type: 'k8s',
      package_kind: 'stack',
      description: 'full stack',
    },
    {
      id: 'nginx-proxy',
      display_name: 'Nginx 网关',
      category: 'gateway',
      app_type: 'bundle',
      runtime_type: 'k8s',
      description: 'gateway proxy',
    },
    {
      id: 'mysql-bin',
      display_name: 'MySQL 主库二进制',
      category: 'middleware',
      app_type: 'binary',
      runtime_type: 'binary',
      description: 'host systemd mysql',
    },
    {
      id: 'flyway-tool',
      display_name: 'Flyway 数据库迁移工具',
      category: 'infra',
      app_type: 'tool_image',
      runtime_type: 'tool_image',
      description: 'sql migration tool',
    },
    {
      id: 'busybox-img',
      display_name: 'BusyBox 诊断镜像',
      category: 'infra',
      app_type: 'image',
      runtime_type: 'k8s',
      description: 'utility image',
    },
  ]

  assert.equal(classifyMarketCatalogTab(apps[0]), 'deployable')
  assert.equal(classifyMarketCatalogTab(apps[1]), 'deployable')
  assert.equal(classifyMarketCatalogTab(apps[2]), 'deployable')
  assert.equal(classifyMarketCatalogTab(apps[3]), 'support_asset')
  assert.equal(classifyMarketCatalogTab(apps[4]), 'support_asset')

  assert.equal(isStackAppSummary(apps[0]), true)
  assert.equal(isStackAppSummary({ package_kind: 'stack' }), true)
  assert.equal(isStackAppSummary(apps[1]), false)

  assert.deepEqual(
    filterDeployableMarketApps(apps).map((a) => a.id),
    ['vmks-stack', 'nginx-proxy', 'mysql-bin'],
  )
  assert.deepEqual(
    filterDeployableMarketApps(apps, { runtimeType: 'stack' }).map((a) => a.id),
    ['vmks-stack'],
  )
  assert.deepEqual(
    filterDeployableMarketApps(apps, { runtimeType: 'binary' }).map((a) => a.id),
    ['mysql-bin'],
  )
  assert.deepEqual(
    filterDeployableMarketApps(apps, { category: 'gateway', keyword: 'nginx' }).map((a) => a.id),
    ['nginx-proxy'],
  )

  assert.deepEqual(
    filterSupportAssetApps(apps).map((a) => a.id),
    ['flyway-tool', 'busybox-img'],
  )
  assert.deepEqual(
    filterSupportAssetApps(apps, { keyword: 'flyway' }).map((a) => a.id),
    ['flyway-tool'],
  )
})

test('Wave 1 API client and file-line contracts (market.ts <= 1000 lines, marketStorage, marketStack)', () => {
  const marketTs = readWebFile('src/api/market.ts')
  const lineCount = marketTs.replace(/\r\n/g, '\n').trimEnd().split('\n').length
  assert.ok(lineCount <= 1000, `web/src/api/market.ts must stay <= 1000 lines, got ${lineCount}`)

  const storageApi = readWebFile('src/api/marketStorage.ts')
  assert.match(storageApi, /\/api\/market\/settings\/storage/)
  assert.match(storageApi, /\/api\/market\/settings\/storage\/cleanup/)
  assert.match(storageApi, /\/api\/market\/images\/.*\/pin/)
  assert.match(storageApi, /\/api\/market\/apps\/.*\/charts\//)

  const stackApi = readWebFile('src/api/marketStack.ts')
  assert.match(stackApi, /MarketStackConflictMatch/)
  assert.match(stackApi, /allow_guided_cleanup/)
  assert.match(stackApi, /cleanupMarketStackConflicts/)
  assert.match(stackApi, /\/api\/market\/stacks\/conflicts\/cleanup/)
})

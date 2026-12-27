import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  CHUNK_THRESHOLD_BYTES,
  DEFAULT_CHUNK_MAX_ATTEMPTS,
  DEFAULT_CHUNK_SIZE,
  canKeepExistingRegistryPassword,
  classifyMarketUpdate,
  classifyPackageFileKind,
  compareSemVer,
  computeChunkRetryDelayMs,
  findMatchedMarketRelease,
  formatDiffSummary,
  getPackageFormatLabel,
  isRetryableChunkUploadStatus,
  isStackApp,
  matchHelmReleaseToMarket,
  parseDeployDefaultsHint,
  pickImageSyncRecord,
  planUploadChunks,
  retryChunkPartUpload,
  shouldAbortUploadSessionStatus,
  shouldCleanupChunkUploadOnError,
  shouldUseChunkedUpload,
  validateRegistryResolveIP,
} from '../src/lib/marketModel.ts'

const __dirname = dirname(fileURLToPath(import.meta.url))
const WEB_ROOT = resolve(__dirname, '..')

function readWebFile(relPath: string): string {
  return readFileSync(resolve(WEB_ROOT, relPath), 'utf8')
}

test('shouldUseChunkedUpload switches above 50MB only for single archive uploads', () => {
  assert.equal(shouldUseChunkedUpload(CHUNK_THRESHOLD_BYTES, true), false)
  assert.equal(shouldUseChunkedUpload(CHUNK_THRESHOLD_BYTES + 1, true), true)
  assert.equal(shouldUseChunkedUpload(CHUNK_THRESHOLD_BYTES + 1024, false), false)
})

test('planUploadChunks splits total bytes into exact 16MB slices', () => {
  assert.deepEqual(planUploadChunks(0), [])
  const total = DEFAULT_CHUNK_SIZE * 2 + 12345
  const plan = planUploadChunks(total)
  assert.equal(plan.length, 3)
  assert.deepEqual(plan[0], { partNum: 1, start: 0, end: DEFAULT_CHUNK_SIZE, size: DEFAULT_CHUNK_SIZE })
  assert.deepEqual(plan[1], {
    partNum: 2,
    start: DEFAULT_CHUNK_SIZE,
    end: DEFAULT_CHUNK_SIZE * 2,
    size: DEFAULT_CHUNK_SIZE,
  })
  assert.deepEqual(plan[2], {
    partNum: 3,
    start: DEFAULT_CHUNK_SIZE * 2,
    end: total,
    size: 12345,
  })
})

test('classifyPackageFileKind identifies offline bundles (.tar.gz/.tar.xz/.txz), charts, and image tars', () => {
  assert.equal(classifyPackageFileKind('nginx-proxy-1.31.9-otel-lua.tar.gz'), 'bundle_tar_gz')
  assert.equal(classifyPackageFileKind('vmks-1.0.0.tar.xz'), 'bundle_tar_gz')
  assert.equal(classifyPackageFileKind('vmks-1.0.0.txz'), 'bundle_tar_gz')
  assert.equal(classifyPackageFileKind('nginx-proxy-1.0.0.tgz'), 'chart_tgz')
  assert.equal(classifyPackageFileKind('openresty-1.25.tar'), 'image_tar')
  assert.equal(classifyPackageFileKind('notes.txt'), 'unknown')
  assert.equal(getPackageFormatLabel('stack'), 'Stack 多组件套装')
  assert.equal(isStackApp({ app_type: 'stack', runtime_type: 'k8s' }), true)
  assert.equal(isStackApp({ app_type: 'bundle', runtime_type: 'k8s' }, [{ package_kind: 'stack' }]), true)
  assert.equal(isStackApp({ app_type: 'helm', runtime_type: 'k8s' }, [{ package_kind: 'helm' }]), false)
})

test('compareSemVer and classifyMarketUpdate distinguish chart updates vs image updates', () => {
  assert.equal(compareSemVer('1.2.0', '1.1.9'), 1)
  assert.equal(compareSemVer('v1.2.0', '1.2.0'), 0)
  assert.equal(compareSemVer('1.2.0-rc.1', '1.2.0'), -1)

  assert.equal(classifyMarketUpdate({ managed: false }).kind, 'unmanaged')
  assert.equal(
    classifyMarketUpdate({
      managed: true,
      currentChartVersion: '1.0.0',
      latestChartVersion: '1.1.0',
      currentAppVersion: '1.31.9',
      latestAppVersion: '1.31.10',
    }).kind,
    'chart_update',
  )
  assert.equal(
    classifyMarketUpdate({
      managed: true,
      currentChartVersion: '1.0.0',
      latestChartVersion: '1.0.0',
      currentAppVersion: '1.31.9',
      latestAppVersion: '1.31.10',
    }).kind,
    'image_update',
  )
  assert.equal(
    classifyMarketUpdate({
      managed: true,
      currentChartVersion: '1.0.0',
      latestChartVersion: '1.0.0',
      currentAppVersion: '1.31.9',
      latestAppVersion: '1.31.9',
    }).kind,
    'up_to_date',
  )
})

test('parseDeployDefaultsHint extracts nginx-proxy deploymentNames defaults', () => {
  const parsed = parseDeployDefaultsHint({
    deploymentNames: [{ namespace: 'middle', deploymentName: 'nginx-proxy' }],
  })
  assert.equal(parsed.namespace, 'middle')
  assert.equal(parsed.releaseName, 'nginx-proxy')
  assert.equal(parsed.targets.length, 1)
})

test('formatDiffSummary ignores unified diff headers and counts +/- lines', () => {
  const diff = [
    '--- a/values.yaml',
    '+++ b/values.yaml',
    '@@ -1,3 +1,3 @@',
    ' replicaCount: 1',
    '-  tag: "1.31.8"',
    '+  tag: "1.31.9"',
  ].join('\n')
  const stats = formatDiffSummary(diff)
  assert.deepEqual(stats, {
    additions: 1,
    deletions: 1,
    hasChanges: true,
    summaryText: '+1 / -1 行',
  })
})

test('matchHelmReleaseToMarket matches managed releases and suggests adopt app_id', () => {
  const managedMatch = matchHelmReleaseToMarket(
    { name: 'nginx-proxy', namespace: 'middle', chart: 'nginx-proxy', chartVersion: '1.0.0', appVersion: '1.31.8' },
    [
      {
        cluster: 'c1',
        namespace: 'middle',
        release_name: 'nginx-proxy',
        app_id: 'nginx-proxy',
        chart_version: '1.0.0',
        app_version: '1.31.8',
        latest_chart_version: '1.0.0',
        latest_app_version: '1.31.9',
        revision: 3,
        status: 'deployed',
      },
    ],
    [],
  )
  assert.equal(managedMatch.badge.kind, 'image_update')
  assert.equal(managedMatch.suggestedAppId, 'nginx-proxy')

  const adoptMatch = matchHelmReleaseToMarket(
    { name: 'my-nginx', namespace: 'middle', chart: 'nginx-proxy', chartVersion: '1.0.0' },
    [],
    [
      {
        cluster: 'c1',
        namespace: 'middle',
        release_name: 'my-nginx',
        chart: 'nginx-proxy',
        chart_version: '1.0.0',
        revision: 1,
        status: 'deployed',
        suggested_app_id: 'nginx-proxy',
      },
    ],
  )
  assert.equal(adoptMatch.badge.kind, 'unmanaged')
  assert.equal(adoptMatch.suggestedAppId, 'nginx-proxy')
})

test('matchHelmReleaseToMarket and findMatchedMarketRelease isolate clusters with identical namespace/release', () => {
  const releases = [
    {
      cluster: 'cluster-a',
      namespace: 'middle',
      release_name: 'nginx-proxy',
      app_id: 'nginx-proxy',
      chart_version: '1.0.0',
      revision: 2,
      status: 'deployed',
    },
    {
      cluster: 'cluster-b',
      namespace: 'middle',
      release_name: 'nginx-proxy',
      app_id: 'nginx-proxy',
      chart_version: '2.0.0',
      revision: 5,
      status: 'deployed',
    },
  ]

  const matchB = matchHelmReleaseToMarket(
    { name: 'nginx-proxy', namespace: 'middle', cluster: 'cluster-b', chart: 'nginx-proxy' },
    releases,
    [],
  )
  assert.equal(matchB.managed?.cluster, 'cluster-b')
  assert.equal(matchB.managed?.revision, 5)

  const matchC = matchHelmReleaseToMarket(
    { name: 'nginx-proxy', namespace: 'middle', cluster: 'cluster-c', chart: 'nginx-proxy' },
    releases,
    [],
  )
  assert.equal(matchC.managed, undefined)

  const deepMatched = findMatchedMarketRelease(releases, {
    cluster: 'cluster-b',
    namespace: 'middle',
    releaseName: 'nginx-proxy',
  })
  assert.equal(deepMatched?.cluster, 'cluster-b')
  assert.equal(deepMatched?.chart_version, '2.0.0')

  const missingCluster = findMatchedMarketRelease(releases, {
    cluster: 'cluster-c',
    namespace: 'middle',
    releaseName: 'nginx-proxy',
  })
  assert.equal(missingCluster, null)
})

test('pickImageSyncRecord does not spoof sync status from another cluster or artifact', () => {
  const artifact = {
    id: 'img-v2',
    sync_records: [
      {
        artifact_id: 'img-v1',
        cluster: 'c1',
        target_image: 'harbor/nginx:v1',
        status: 'synced',
      },
      {
        artifact_id: 'img-v2',
        cluster: 'prod',
        target_image: 'harbor/nginx:v2',
        status: 'synced',
      },
    ],
  }

  assert.equal(pickImageSyncRecord(artifact, 'c1'), null)
  assert.equal(pickImageSyncRecord(artifact, 'prod')?.target_image, 'harbor/nginx:v2')
  assert.equal(pickImageSyncRecord(artifact, '')?.cluster, 'prod')
})

test('canKeepExistingRegistryPassword and validateRegistryResolveIP enforce C1/M8 rules', () => {
  const baseline = {
    has_password: true,
    push_endpoint: 'harbor.internal',
    pull_registry: 'harbor.internal',
    resolve_ip: '192.168.1.10',
    username: 'admin',
  }

  assert.equal(canKeepExistingRegistryPassword(baseline, { ...baseline }), true)
  assert.equal(
    canKeepExistingRegistryPassword(baseline, { ...baseline, push_endpoint: 'evil.example.com' }),
    false,
  )
  assert.equal(
    canKeepExistingRegistryPassword(baseline, { ...baseline, pull_registry: 'other.internal' }),
    false,
  )
  assert.equal(
    canKeepExistingRegistryPassword(baseline, { ...baseline, resolve_ip: '10.0.0.5' }),
    false,
  )
  assert.equal(
    canKeepExistingRegistryPassword(baseline, { ...baseline, username: 'ops' }),
    false,
  )
  assert.equal(
    canKeepExistingRegistryPassword({ ...baseline, has_password: false }, { ...baseline }),
    false,
  )

  assert.equal(validateRegistryResolveIP(''), null)
  assert.equal(validateRegistryResolveIP('192.168.1.101'), null)
  assert.ok(validateRegistryResolveIP('127.0.0.1'))
  assert.ok(validateRegistryResolveIP('169.254.169.254'))
  assert.ok(validateRegistryResolveIP('not-an-ip'))
})

test('App Market Wave 1 contract checks (C5, C6, H9, H10, M7-M11, LF)', () => {
  const marketTsx = readWebFile('src/views/Market.tsx')
  assert.match(marketTsx, /canMarketRead/, 'Market.tsx must gate APIs with canMarketRead')
  assert.match(marketTsx, /canHelmRead/, 'Market.tsx must gate releases API with canHelmRead')
  assert.match(marketTsx, /useCallback/, 'Market.tsx must stabilize wizard callbacks with useCallback')
  assert.match(marketTsx, /findMatchedMarketRelease/, 'Market.tsx must match release with cluster+ns+name')

  const wizardTsx = readWebFile('src/views/market/MarketDeployWizard.tsx')
  assert.match(wizardTsx, /onFinishedRef/, 'MarketDeployWizard must stabilize onFinished via ref')
  assert.match(wizardTsx, /completedTaskIdRef/, 'MarketDeployWizard must fire onFinished at most once per task')
  assert.match(wizardTsx, /useVisibilityPoll/, 'MarketDeployWizard must use useVisibilityPoll instead of raw setTimeout loop')
  assert.match(wizardTsx, /detailLoading/, 'MarketDeployWizard must guard against loading detail race')
  assert.match(wizardTsx, /initialRelease\?\.cluster/, 'MarketDeployWizard must respect initialRelease.cluster')

  const detailTsx = readWebFile('src/views/market/MarketAppDetail.tsx')
  assert.match(detailTsx, /pickImageSyncRecord/, 'MarketAppDetail must use pickImageSyncRecord instead of sync_records?.[0]')
  assert.match(detailTsx, /showClusterCol/, 'MarketAppDetail must toggle cluster column by overview mode')

  const catalogTsx = readWebFile('src/views/market/MarketCatalogView.tsx')
  // 迁移到 DataTable 后骨架行 id 由 DataTable 内部生成（__sk_<i>），页面只需传 isInitialLoading，不再自己拼 buildTableSkeleton
  assert.match(catalogTsx, /isInitialLoading=\{isInitialAppsLoading\}/, 'MarketCatalogView must pass isInitialLoading to DataTable for the header-resident skeleton')
  assert.doesNotMatch(catalogTsx, /buildTableSkeleton/, 'MarketCatalogView must not use the antd-only buildTableSkeleton')

  const uploadTsx = readWebFile('src/views/market/MarketUploadModal.tsx')
  assert.match(uploadTsx, /resultWasDryRun/, 'MarketUploadModal must track resultWasDryRun separately from dryRun switch')
  assert.match(uploadTsx, /uploadingRef/, 'MarketUploadModal must guard against double-submit')

  const helmTsx = readWebFile('src/views/Helm.tsx')
  assert.equal(helmTsx.includes('\r\n'), false, 'Helm.tsx must use LF line endings without CRLF')
  assert.match(helmTsx, /enabled:\s*canMarketRead/, 'Helm.tsx must gate getMarketApps with canMarketRead')
  assert.doesNotMatch(helmTsx, /<WriteOnly>/, 'Helm.tsx must not render unscoped <WriteOnly>')
})

test('chunk upload retry policy retries 408/409/429/503 up to 5 attempts with exponential backoff + jitter', async () => {
  assert.equal(DEFAULT_CHUNK_MAX_ATTEMPTS, 5)
  for (const st of [408, 409, 429, 503, 500, 502, undefined]) {
    assert.equal(isRetryableChunkUploadStatus(st), true, `status ${String(st)} should be retryable`)
  }
  for (const st of [400, 401, 403, 404, 410, 413, 422]) {
    assert.equal(isRetryableChunkUploadStatus(st), false, `status ${st} should not be retryable`)
  }

  // Deterministic exponential backoff + jitter bounds
  assert.equal(computeChunkRetryDelayMs(1, () => 0), 400)
  assert.equal(computeChunkRetryDelayMs(2, () => 0), 800)
  assert.equal(computeChunkRetryDelayMs(3, () => 0), 1600)
  assert.equal(computeChunkRetryDelayMs(4, () => 0.5), 3200 + 125)

  // Succeeds on attempt 5 after transient 409, 429, 503, 408
  const statuses = [409, 429, 503, 408]
  const sleeps: number[] = []
  let calls = 0
  await retryChunkPartUpload({
    maxAttempts: 5,
    computeDelayMs: (attempt) => computeChunkRetryDelayMs(attempt, () => 0),
    sleep: async (ms) => {
      sleeps.push(ms)
    },
    uploadAttempt: async (attempt) => {
      calls = attempt
      if (attempt <= statuses.length) {
        const err = new Error(`HTTP ${statuses[attempt - 1]}`) as Error & { status: number }
        err.status = statuses[attempt - 1]
        throw err
      }
    },
  })
  assert.equal(calls, 5)
  assert.deepEqual(sleeps, [400, 800, 1600, 3200])

  // Permanent 422 aborts immediately without burning retries
  let permanentCalls = 0
  await assert.rejects(
    () =>
      retryChunkPartUpload({
        maxAttempts: 5,
        sleep: async () => {
          throw new Error('must not sleep on permanent 4xx')
        },
        uploadAttempt: async () => {
          permanentCalls += 1
          const err = new Error('invalid part') as Error & { status: number }
          err.status = 422
          throw err
        },
      }),
    /invalid part/,
  )
  assert.equal(permanentCalls, 1)

  // AbortError aborts immediately without retrying
  let abortCalls = 0
  await assert.rejects(
    () =>
      retryChunkPartUpload({
        maxAttempts: 5,
        sleep: async () => {
          throw new Error('must not sleep on AbortError')
        },
        uploadAttempt: async () => {
          abortCalls += 1
          throw new DOMException('上传已取消', 'AbortError')
        },
      }),
    (err: unknown) => err instanceof DOMException && err.name === 'AbortError',
  )
  assert.equal(abortCalls, 1)
})

test('chunk upload outer cleanup preserves resume state on 409/429/503 and aborts only on AbortError or permanent 4xx', () => {
  for (const st of [409, 429, 503, 408, 500, 401, 403]) {
    assert.equal(shouldAbortUploadSessionStatus(st), false, `status ${st} must preserve resume session`)
    assert.equal(shouldCleanupChunkUploadOnError(Object.assign(new Error('transient'), { status: st })), false)
  }
  for (const st of [400, 404, 410, 413, 422]) {
    assert.equal(shouldAbortUploadSessionStatus(st), true, `status ${st} must clean up resume session`)
    assert.equal(shouldCleanupChunkUploadOnError(Object.assign(new Error('permanent'), { status: st })), true)
  }
  assert.equal(shouldCleanupChunkUploadOnError(new DOMException('上传已取消', 'AbortError')), true)
  assert.equal(shouldCleanupChunkUploadOnError(new Error('network reset')), false)

  const marketApiTs = readWebFile('src/api/market.ts')
  assert.match(marketApiTs, /retryChunkPartUpload/, 'market.ts must delegate part retry to retryChunkPartUpload')
  assert.match(marketApiTs, /shouldCleanupChunkUploadOnError/, 'market.ts must gate abort/clearResume via shouldCleanupChunkUploadOnError')
})

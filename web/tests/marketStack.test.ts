import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import * as yaml from 'js-yaml'
import ts from 'typescript'
import {
  REDACTED_SECRET_PLACEHOLDER,
  buildInitialStackParams,
  clearUploadResumeRecord,
  evalStackConditionExpr,
  executeConcurrentQueue,
  extractUploadedPartNumbers,
  getConditionalValuesNotes,
  getMarketUploadResumeKey,
  getParseStageLabel,
  isParamVisible,
  isStackApp,
  isTerminalStackStatus,
  matchResumableUploadSession,
  normalizeStackInstanceView,
  pollMarketBundleUntilReady,
  readUploadResumeRecord,
  summarizeStackStepProgress,
  writeUploadResumeRecord,
} from '../src/lib/marketStackModel.ts'
import type { StorageLike } from '../src/lib/marketStackModel.ts'
import type { MarketStackSpec } from '../src/api/marketStack.ts'
import type { MarketUploadResult } from '../src/api/market.ts'

const __dirname = dirname(fileURLToPath(import.meta.url))
const WEB_ROOT = resolve(__dirname, '..')

function readWebFile(relPath: string): string {
  return readFileSync(resolve(WEB_ROOT, relPath), 'utf8')
}

function createMemoryStorage(): StorageLike {
  const map = new Map<string, string>()
  return {
    getItem: (k) => map.get(k) ?? null,
    setItem: (k, v) => {
      map.set(k, v)
    },
    removeItem: (k) => {
      map.delete(k)
    },
  }
}

const SAMPLE_VMKS_SPEC: MarketStackSpec = {
  schema_version: '2.0',
  kind: 'stack',
  runtime_type: 'k8s',
  metadata: {
    app_slug: 'vmks-stack',
    display_name: 'VictoriaMetrics 可观测套件',
    version: '1.0.0',
    app_version: 'v1.142.0',
    category: 'observability',
    description: 'observability stack',
    default_namespace: 'vmks',
  },
  parameters: [
    { name: 'webhook_host_ip', label: 'Webhook IP', type: 'string', required: true, default: '${cluster.master_ip}' },
    { name: 'storage_class', label: 'StorageClass', type: 'storage_class', default: '${cluster.default_storage_class}' },
    { name: 'enable_otel_java', label: 'OTel Java', type: 'boolean', default: false },
    { name: 'otel_target_namespace', label: 'OTel NS', type: 'string', default: 'default', when: '${params.enable_otel_java}' },
    { name: 'admin_password', label: 'Admin Password', type: 'secret', required: true },
  ],
  steps: [
    {
      id: 'vmks',
      type: 'helm',
      release_name: 'vmks',
      chart_path: 'victoria-metrics-k8s-stack',
      conditional_values: [
        { when: '${cluster.node_count} <= 1', set: { 'vmcluster.strictAntiAffinity': false } },
        { when: '${cluster.node_count} > 1', set: { 'vmcluster.strictAntiAffinity': true } },
      ],
    },
    {
      id: 'otel-java',
      type: 'kustomize',
      depends_on: ['vmks'],
      enabled_when: '${params.enable_otel_java}',
      path: 'kustomize/otel-java',
    },
  ],
}

test('isParamVisible and evalStackConditionExpr safely evaluate parameter and cluster expressions', () => {
  assert.equal(isParamVisible({ when: undefined }, {}), true)
  assert.equal(isParamVisible({ when: '${params.enable_otel_java}' }, { enable_otel_java: false }), false)
  assert.equal(isParamVisible({ when: '${params.enable_otel_java}' }, { enable_otel_java: true }), true)
  assert.equal(isParamVisible({ when: '!${params.enable_otel_java}' }, { enable_otel_java: false }), true)
  assert.equal(
    evalStackConditionExpr("${params.enable_otel_java} && ${params.mode} == 'ha'", {
      enable_otel_java: true,
      mode: 'ha',
    }),
    true,
  )
  assert.equal(
    evalStackConditionExpr('${cluster.node_count} <= 1', {}, { node_count: 1 }),
    true,
  )
  assert.equal(
    evalStackConditionExpr('${cluster.node_count} > 1', {}, { node_count: 1 }),
    false,
  )
})

test('buildInitialStackParams prefills cluster hints and redacts secret placeholder on upgrade', () => {
  const hints = {
    cluster: 'c1',
    storage_classes: ['openebs-hostpath', 'nfs-sc'],
    default_storage_class: 'openebs-hostpath',
    node_label_keys: [],
    node_count: 1,
    master_ip: '10.10.20.11',
    detected_nacos_servers: [],
    tool_images: [],
    pull_registry: 'harbor.c1.local',
  }

  const initial = buildInitialStackParams(SAMPLE_VMKS_SPEC, hints)
  assert.equal(initial.webhook_host_ip, '10.10.20.11')
  assert.equal(initial.storage_class, 'openebs-hostpath')
  assert.equal(initial.enable_otel_java, false)
  assert.equal(initial.otel_target_namespace, 'default')
  assert.equal(initial.admin_password, '')

  const upgraded = buildInitialStackParams(SAMPLE_VMKS_SPEC, hints, {
    webhook_host_ip: '10.10.20.99',
    admin_password: REDACTED_SECRET_PLACEHOLDER,
  })
  assert.equal(upgraded.webhook_host_ip, '10.10.20.99')
  assert.equal(upgraded.admin_password, '')

  const notesSingle = getConditionalValuesNotes(SAMPLE_VMKS_SPEC, hints, initial)
  assert.equal(notesSingle.length, 1)
  assert.match(notesSingle[0], /strictAntiAffinity=false/)

  const notesMulti = getConditionalValuesNotes(SAMPLE_VMKS_SPEC, { ...hints, node_count: 3 }, initial)
  assert.equal(notesMulti.length, 1)
  assert.match(notesMulti[0], /strictAntiAffinity=true/)
})

test('upload resume storage helpers and part extraction work across retries', () => {
  const storage = createMemoryStorage()
  assert.equal(getMarketUploadResumeKey('vmks.tar.xz', 1024), 'kubea_market_upload:vmks.tar.xz:1024')

  writeUploadResumeRecord(storage, 'vmks.tar.xz', 1024, {
    upload_id: 'up_123',
    part_size: 16777216,
    total_parts: 10,
    expires_at: new Date(Date.now() + 60_000).toISOString(),
  })
  const loaded = readUploadResumeRecord(storage, 'vmks.tar.xz', 1024)
  assert.equal(loaded?.upload_id, 'up_123')
  assert.equal(loaded?.total_parts, 10)

  clearUploadResumeRecord(storage, 'vmks.tar.xz', 1024)
  assert.equal(readUploadResumeRecord(storage, 'vmks.tar.xz', 1024), null)

  writeUploadResumeRecord(storage, 'expired.tar.gz', 2048, {
    upload_id: 'up_exp',
    part_size: 1024,
    total_parts: 2,
    expires_at: new Date(Date.now() - 1000).toISOString(),
  })
  assert.equal(readUploadResumeRecord(storage, 'expired.tar.gz', 2048), null)

  const parts = extractUploadedPartNumbers([{ part_number: 1 }, { part_num: 3 }, 5])
  assert.deepEqual(Array.from(parts).toSorted((a, b) => a - b), [1, 3, 5])

  // Aligns with backend GET /api/market/packages/uploads/:uploadId (upload_id, file_size, part_size)
  const backendResumed = matchResumableUploadSession(
    {
      upload_id: 'mup_backend_1',
      file_name: 'vmks.tar.xz',
      file_size: 33554432,
      part_size: 16777216,
      total_parts: 2,
      uploaded_parts: [{ part_number: 1 }],
      status: 'active',
    },
    'vmks.tar.xz',
    33554432,
    16777216,
  )
  assert.equal(backendResumed?.uploadId, 'mup_backend_1')
  assert.equal(backendResumed?.partSize, 16777216)
  assert.deepEqual(Array.from(backendResumed?.uploadedParts ?? []), [1])

  // Supports legacy fallback (id, total_size, chunk_size) and rejects non-active/mismatched sessions
  const fallbackResumed = matchResumableUploadSession(
    {
      id: 'mup_legacy_1',
      file_name: 'vmks.tar.xz',
      total_size: 33554432,
      chunk_size: 16777216,
      total_parts: 2,
      uploaded_parts: [{ part_num: 2 }],
      status: 'active',
    },
    'vmks.tar.xz',
    33554432,
    16777216,
  )
  assert.equal(fallbackResumed?.uploadId, 'mup_legacy_1')
  assert.deepEqual(Array.from(fallbackResumed?.uploadedParts ?? []), [2])

  assert.equal(
    matchResumableUploadSession(
      { upload_id: 'mup_1', file_name: 'vmks.tar.xz', file_size: 100, total_parts: 1, status: 'completed' },
      'vmks.tar.xz',
      100,
      16777216,
    ),
    null,
  )
  assert.equal(
    matchResumableUploadSession(
      { upload_id: 'mup_1', file_name: 'other.tar.xz', file_size: 100, total_parts: 1, status: 'active' },
      'vmks.tar.xz',
      100,
      16777216,
    ),
    null,
  )
})

test('executeConcurrentQueue caps concurrency at 3 workers', async () => {
  let active = 0
  let maxActive = 0
  const done: number[] = []
  await executeConcurrentQueue([1, 2, 3, 4, 5, 6, 7], 3, async (n) => {
    active += 1
    maxActive = Math.max(maxActive, active)
    await new Promise((r) => setTimeout(r, 5))
    done.push(n)
    active -= 1
  })
  assert.ok(maxActive <= 3 && maxActive >= 1)
  assert.deepEqual(done.toSorted((a, b) => a - b), [1, 2, 3, 4, 5, 6, 7])
})

test('pollMarketBundleUntilReady handles 202 async parsing progress and failure states', async () => {
  const baseResult: MarketUploadResult = {
    bundle_id: 'mub_1',
    status: 'parsing',
    parse_stage: 'verifying_extracting',
    progress_pct: 20,
    app_id: '',
    change_type: '',
    images: [],
    warnings: [],
    already_exists: false,
  }
  let calls = 0
  const seenStages: string[] = []
  const ready = await pollMarketBundleUntilReady({
    bundleId: 'mub_1',
    initialResult: baseResult,
    sleep: async () => {},
    onProgress: (r) => {
      if (r.parse_stage) seenStages.push(r.parse_stage)
    },
    fetchDetail: async () => {
      calls += 1
      if (calls === 1) {
        return { ...baseResult, parse_stage: 'uploading_images', progress_pct: 65 }
      }
      return {
        ...baseResult,
        status: 'ready',
        parse_stage: 'saving_metadata',
        progress_pct: 100,
        package_kind: 'stack',
        app_id: 'vmks-stack',
        stack_spec: SAMPLE_VMKS_SPEC,
      }
    },
  })
  assert.equal(ready.status, 'ready')
  assert.equal(ready.package_kind, 'stack')
  assert.deepEqual(seenStages, ['verifying_extracting', 'uploading_images', 'saving_metadata'])
  assert.match(getParseStageLabel('uploading_images'), /镜像/)

  await assert.rejects(
    () =>
      pollMarketBundleUntilReady({
        bundleId: 'mub_err',
        initialResult: baseResult,
        sleep: async () => {},
        fetchDetail: async () => ({ ...baseResult, status: 'failed', error_text: 'checksum mismatch' }),
      }),
    /checksum mismatch/,
  )
})

test('normalizeStackInstanceView and stack status helpers normalize nullable backend payloads', () => {
  const norm = normalizeStackInstanceView({
    id: 'msi_1',
    cluster: 'c1',
    namespace: 'vmks',
    instance_name: 'vmks-stack',
    app_id: 'vmks-stack',
    status: 'deployed',
    steps: [
      {
        id: 'sr_1',
        instance_id: 'msi_1',
        step_id: 'cert-manager',
        step_order: 0,
        step_type: 'helm',
        target_namespace: 'vmks',
        status: 'succeeded',
        applied_objects: undefined as unknown as [],
        created_at: '',
        updated_at: '',
      },
    ],
  })
  assert.deepEqual(norm.params, {})
  assert.deepEqual(norm.steps[0].applied_objects, [])
  assert.equal(isTerminalStackStatus(norm.status), true)
  assert.equal(isTerminalStackStatus('installing'), false)
  assert.equal(isStackApp({ app_type: 'bundle' }, [{ stack_spec: SAMPLE_VMKS_SPEC }]), true)
})

test('Stack frontend components enforce CDS 2.0, polling, and file contracts', () => {
  const uploadModal = readWebFile('src/views/market/MarketUploadModal.tsx')
  assert.match(uploadModal, /\.tar\.xz/)
  assert.match(uploadModal, /kubea-bundle-lint\.mjs/)

  const stackProgress = readWebFile('src/views/market/MarketStackProgress.tsx')
  assert.match(stackProgress, /useVisibilityPoll/)
  assert.match(stackProgress, /从失败步骤续装/)

  const stackWizard = readWebFile('src/views/market/MarketStackWizard.tsx')
  assert.match(stackWizard, /ConfirmationDialog/)
  assert.match(readWebFile('src/views/market/MarketStackPreviewPanel.tsx'), /StreamingDiffViewer/)

  const marketView = readWebFile('src/views/Market.tsx')
  assert.match(marketView, /MarketStackWizard/)
})

function loadDetailPureHelpers() {
  const src = readWebFile('src/views/market/MarketAppDetail.tsx')
  const start = src.indexOf('// === Pure Helpers ===')
  const end = src.indexOf('// === End Pure Helpers ===')
  assert.ok(start >= 0 && end > start, 'Pure Helpers markers must exist in MarketAppDetail.tsx')
  const slice = `${src.slice(start, end)}\nexport { computeTopoLayers, serializeStackSpecYaml, isChartVersionInUse }`
  const transpiled = ts.transpileModule(slice, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  })
  const exportsObj: Record<string, unknown> = {}
  runInNewContext(transpiled.outputText, { exports: exportsObj, yaml })
  return exportsObj as {
    computeTopoLayers: (steps?: MarketStackSpec['steps'] | null) => MarketStackSpec['steps'][]
    serializeStackSpecYaml: (spec?: MarketStackSpec | null) => string
    isChartVersionInUse: (
      chart: { id?: string; version: string; variant?: string },
      releases: Array<{ chart_version: string; variant?: string }>,
      stackInstances: Array<{ chart_version_id?: string; chart_version: string; status: string }>,
    ) => string | null
  }
}

test('computeTopoLayers builds parallel DAG swimlane layers and guards cycles', () => {
  const { computeTopoLayers } = loadDetailPureHelpers()
  assert.deepEqual(Array.from(computeTopoLayers([])), [])
  assert.deepEqual(Array.from(computeTopoLayers(null)), [])

  const layers = computeTopoLayers([
    { id: 'crds', type: 'helm' },
    { id: 'vm-operator', type: 'helm', depends_on: ['crds'] },
    { id: 'grafana', type: 'helm', depends_on: ['crds'], enabled_when: '${params.enable_grafana}' },
    { id: 'otel-java', type: 'kustomize', depends_on: ['vm-operator', 'grafana'] },
    { id: 'orphan-dep', type: 'manifest', depends_on: ['nonexistent'] },
  ])
  assert.deepEqual(
    JSON.parse(JSON.stringify(layers.map((layer) => layer.map((s) => s.id)))),
    [['crds', 'orphan-dep'], ['vm-operator', 'grafana'], ['otel-java']],
  )

  const cyclic = computeTopoLayers([
    { id: 'a', type: 'helm', depends_on: ['b'] },
    { id: 'b', type: 'helm', depends_on: ['a'] },
  ])
  assert.equal(cyclic.flat().length, 2)
})

test('serializeStackSpecYaml serializes stack_spec to diffable YAML and isChartVersionInUse checks active refs', () => {
  const { serializeStackSpecYaml, isChartVersionInUse } = loadDetailPureHelpers()
  assert.equal(serializeStackSpecYaml(null), '')
  const dumped = serializeStackSpecYaml(SAMPLE_VMKS_SPEC)
  assert.match(dumped, /schema_version:\s*['"]?2\.0/)
  assert.match(dumped, /otel-java/)
  const parsed = yaml.load(dumped) as MarketStackSpec
  assert.equal(parsed.metadata.app_slug, 'vmks-stack')
  assert.equal(parsed.steps.length, 2)

  assert.equal(
    isChartVersionInUse(
      { id: 'cv1', version: '1.0.0', variant: 'default' },
      [],
      [{ chart_version_id: 'cv1', chart_version: '1.0.0', status: 'uninstalled' }],
    ),
    null,
  )
  assert.match(
    isChartVersionInUse(
      { id: 'cv1', version: '1.0.0', variant: 'default' },
      [{ chart_version: '1.0.0' }],
      [],
    ) ?? '',
    /1 个 Release/,
  )
  assert.match(
    isChartVersionInUse(
      { id: 'cv1', version: '1.0.0', variant: 'default' },
      [],
      [{ chart_version_id: 'cv1', chart_version: '1.0.0', status: 'deployed' }],
    ) ?? '',
    /1 个 Stack 实例/,
  )
})

test('Wave 3 Market Detail, Image Artifacts Tab, and Wizard upgrades meet line & CDS 2.0 contracts', () => {
  const detail = readWebFile('src/views/market/MarketAppDetail.tsx')
  assert.ok(detail.split('\n').length <= 750, `MarketAppDetail.tsx exceeds 750 lines (${detail.split('\n').length})`)
  assert.match(detail, /MarketImageArtifactsTab/)
  assert.match(detail, /deleteMarketChartVersion/)
  assert.match(detail, /stackInstances\.length > 0/)
  assert.match(detail, /Stack 编排清单 \(bundle\.yaml\) 版本差异对比/)

  const imageTab = readWebFile('src/views/market/MarketImageArtifactsTab.tsx')
  assert.match(imageTab, /groupImageArtifactsByArchive/)
  assert.match(imageTab, /formatImageRetentionBadge/)
  assert.match(imageTab, /setMarketImagePin/)
  assert.match(imageTab, /StatusDot/)

  const stackWizard = readWebFile('src/views/market/MarketStackWizard.tsx')
  assert.ok(stackWizard.split('\n').length <= 850, `MarketStackWizard.tsx exceeds 850 lines (${stackWizard.split('\n').length})`)
  assert.match(stackWizard, /cleanupMarketStackConflicts/)
  assert.match(stackWizard, /evicted_unavailable/)
  assert.match(stackWizard, /清理冲突旧栈/)

  const deployWizard = readWebFile('src/views/market/MarketDeployWizard.tsx')
  assert.ok(deployWizard.split('\n').length <= 850, `MarketDeployWizard.tsx exceeds 850 lines (${deployWizard.split('\n').length})`)
  assert.match(deployWizard, /MARKET_IMAGE_TAR_EVICTED/)

  const uploadModal = readWebFile('src/views/market/MarketUploadModal.tsx')
  assert.ok(uploadModal.split('\n').length <= 850, `MarketUploadModal.tsx exceeds 850 lines (${uploadModal.split('\n').length})`)
  assert.match(uploadModal, /已补传恢复/)
})

test('summarizeStackStepProgress excludes skipped steps from progress numerator and denominator', () => {
  const step1FailedWith2Skipped = [
    { status: 'failed' },
    ...Array.from({ length: 10 }, () => ({ status: 'pending' })),
    { status: 'skipped' },
    { status: 'skipped' },
  ]
  const resFail = summarizeStackStepProgress(step1FailedWith2Skipped, 'failed')
  assert.equal(resFail.total, 13)
  assert.equal(resFail.activeTotal, 11)
  assert.equal(resFail.succeeded, 0)
  assert.equal(resFail.skipped, 2)
  assert.equal(resFail.percent, 0)
  assert.equal(resFail.shortText, '0/11 步')
  assert.equal(resFail.detailText, '0/11 步 · 跳过 2')

  const midRunning = [
    { status: 'succeeded' },
    { status: 'succeeded' },
    { status: 'running' },
    { status: 'pending' },
    { status: 'skipped' },
  ]
  const resRun = summarizeStackStepProgress(midRunning, 'installing')
  assert.equal(resRun.activeTotal, 4)
  assert.equal(resRun.percent, 63)
  assert.equal(resRun.shortText, '2/4 步')

  const deployed = summarizeStackStepProgress([{ status: 'succeeded' }, { status: 'skipped' }], 'deployed')
  assert.equal(deployed.percent, 100)
  assert.equal(deployed.detailText, '1/1 步 · 跳过 1')

  const empty = summarizeStackStepProgress([], 'installing')
  assert.equal(empty.percent, 0)
  assert.equal(empty.shortText, '—')

  const allSkipped = summarizeStackStepProgress([{ status: 'skipped' }], 'failed')
  assert.equal(allSkipped.activeTotal, 0)
  assert.equal(allSkipped.percent, 0)
  assert.equal(allSkipped.detailText, '0/0 步 · 跳过 1')
})

import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import {
  detectStorageClassesInYaml,
  getPackageFormatLabel,
  getRuntimeTypeMeta,
  getVariantLabel,
  normalizeToolImageOptions,
  replaceRegistryPrefixInYaml,
  replaceStorageClassInYaml,
} from '../src/lib/marketModel.ts'

const __dirname = dirname(fileURLToPath(import.meta.url))
const WEB_ROOT = resolve(__dirname, '..')

function readWebFile(relPath: string): string {
  return readFileSync(resolve(WEB_ROOT, relPath), 'utf8')
}

test('getRuntimeTypeMeta classifies k8s, binary, tool_image and defaults to k8s', () => {
  assert.deepEqual(getRuntimeTypeMeta('k8s'), {
    runtimeType: 'k8s',
    label: '容器应用',
    tagColor: 'blue',
  })
  assert.deepEqual(getRuntimeTypeMeta('BINARY'), {
    runtimeType: 'binary',
    label: '宿主机二进制',
    tagColor: 'purple',
  })
  assert.deepEqual(getRuntimeTypeMeta('tool_image'), {
    runtimeType: 'tool_image',
    label: '工具镜像',
    tagColor: 'cyan',
  })
  assert.equal(getRuntimeTypeMeta(undefined).runtimeType, 'k8s')
})

test('getVariantLabel and getPackageFormatLabel format variants and formats cleanly', () => {
  assert.equal(getVariantLabel('default'), '默认')
  assert.equal(getVariantLabel(undefined, '单节点'), '单节点')
  assert.equal(getVariantLabel('single', '单机模式'), 'single · 单机模式')
  assert.equal(getVariantLabel('cluster'), 'cluster · 高可用集群')
  assert.equal(getVariantLabel('ha', '双活部署'), 'ha · 双活部署')
  assert.equal(getVariantLabel('custom'), 'custom')

  assert.equal(getPackageFormatLabel('multi_variant_helm'), '多变体 Helm')
  assert.equal(getPackageFormatLabel('manifest_synth'), '原生 YAML 自动合成')
  assert.equal(getPackageFormatLabel('native_manifest'), '原生 YAML 自动合成')
  assert.equal(getPackageFormatLabel('binary'), '二进制描述符')
  assert.equal(getPackageFormatLabel('tool_image'), '工具镜像')
})

test('detectStorageClassesInYaml extracts unique concrete storage classes and ignores templates', () => {
  const yaml = [
    'persistence:',
    '  storageClass: "managed-nfs-storage" # legacy nfs',
    '  backupStorageClassName: {{ .Values.sc }}',
    'redis:',
    "  storageClassName: 'local-path'",
    'empty:',
    '  storageClassName: ""',
    '  storageClass: null',
    'other:',
    '  storageClassName: managed-nfs-storage',
  ].join('\n')

  assert.deepEqual(detectStorageClassesInYaml(yaml), ['managed-nfs-storage', 'local-path'])
})

test('replaceStorageClassInYaml replaces only targeted classes while preserving quotes and comments', () => {
  const yaml = [
    'persistence:',
    '  storageClass: "managed-nfs-storage" # keep comment',
    '  storageClassName: local-path',
    'untouched:',
    '  storageClassName: fast-nvme',
    'empty:',
    '  storageClassName: ""',
  ].join('\n')

  const next = replaceStorageClassInYaml(yaml, ['managed-nfs-storage', 'local-path'], 'openebs-hostpath')
  assert.equal(
    next,
    [
      'persistence:',
      '  storageClass: "openebs-hostpath" # keep comment',
      '  storageClassName: openebs-hostpath',
      'untouched:',
      '  storageClassName: fast-nvme',
      'empty:',
      '  storageClassName: ""',
    ].join('\n'),
  )
})

test('replaceRegistryPrefixInYaml rewrites source registries accurately without partial domain matches', () => {
  const yaml = [
    'common:',
    '  imagePrefix: harbor.example.com/metersphere',
    'image:',
    '  registry: "harbor.example.com"',
    '  repository: 10.0.0.11:30500/demo/seata-server',
    'unrelated:',
    '  registry: my-harbor.example.com/custom',
  ].join('\n')

  const next = replaceRegistryPrefixInYaml(
    yaml,
    ['https://harbor.example.com/', '10.0.0.11:30500'],
    '10.44.3.155:30002/',
  )
  assert.equal(
    next,
    [
      'common:',
      '  imagePrefix: 10.44.3.155:30002/metersphere',
      'image:',
      '  registry: "10.44.3.155:30002"',
      '  repository: 10.44.3.155:30002/demo/seata-server',
      'unrelated:',
      '  registry: my-harbor.example.com/custom',
    ].join('\n'),
  )
})

test('normalizeToolImageOptions handles strings, objects, and fallbacks', () => {
  const opts = normalizeToolImageOptions(
    [
      {
        app_id: 'flyway',
        app_slug: 'flyway',
        image_id: 'img-1',
        source_image: 'flyway:v18',
        target_image: '10.44.3.155:30002/kubernetes/flyway:v18',
        tag: 'v18',
      },
      '10.44.3.155:30002/kubernetes/flyway:v18',
      '10.44.3.155:30002/tools/busybox:1.36',
    ],
    'flyway:v18',
  )
  assert.equal(opts.length, 3)
  assert.equal(opts[0]?.value, '10.44.3.155:30002/kubernetes/flyway:v18')
  assert.equal(opts[0]?.label, 'flyway:v18 → 10.44.3.155:30002/kubernetes/flyway:v18')
  assert.equal(opts[2]?.value, 'flyway:v18')
})

test('Market Wave 2 frontend CDS 2.0 & RBAC contracts', () => {
  const hooksForm = readWebFile('src/views/market/MarketHooksForm.tsx')
  assert.match(hooksForm, /ReadonlyDisabled/, 'MarketHooksForm must guard inputs with ReadonlyDisabled')
  assert.doesNotMatch(hooksForm, /<Descriptions\s+bordered/, 'Must not use bordered Descriptions')

  const detail = readWebFile('src/views/market/MarketAppDetail.tsx')
  assert.match(detail, /syncAllMarketAppImages/, 'MarketAppDetail must wire syncAllMarketAppImages')
})

test('镜像制品平铺表：scroll.x 列宽求和不超过 1440 视口下的表容器宽（约 1148），不出横向滚动（R4-M-B 审查 Y1）', () => {
  const src = readWebFile('src/views/market/MarketImageArtifactsTab.tsx')
  const m = src.match(/columns=\{flatColumns\}[\s\S]*?scroll=\{\{ x: ([\d +]+) \}\}/)
  assert.ok(m, '平铺表有 scroll.x 求和写法')
  const sum = m[1].split('+').reduce((acc, n) => acc + Number(n), 0)
  assert.ok(sum <= 1140, `平铺表列宽求和 ${sum} 应 <= 1140`)
})

// Monaco 编辑器集成（monaco-editor 0.55.x ESM + monaco-yaml）。
// 本模块仅由 YamlEditor.tsx 引入，而 YamlEditor 只被动态 import —— 这里的一切都不会进入首屏 bundle。
//
// 版本与接入方式实测结论：
// - monaco-editor 0.56 的 package exports 只暴露 "./esm/vs/*.js" 映射，monaco-yaml 依赖的
//   monaco-worker-manager 内部仍引用旧深路径（monaco-editor/esm/vs/editor/editor.worker.js），
//   会被重复拼接 esm/vs 而解析失败 —— 因此锁定在 0.55.x（exports 为 './*': './*'，深路径放行）；
//   注意 0.55.x 的 exports 解析不再做扩展名补全，所有深路径 import 都必须带 .js 后缀；
// - edcore.main = standalone 编辑器全部功能 contrib + codicon 图标字体样式（不含 ~80 种语言包
//   与 css/html/ts 语言服务，相比主入口 'monaco-editor' 体积减半）；它没有配套 d.ts，故以
//   side-effect 方式引入，类型化 API namespace 从 editor.api 获取（两者是同一套导出）；
// - worker 走 Vite 标准 ?worker 方式：label 'yaml' 由 monaco-yaml 的语言服务 worker 处理
//  （补全/hover/校验），其余（editorWorkerService 等）走 monaco 内置 editor worker。
import 'monaco-editor/esm/vs/editor/edcore.main.js'
import * as monaco from 'monaco-editor/esm/vs/editor/editor.api.js'
import EditorWorker from 'monaco-editor/esm/vs/editor/editor.worker.js?worker'
import YamlWorker from 'monaco-yaml/yaml.worker.js?worker'

self.MonacoEnvironment = {
  getWorker(_workerId: string, label: string): Worker {
    if (label === 'yaml') return new YamlWorker()
    return new EditorWorker()
  },
}

// ===== CDS 2.0 双模编辑器主题（色值与 styles/tokens.css 同源）=====
monaco.editor.defineTheme('cds-dark', {
  base: 'vs-dark',
  inherit: true,
  rules: [],
  colors: {
    'editor.background': '#0b0b0b',
    'editor.lineHighlightBackground': '#1a1a19',
    'editorCursor.foreground': '#d97757',
  },
})

monaco.editor.defineTheme('cds-light', {
  base: 'vs',
  inherit: true,
  rules: [],
  colors: {
    'editor.background': '#f9f9f7',
    'editor.lineHighlightBackground': '#f0efec',
    'editorCursor.foreground': '#c6613f',
  },
})

// ===== monaco-yaml：YAML 语言服务（补全 / hover / 校验 / 格式化）=====
import { configureMonacoYaml } from 'monaco-yaml'
import type { JSONSchema } from 'monaco-yaml'
import { normalizeCrdOpenApiSchema } from '../lib/crdSchema'

const monacoYaml = configureMonacoYaml(monaco, {
  completion: true,
  hover: true,
  validate: true,
  isKubernetes: true, // 校验报错 diff 算法按 k8s 资源优化
  enableSchemaRequest: false, // schema 全部内置（见下），禁止运行时远程拉取
  format: { enable: true },
  schemas: [],
})

type MonacoSchemaEntry = NonNullable<Parameters<typeof monacoYaml.update>[0]['schemas']>[number]

let baseK8sSchemas: MonacoSchemaEntry[] = []
const crdSchemaMap = new Map<string, MonacoSchemaEntry>()

function syncMonacoYamlSchemas() {
  void monacoYaml.update({
    schemas: [...baseK8sSchemas, ...crdSchemaMap.values()],
  })
}

/**
 * 为指定 CRD 动态注入 OpenAPI v3 Schema，返回供 `<YamlEditor modelPath={...} />` 绑定的隔离模型路径。
 */
export function registerCrdYamlSchema(
  crdName: string,
  rawSchema: Record<string, unknown> | null | undefined,
  meta?: { group: string; version: string; kind: string },
): string {
  const safeName = crdName.trim() || 'custom'
  const modelPath = `inmemory://model/crd-schema/${safeName}/manifest.yaml`
  if (rawSchema && Object.keys(rawSchema).length > 0) {
    const normalized = normalizeCrdOpenApiSchema(rawSchema, meta) as JSONSchema
    if (!crdSchemaMap.has(safeName) && crdSchemaMap.size >= 40) {
      const oldestKey = crdSchemaMap.keys().next().value
      if (oldestKey) crdSchemaMap.delete(oldestKey)
    }
    crdSchemaMap.set(safeName, {
      uri: `inmemory://schemas/crd/${safeName}.json`,
      fileMatch: [`**/crd-schema/${safeName}/**`],
      schema: normalized,
    })
    syncMonacoYamlSchemas()
  }
  return modelPath
}

// ===== Kubernetes JSON Schema（懒加载，独立 chunk，编辑器首开后再拉取）=====
// npm 上没有可用的 k8s JSON Schema 包（yannh/kubernetes-json-schema 未发布 npm），
// 故将其 v1.31.0 的 _definitions.json（业界标准 schema 源，vscode-yaml 同款）vendor 在
// src/assets/ 下；其内部 $ref 已是 '#/definitions/...' 锚点格式，可直接内联使用。
const K8S_ROOT_DEFS = [
  'io.k8s.api.core.v1.ConfigMap',
  'io.k8s.api.core.v1.Secret',
  'io.k8s.api.core.v1.PersistentVolumeClaim',
  'io.k8s.api.core.v1.PersistentVolume',
  'io.k8s.api.core.v1.Namespace',
  'io.k8s.api.core.v1.Pod',
  'io.k8s.api.core.v1.Service',
  'io.k8s.api.core.v1.ServiceAccount',
  'io.k8s.api.core.v1.LimitRange',
  'io.k8s.api.core.v1.ResourceQuota',
  'io.k8s.api.apps.v1.Deployment',
  'io.k8s.api.apps.v1.StatefulSet',
  'io.k8s.api.apps.v1.DaemonSet',
  'io.k8s.api.batch.v1.Job',
  'io.k8s.api.batch.v1.CronJob',
  'io.k8s.api.networking.v1.Ingress',
  'io.k8s.api.networking.v1.NetworkPolicy',
  'io.k8s.api.storage.v1.StorageClass',
  'io.k8s.api.rbac.v1.Role',
  'io.k8s.api.rbac.v1.RoleBinding',
  'io.k8s.api.rbac.v1.ClusterRole',
  'io.k8s.api.rbac.v1.ClusterRoleBinding',
  'io.k8s.api.autoscaling.v2.HorizontalPodAutoscaler',
  'io.k8s.api.policy.v1.PodDisruptionBudget',
]

void import('../assets/kubernetes-1.31.0-definitions.json').then((mod) => {
  baseK8sSchemas = [
    {
      uri: 'inmemory://schemas/kubernetes-1.31.0.json',
      fileMatch: ['*', '!**/crd-schema/**'],
      schema: {
        $schema: 'http://json-schema.org/draft-07/schema#',
        type: 'object',
        // 已知 kind 走精确 definition（补全/hover/字段校验）；末尾裸 object 兜底，
        // CRD 等未知 kind 也能通过校验，不会被误报红线
        anyOf: [
          ...K8S_ROOT_DEFS.map((d) => ({ $ref: `#/definitions/${d}` })),
          { type: 'object' },
        ],
        definitions: mod.default.definitions as Record<string, JSONSchema>,
      },
    },
  ]
  syncMonacoYamlSchemas()
})

export { monaco }

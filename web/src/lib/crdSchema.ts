// Kubernetes CRD OpenAPI v3 Schema 标准化与字段字典展平工具。
// 纯 TypeScript 模块：将 K8s 扩展关键词转换为 monaco-yaml 可消费的 Draft-07 Schema，
// 并提取可视化 Schema 字段文档表格行，辅助运维编写陌生 CRD YAML。

export interface CrdSchemaFieldRow {
  path: string
  name: string
  depth: number
  typeLabel: string
  required: boolean
  description: string
  defaultVal?: string
  enumValues?: string[]
}

type SchemaNode = Record<string, unknown>

function isPlainObject(v: unknown): v is SchemaNode {
  return typeof v === 'object' && v !== null && !Array.isArray(v)
}

function appendNullToType(rawType: unknown): unknown {
  if (typeof rawType === 'string') {
    return rawType === 'null' ? 'null' : [rawType, 'null']
  }
  if (Array.isArray(rawType)) {
    return rawType.includes('null') ? rawType : [...rawType, 'null']
  }
  return rawType
}

function transformSchemaNode(node: unknown, depth: number): unknown {
  if (!isPlainObject(node)) return node
  if (depth > 18) return { type: 'object' }

  const out: SchemaNode = {}
  for (const [k, v] of Object.entries(node)) {
    // 剥离 Draft-07 YAML 校验不需要的 OpenAPI 3.0 非标准键（preserve-unknown 等按策略转换）
    if (k === 'x-kubernetes-int-or-string' || k === 'x-kubernetes-preserve-unknown-fields' || k === 'nullable') {
      continue
    }
    if (k === 'properties' && isPlainObject(v)) {
      const props: SchemaNode = {}
      for (const [pk, pv] of Object.entries(v)) {
        props[pk] = transformSchemaNode(pv, depth + 1)
      }
      out.properties = props
      continue
    }
    if (k === 'additionalProperties' && isPlainObject(v)) {
      out.additionalProperties = transformSchemaNode(v, depth + 1)
      continue
    }
    if (k === 'items') {
      if (Array.isArray(v)) {
        out.items = v.map((it) => transformSchemaNode(it, depth + 1))
      } else {
        out.items = transformSchemaNode(v, depth + 1)
      }
      continue
    }
    if ((k === 'anyOf' || k === 'oneOf' || k === 'allOf') && Array.isArray(v)) {
      out[k] = v.map((it) => transformSchemaNode(it, depth + 1))
      continue
    }
    out[k] = v
  }

  // K8s IntOrString（常见于端口号、百分比阈值等）：允许 integer 或 string
  if (node['x-kubernetes-int-or-string'] === true) {
    delete out.type
    out.anyOf = [{ type: 'integer' }, { type: 'string' }]
  }

  // OpenAPI v3 nullable: true → Draft-07 type 数组或 anyOf 补充 null
  if (node.nullable === true) {
    if (out.type !== undefined) {
      out.type = appendNullToType(out.type)
    } else if (Array.isArray(out.anyOf)) {
      out.anyOf = [...out.anyOf, { type: 'null' }]
    }
  }

  // x-kubernetes-preserve-unknown-fields: true 允许写入未在 properties 中声明的任意字段
  if (node['x-kubernetes-preserve-unknown-fields'] === true) {
    delete out.additionalProperties
  }

  return out
}

const DEFAULT_METADATA_PROPERTIES: SchemaNode = {
  name: { type: 'string', description: '资源实例名称（同一命名空间内唯一）' },
  namespace: { type: 'string', description: '所属命名空间（Cluster 级别资源请省略）' },
  labels: {
    type: 'object',
    description: '标签键值对，用于选择器筛选与归类',
    additionalProperties: { type: 'string' },
  },
  annotations: {
    type: 'object',
    description: '注解键值对，存储非标识性附加配置',
    additionalProperties: { type: 'string' },
  },
}

/**
 * 将 CRD 的 OpenAPI v3 Schema 转为 Draft-07 JSON Schema，供 monaco-yaml 实时校验、自动补全与悬停文档使用。
 */
export function normalizeCrdOpenApiSchema(
  rawSchema: Record<string, unknown> | null | undefined,
  meta?: { group: string; version: string; kind: string },
): Record<string, unknown> {
  const normalized = isPlainObject(rawSchema) ? (transformSchemaNode(rawSchema, 0) as SchemaNode) : { type: 'object' }

  const existingProps = isPlainObject(normalized.properties) ? { ...normalized.properties } : {}
  const apiVersion = meta ? (meta.group ? `${meta.group}/${meta.version}` : meta.version) : undefined

  const rawApiVer: SchemaNode = isPlainObject(existingProps.apiVersion)
    ? { ...existingProps.apiVersion }
    : { type: 'string', description: 'API 版本' }
  if (apiVersion && !Array.isArray(rawApiVer.enum)) {
    rawApiVer.enum = [apiVersion]
  }
  existingProps.apiVersion = rawApiVer

  const rawKind: SchemaNode = isPlainObject(existingProps.kind)
    ? { ...existingProps.kind }
    : { type: 'string', description: '资源类型' }
  if (meta?.kind && !Array.isArray(rawKind.enum)) {
    rawKind.enum = [meta.kind]
  }
  existingProps.kind = rawKind

  const rawMeta = isPlainObject(existingProps.metadata) ? { ...existingProps.metadata } : {}
  const existingMetaProps = isPlainObject(rawMeta.properties) ? rawMeta.properties : {}
  const existingMetaRequired = Array.isArray(rawMeta.required)
    ? rawMeta.required.filter((x): x is string => typeof x === 'string')
    : []
  existingProps.metadata = {
    type: 'object',
    description: '标准 Kubernetes 对象元数据',
    ...rawMeta,
    properties: {
      ...DEFAULT_METADATA_PROPERTIES,
      ...existingMetaProps,
    },
    required: existingMetaRequired.includes('name') ? existingMetaRequired : ['name', ...existingMetaRequired],
  }

  return {
    $schema: 'http://json-schema.org/draft-07/schema#',
    type: 'object',
    ...normalized,
    properties: existingProps,
  }
}

function describeNodeType(node: SchemaNode): string {
  if (node['x-kubernetes-int-or-string'] === true) return 'int | string'
  if (Array.isArray(node.anyOf) && node.anyOf.length > 0) return 'union'
  const rawType = typeof node.type === 'string' ? node.type : Array.isArray(node.type) ? node.type.join(' | ') : 'object'
  if (rawType === 'array') {
    const items = isPlainObject(node.items) ? describeNodeType(node.items) : 'any'
    return `${items}[]`
  }
  if (node.format && typeof node.format === 'string') {
    return `${rawType}<${node.format}>`
  }
  return rawType
}

function formatDefaultValue(v: unknown): string | undefined {
  if (v === undefined) return undefined
  if (typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean') return String(v)
  try {
    return JSON.stringify(v)
  } catch {
    return undefined
  }
}

/**
 * 将 CRD OpenAPI v3 Schema 展平为适合 UI 检索展示的字段字典行（优先展示 spec 与 status 分支）。
 */
export function flattenCrdSchemaFields(
  rawSchema: Record<string, unknown> | null | undefined,
  maxDepth = 4,
): CrdSchemaFieldRow[] {
  if (!isPlainObject(rawSchema) || !isPlainObject(rawSchema.properties)) return []
  const rows: CrdSchemaFieldRow[] = []

  const walkProperties = (props: SchemaNode, requiredKeys: string[], prefix: string, depth: number) => {
    if (depth > maxDepth || rows.length >= 300) return
    const reqSet = new Set(requiredKeys)
    const keys = Object.keys(props).sort((a, b) => {
      // 顶层按 spec → status → 其余字段 顺序排列，便于排查优先阅读
      if (depth === 0) {
        const rank = (k: string) => (k === 'spec' ? 0 : k === 'status' ? 1 : k === 'metadata' ? 2 : 3)
        const d = rank(a) - rank(b)
        if (d !== 0) return d
      }
      return a.localeCompare(b)
    })

    for (const key of keys) {
      if (rows.length >= 300) return
      const child = props[key]
      if (!isPlainObject(child)) continue
      const path = prefix ? `${prefix}.${key}` : key
      if (path === 'metadata.managedFields') continue

      const enumValues = Array.isArray(child.enum)
        ? child.enum.map((it) => String(it)).slice(0, 12)
        : undefined

      rows.push({
        path,
        name: key,
        depth,
        typeLabel: describeNodeType(child),
        required: reqSet.has(key),
        description: typeof child.description === 'string' ? child.description.trim() : '',
        defaultVal: formatDefaultValue(child.default),
        enumValues,
      })

      if (depth >= maxDepth) continue
      if (isPlainObject(child.properties)) {
        const childReq = Array.isArray(child.required) ? child.required.map(String) : []
        walkProperties(child.properties, childReq, path, depth + 1)
      } else if (isPlainObject(child.items) && isPlainObject(child.items.properties)) {
        const itemReq = Array.isArray(child.items.required) ? child.items.required.map(String) : []
        walkProperties(child.items.properties, itemReq, `${path}[]`, depth + 1)
      }
    }
  }

  const rootReq = Array.isArray(rawSchema.required) ? rawSchema.required.map(String) : []
  walkProperties(rawSchema.properties, rootReq, '', 0)
  return rows
}

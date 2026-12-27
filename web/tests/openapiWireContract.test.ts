import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { join, resolve } from 'node:path'

const require = createRequire(import.meta.url)
const webRoot = resolve(import.meta.dirname, '..')
const repoRoot = resolve(webRoot, '..')
const yaml = require(join(webRoot, 'node_modules', 'js-yaml', 'dist', 'js-yaml.cjs.js'))

type SchemaObj = {
  $ref?: string
  properties?: Record<string, SchemaObj>
  items?: SchemaObj
  enum?: string[]
  allOf?: SchemaObj[]
}

interface OpenApiDoc {
  components: {
    schemas: Record<string, SchemaObj>
  }
}

function loadOpenApi(): OpenApiDoc {
  return yaml.load(readFileSync(join(repoRoot, 'docs', 'openapi.yaml'), 'utf8')) as OpenApiDoc
}

function resolveSchema(doc: OpenApiDoc, schema: SchemaObj | undefined): SchemaObj {
  if (!schema) return {}
  if (schema.$ref?.startsWith('#/components/schemas/')) {
    const name = schema.$ref.slice('#/components/schemas/'.length)
    return resolveSchema(doc, doc.components.schemas[name])
  }
  return schema
}

function getSchemaProps(doc: OpenApiDoc, schema: SchemaObj | undefined): Record<string, SchemaObj> {
  const s = resolveSchema(doc, schema)
  const out: Record<string, SchemaObj> = {}
  for (const part of [...(s.allOf ?? []), s]) {
    const rp = resolveSchema(doc, part)
    if (rp.properties) Object.assign(out, rp.properties)
  }
  return out
}

function extractTsInterfaceFields(src: string, ifaceName: string, seen = new Set<string>()): string[] {
  if (seen.has(ifaceName)) return []
  seen.add(ifaceName)
  const re = new RegExp(`(?:export\\s+)?interface\\s+${ifaceName}(?:\\s+extends\\s+([A-Za-z0-9_,\\s]+))?\\s*\\{([\\s\\S]*?)\\n\\}`)
  const m = src.match(re)
  assert.ok(m, `Could not find TS interface ${ifaceName}`)
  const fields: string[] = []
  if (m[1]) {
    for (const parent of m[1].split(',').map((s) => s.trim()).filter(Boolean)) {
      fields.push(...extractTsInterfaceFields(src, parent, seen))
    }
  }
  for (const line of m[2].split(/\r?\n/)) {
    const trimmed = line.trim()
    if (!trimmed || trimmed.startsWith('//') || trimmed.startsWith('*')) continue
    const fm = /^([a-zA-Z_][a-zA-Z0-9_]*)\??\s*:/.exec(trimmed)
    if (fm) fields.push(fm[1])
  }
  return [...new Set(fields)]
}

function assertSubsetFields(
  tsFile: string,
  ifaceName: string,
  tsFields: string[],
  schemaName: string,
  props: Record<string, SchemaObj>,
  ignore: ReadonlySet<string> = new Set(),
) {
  const unknown = tsFields.filter((f) => !ignore.has(f) && !Object.prototype.hasOwnProperty.call(props, f))
  assert.deepEqual(
    unknown,
    [],
    `${tsFile} ${ifaceName} has field(s) missing in OpenAPI schema ${schemaName}: ${unknown.join(', ')}`,
  )
}

test('OpenAPI wire contract: web/src/api/aiMemory.ts, aiExperiences.ts, and logExportModel.ts match docs/openapi.yaml', () => {
  const doc = loadOpenApi()
  const aiMemory = readFileSync(join(webRoot, 'src', 'api', 'aiMemory.ts'), 'utf8')
  const aiExperiences = readFileSync(join(webRoot, 'src', 'api', 'aiExperiences.ts'), 'utf8')
  const logExportModel = readFileSync(join(webRoot, 'src', 'lib', 'logExportModel.ts'), 'utf8')

  const checks: Array<{ file: string; src: string; iface: string; schema: SchemaObj | undefined; schemaName: string; ignore?: ReadonlySet<string> }> = [
    { file: 'aiMemory.ts', src: aiMemory, iface: 'PersonalMemoryPreferences', schema: doc.components.schemas.DreamPreference, schemaName: 'DreamPreference' },
    { file: 'aiMemory.ts', src: aiMemory, iface: 'MemoryDreamRun', schema: doc.components.schemas.MemoryDreamRun, schemaName: 'MemoryDreamRun' },
    {
      file: 'aiMemory.ts',
      src: aiMemory,
      iface: 'DreamGovernanceSuggestion',
      schema: getSchemaProps(doc, doc.components.schemas.MemoryDreamRun).governance_suggestions?.items,
      schemaName: 'MemoryDreamRun.governance_suggestions[]',
    },
    {
      file: 'aiMemory.ts',
      src: aiMemory,
      iface: 'MemoryRecalledItem',
      schema: getSchemaProps(doc, doc.components.schemas.TurnMemoryRecord).recalls?.items,
      schemaName: 'TurnMemoryRecord.recalls[]',
    },
    {
      file: 'aiMemory.ts',
      src: aiMemory,
      iface: 'MemorySavedItem',
      schema: getSchemaProps(doc, doc.components.schemas.TurnMemoryRecord).saved?.items,
      schemaName: 'TurnMemoryRecord.saved[]',
    },
    { file: 'aiMemory.ts', src: aiMemory, iface: 'MemoryPolicy', schema: doc.components.schemas.SessionMemoryPolicy, schemaName: 'SessionMemoryPolicy' },
    { file: 'aiMemory.ts', src: aiMemory, iface: 'PersonalMemoryItem', schema: doc.components.schemas.PersonalMemory, schemaName: 'PersonalMemory' },
    {
      file: 'aiMemory.ts',
      src: aiMemory,
      iface: 'PersonalMemoryConflict',
      schema: getSchemaProps(doc, doc.components.schemas.PersonalMemory).conflict_note,
      schemaName: 'PersonalMemory.conflict_note',
    },
    { file: 'aiMemory.ts', src: aiMemory, iface: 'MemoryRevision', schema: doc.components.schemas.PersonalMemoryRevision, schemaName: 'PersonalMemoryRevision' },
    {
      file: 'aiExperiences.ts',
      src: aiExperiences,
      iface: 'TroubleshootingExperience',
      schema: doc.components.schemas.TroubleshootingExperience,
      schemaName: 'TroubleshootingExperience',
    },
    {
      file: 'logExportModel.ts',
      src: logExportModel,
      iface: 'ParsedLogExportResult',
      schema: doc.components.schemas.LogExportToolResult,
      schemaName: 'LogExportToolResult',
    },
  ]

  for (const c of checks) {
    assert.ok(c.schema, `Missing OpenAPI schema ${c.schemaName}`)
    const props = getSchemaProps(doc, c.schema)
    const tsFields = extractTsInterfaceFields(c.src, c.iface)
    assert.ok(tsFields.length > 0, `Parsed 0 fields from ${c.file}:${c.iface}`)
    assertSubsetFields(c.file, c.iface, tsFields, c.schemaName, props, c.ignore)
  }

  // Verify DreamRun status enum includes 'succeeded' (not stale 'completed')
  const dreamProps = getSchemaProps(doc, doc.components.schemas.MemoryDreamRun)
  assert.deepEqual(dreamProps.status?.enum, ['running', 'succeeded', 'failed', 'skipped'])
  assert.match(aiMemory, /'succeeded'/, 'MemoryDreamRun TS status must include succeeded')
  assert.doesNotMatch(aiMemory, /status:[^;\n]*'completed'/, 'MemoryDreamRun TS status must not use stale completed')
})

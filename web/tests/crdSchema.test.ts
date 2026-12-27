import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { flattenCrdSchemaFields, normalizeCrdOpenApiSchema } from '../src/lib/crdSchema.ts'

describe('crdSchema', () => {
  it('normalizes K8s OpenAPI extensions into Draft-07 schema for monaco-yaml', () => {
    const raw = {
      type: 'object',
      properties: {
        spec: {
          type: 'object',
          'x-kubernetes-preserve-unknown-fields': true,
          additionalProperties: false,
          properties: {
            port: {
              'x-kubernetes-int-or-string': true,
              description: 'Target port or named port',
            },
            note: {
              type: 'string',
              nullable: true,
            },
          },
        },
      },
    }

    interface NormalizedSchemaShape {
      $schema?: string
      properties?: {
        apiVersion?: { enum?: string[] }
        kind?: { enum?: string[] }
        metadata?: { properties?: { name?: unknown } }
        spec?: {
          additionalProperties?: unknown
          'x-kubernetes-preserve-unknown-fields'?: unknown
          properties?: {
            port?: { anyOf?: unknown }
            note?: { type?: unknown }
          }
        }
      }
    }

    const out = normalizeCrdOpenApiSchema(raw, {
      group: 'operator.victoriametrics.com',
      version: 'v1beta1',
      kind: 'VMRule',
    }) as NormalizedSchemaShape

    assert.equal(out.$schema, 'http://json-schema.org/draft-07/schema#')
    assert.deepEqual(out.properties?.apiVersion?.enum, ['operator.victoriametrics.com/v1beta1'])
    assert.deepEqual(out.properties?.kind?.enum, ['VMRule'])
    assert.ok(out.properties?.metadata?.properties?.name)

    const spec = out.properties?.spec
    assert.equal(spec?.additionalProperties, undefined)
    assert.equal(spec?.['x-kubernetes-preserve-unknown-fields'], undefined)
    assert.deepEqual(spec?.properties?.port?.anyOf, [{ type: 'integer' }, { type: 'string' }])
    assert.deepEqual(spec?.properties?.note?.type, ['string', 'null'])
  })

  it('flattens nested properties and array item objects in readable spec-first order', () => {
    const raw = {
      type: 'object',
      properties: {
        metadata: {
          type: 'object',
          properties: {
            name: { type: 'string' },
            managedFields: { type: 'array' },
          },
        },
        status: {
          type: 'object',
          properties: {
            phase: { type: 'string', enum: ['Active', 'Failed'] },
          },
        },
        spec: {
          type: 'object',
          required: ['groups'],
          properties: {
            groups: {
              type: 'array',
              description: 'Alerting rule groups',
              items: {
                type: 'object',
                required: ['name'],
                properties: {
                  name: { type: 'string', description: 'Group identifier' },
                },
              },
            },
          },
        },
      },
    }

    const rows = flattenCrdSchemaFields(raw)
    assert.equal(rows[0].path, 'spec')
    const paths = rows.map((r) => r.path)
    assert.ok(paths.includes('spec.groups'))
    assert.ok(paths.includes('spec.groups[].name'))
    assert.ok(paths.includes('status.phase'))
    assert.ok(!paths.includes('metadata.managedFields'))

    const groupName = rows.find((r) => r.path === 'spec.groups[].name')
    assert.equal(groupName?.required, true)
    assert.equal(groupName?.typeLabel, 'string')
  })

  it('enriches controller-gen root stubs for apiVersion, kind, and metadata', () => {
    const controllerGenRaw = {
      type: 'object',
      properties: {
        apiVersion: { type: 'string', description: 'APIVersion defines the schema' },
        kind: { type: 'string' },
        metadata: { type: 'object' },
        spec: { type: 'object', properties: { replicas: { type: 'integer' } } },
      },
    }

    const out = normalizeCrdOpenApiSchema(controllerGenRaw, {
      group: 'cilium.io',
      version: 'v2',
      kind: 'CiliumNetworkPolicy',
    }) as {
      properties?: {
        apiVersion?: { enum?: string[]; description?: string }
        kind?: { enum?: string[] }
        metadata?: { properties?: { name?: unknown; namespace?: unknown }; required?: string[] }
      }
    }

    assert.deepEqual(out.properties?.apiVersion?.enum, ['cilium.io/v2'])
    assert.equal(out.properties?.apiVersion?.description, 'APIVersion defines the schema')
    assert.deepEqual(out.properties?.kind?.enum, ['CiliumNetworkPolicy'])
    assert.ok(out.properties?.metadata?.properties?.name)
    assert.ok(out.properties?.metadata?.properties?.namespace)
    assert.ok(out.properties?.metadata?.required?.includes('name'))
  })
})

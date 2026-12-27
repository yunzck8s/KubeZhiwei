#!/usr/bin/env node
/**
 * Pure-Node contract check ensuring every .Values.<path> and --set <path>=
 * referenced in deploy/helm/kubea/templates/NOTES.txt resolves in values.yaml.
 */
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { join, resolve } from 'node:path'
import { pathToFileURL } from 'node:url'

const require = createRequire(import.meta.url)
const repoRoot = resolve(import.meta.dirname, '..')
const valuesPath = join(repoRoot, 'deploy', 'helm', 'kubea', 'values.yaml')
const notesPath = join(repoRoot, 'deploy', 'helm', 'kubea', 'templates', 'NOTES.txt')

function loadYaml() {
  return require(join(repoRoot, 'web', 'node_modules', 'js-yaml', 'dist', 'js-yaml.cjs.js'))
}

function hasPath(obj, dotPath) {
  const parts = dotPath.split('.')
  let cur = obj
  for (const part of parts) {
    if (cur === null || typeof cur !== 'object' || !Object.prototype.hasOwnProperty.call(cur, part)) {
      return false
    }
    cur = cur[part]
  }
  return true
}

export function runNotesValuesContractCheck() {
  const yaml = loadYaml()
  const values = yaml.load(readFileSync(valuesPath, 'utf8'))
  assert.ok(values && typeof values === 'object', 'values.yaml must parse as an object')

  const notes = readFileSync(notesPath, 'utf8')
  const valuesRefs = new Set([...notes.matchAll(/\.Values\.([a-zA-Z0-9_.-]+)/g)].map((m) => m[1]))
  const setRefs = new Set([...notes.matchAll(/--set\s+([a-zA-Z0-9_.-]+)=/g)].map((m) => m[1]))

  const missing = []
  for (const p of [...valuesRefs].sort()) {
    if (!hasPath(values, p)) missing.push(`.Values.${p}`)
  }
  for (const p of [...setRefs].sort()) {
    if (!hasPath(values, p)) missing.push(`--set ${p}=`)
  }
  assert.deepEqual(
    missing,
    [],
    `NOTES.txt references path(s) missing from values.yaml: ${missing.join(', ')}`,
  )
  return { valuesRefCount: valuesRefs.size, setRefCount: setRefs.size }
}

if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  const res = runNotesValuesContractCheck()
  console.log(
    `[check-helm-notes] PASSED (${res.valuesRefCount} .Values refs, ${res.setRefCount} --set refs verified).`,
  )
}

#!/usr/bin/env node
/**
 * Fail-closed Claude Code PreToolUse / PostToolUse hook replacing `jq`-dependent shell hooks.
 */
import { execFileSync } from 'node:child_process'
import { existsSync, readFileSync } from 'node:fs'
import { dirname, resolve, win32 } from 'node:path'
import { pathToFileURL } from 'node:url'

export function evaluatePreEdit(stdinText) {
  let payload
  try {
    payload = JSON.parse(stdinText)
  } catch {
    return {
      code: 2,
      stderr: '[claude-hook] Fail-closed: invalid PreToolUse JSON payload\n',
    }
  }

  if (!payload || typeof payload !== 'object' || Array.isArray(payload)) {
    return {
      code: 2,
      stderr: '[claude-hook] Fail-closed: invalid PreToolUse JSON payload\n',
    }
  }

  const filePath = payload?.tool_input?.file_path
  if (typeof filePath !== 'string' || filePath.trim().length === 0) {
    return { code: 0, stderr: '' }
  }

  const base = win32.basename(filePath.trim()).toLowerCase()
  if (base === 'config.yaml') {
    return {
      code: 2,
      stderr: '拒绝编辑本地 config.yaml（含真实环境密钥），请手动修改或通过环境变量覆盖\n',
    }
  }
  if (base === '.env' || base.startsWith('.env.')) {
    return {
      code: 2,
      stderr: '拒绝编辑 .env 密钥文件，请手动修改\n',
    }
  }
  return { code: 0, stderr: '' }
}

export function runPostEdit(stdinText, { exec = execFileSync, fileExists = existsSync } = {}) {
  let payload
  try {
    payload = JSON.parse(stdinText)
  } catch {
    return { code: 0, stderr: '' }
  }

  const filePath = payload?.tool_input?.file_path
  if (typeof filePath !== 'string' || !/\.go$/i.test(filePath.trim())) {
    return { code: 0, stderr: '' }
  }
  const cleanPath = filePath.trim()
  if (!fileExists(cleanPath)) {
    return { code: 0, stderr: '' }
  }

  let stderr = ''
  try {
    exec('gofmt', ['-w', cleanPath], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] })
  } catch (err) {
    stderr += String(err?.stderr || err?.message || '')
  }
  try {
    exec('go', ['vet', '.'], {
      cwd: dirname(cleanPath),
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
    })
  } catch (err) {
    stderr += String(err?.stderr || err?.message || '')
  }

  return { code: 0, stderr }
}

function main() {
  const mode = process.argv[2]
  const stdinText = readFileSync(0, 'utf8')
  if (mode === 'pre-edit') {
    const res = evaluatePreEdit(stdinText)
    if (res.stderr) process.stderr.write(res.stderr)
    process.exit(res.code)
  }
  if (mode === 'post-edit') {
    const res = runPostEdit(stdinText)
    if (res.stderr) process.stderr.write(res.stderr)
    process.exit(res.code)
  }
  process.stderr.write(`[claude-hook] Unknown mode: ${mode || '(empty)'}\n`)
  process.exit(1)
}

const isMain =
  Boolean(process.argv[1]) && pathToFileURL(resolve(process.argv[1])).href === import.meta.url
if (isMain) {
  main()
}

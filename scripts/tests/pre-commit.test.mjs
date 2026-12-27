import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readFileSync, writeFileSync } from 'node:fs'
import { rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { after, before, beforeEach, test } from 'node:test'

// Never inherit the real commit's index, object directory, or hooks in the fixture.
const cwd = mkdtempSync(join(tmpdir(), 'kubea-hook-'))
const env = Object.fromEntries(Object.entries(process.env).filter(([key]) => !/^GIT_/i.test(key)))
env.GIT_CONFIG_GLOBAL = join(cwd, '.empty-gitconfig')
env.GIT_CONFIG_NOSYSTEM = '1'
const shell = gitShell()

function gitShell() {
  if (process.platform !== 'win32') return 'sh'
  const result = spawnSync('git', ['var', 'GIT_SHELL_PATH'], { cwd, env, encoding: 'utf8' })
  if (result.status === 0 && result.stdout.trim()) return result.stdout.trim()
  // Older versions of Git for Windows do not expose GIT_SHELL_PATH.
  return join(env.ProgramFiles ?? 'C:/Program Files', 'Git/bin/sh.exe')
}

function git(...args) {
  return execFileSync('git', args, { cwd, env, encoding: 'utf8' })
}

function write(path, text) {
  const file = join(cwd, path)
  mkdirSync(dirname(file), { recursive: true })
  writeFileSync(file, text)
}

// Exercise the actual hook, Git and classifier. Only stub the expensive check commands.
function runHook(failGo = false) {
  const result = spawnSync(shell, ['-s'], {
    cwd,
    env: { ...env, GO_RESULT: failGo ? '7' : '0' },
    encoding: 'utf8',
    input: `
      go() { echo "go $*"; return "$GO_RESULT"; }
      npm() { echo "npm $*"; }
      node() {
        case "$1" in
          *change-scope.mjs) command node "$@" ;;
          *) echo "node $*" ;;
        esac
      }
      . ./.githooks/pre-commit
    `,
  })
  if (result.error) throw result.error
  return result
}

const modules = {
  'service/example.go': [/go vet /, /go build /, /go test /],
  'web/src/测试 文件.ts': [/npm --prefix web run lint/, /npm --prefix web run typecheck/, /npm --prefix web test/],
  'agent-sidecar/src/example.ts': [/npm --prefix agent-sidecar run typecheck/, /npm --prefix agent-sidecar test/],
}

before(() => {
  git('init', '-q', '-b', 'main')
  for (const path of ['.githooks/pre-commit', 'scripts/change-scope.mjs']) {
    write(path, readFileSync(new URL('../../' + path, import.meta.url)))
  }
  for (const path of Object.keys(modules)) write(path, path)
  write('config.yaml', 'fixture')
  write('agent-sidecar/node_modules/typescript/bin/tsc', '')
  git('add', '.')
  git('-c', 'user.name=Test', '-c', 'user.email=test@kubea.local', 'commit', '-qm', 'fixture')
  write('service/example.go', 'unstaged')
  write('web/src/untracked.ts', 'untracked')
})

beforeEach(() => git('read-tree', 'HEAD'))
after(() => rm(cwd, { recursive: true, force: true, maxRetries: 3 }))

for (const path of Object.keys(modules)) {
  test(`pre-commit checks a staged deletion of ${path} in isolation`, () => {
    git('rm', '-q', '--cached', '--', path)
    const { status, stdout, stderr } = runHook()
    assert.equal(status, 0, stderr)
    for (const [other, checks] of Object.entries(modules)) {
      for (const check of checks) {
        if (other === path) assert.match(stdout, check)
        else assert.doesNotMatch(stdout, check)
      }
    }
  })
}

test('pre-commit checks both modules of a staged rename', () => {
  const from = 'web/src/测试 文件.ts'
  const to = 'agent-sidecar/src/moved.ts'
  git('rm', '-q', '--cached', '--', from)
  write(to, from)
  git('add', to)
  assert.match(git('diff', '--cached', '--name-status'), /^R100/)
  const { status, stdout, stderr } = runHook()
  assert.equal(status, 0, stderr)
  assert.match(stdout, /npm --prefix web test/)
  assert.match(stdout, /npm --prefix agent-sidecar test/)
  assert.doesNotMatch(stdout, /go vet /)
})

test('pre-commit allows removal of local config', () => {
  git('rm', '-q', '--cached', '--', 'config.yaml')
  const removal = runHook()
  assert.equal(removal.status, 0, removal.stderr)
  assert.doesNotMatch(removal.stdout, /go vet |npm --prefix/)
})

for (const path of ['config.yaml', 'data/临时 文件.txt']) {
  test(`pre-commit rejects a staged write to ${path} before running any checks`, () => {
    write(path, 'fixture change')
    git('add', path, 'service/example.go')
    const { status, stdout, stderr } = runHook()
    assert.equal(status, 1)
    assert.ok(stderr.includes(path), stderr)
    assert.doesNotMatch(stdout, /go vet /)
  })
}

test('pre-commit runs cross-stack checks on an added runtime skill', () => {
  write('skills/example/SKILL.md', '# Example')
  git('add', 'skills/example/SKILL.md')
  const { status, stdout, stderr } = runHook()
  assert.equal(status, 0, stderr)
  assert.match(stdout, /go test /)
  assert.match(stdout, /node --test .*interactiveToolsContract\.test\.ts/)
  assert.match(stdout, /npm --prefix agent-sidecar test/)
  assert.doesNotMatch(stdout, /npm --prefix web |npm --prefix agent-sidecar run typecheck/)
})

test('pre-commit stops at the first failed check', () => {
  git('add', 'service/example.go')
  const { status, stdout } = runHook(true)
  assert.match(stdout, /go vet /)
  assert.equal(status, 7)
  assert.doesNotMatch(stdout, /go build |go test /)
})

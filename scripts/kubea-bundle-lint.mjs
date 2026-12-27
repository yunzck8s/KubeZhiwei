#!/usr/bin/env node
/**
 * Zero-dependency local validator for KubeZhiwei App Market bundles (Bundle Spec v2).
 * Supports both source directories (with optional --bundle-yaml override) and
 * packaged archives (.tar, .tar.gz, .tgz, .tar.xz), including 1-layer nested .tar.
 */
import { execFileSync } from 'node:child_process'
import { existsSync, lstatSync, readdirSync, readFileSync, statSync } from 'node:fs'
import { basename, dirname, extname, join, posix, relative, resolve } from 'node:path'
import { pathToFileURL } from 'node:url'

const MAX_BUNDLE_FILES = 16384
const MAX_BUNDLE_BYTES = 16 * 1024 * 1024 * 1024 // 16 GiB
const SINGLE_UPLOAD_MAX_BYTES = 512 * 1024 * 1024 // 512 MiB
const SEMVER_RE = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-((?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*)(?:\.(?:0|[1-9]\d*|\d*[a-zA-Z-][0-9a-zA-Z-]*))*))?(?:\+([0-9a-zA-Z-]+(?:\.[0-9a-zA-Z-]+)*))?$/
const DNS_SLUG_RE = /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/
const JUNK_NAMES = new Set(['.xterminal-transfer', '__macosx', '.git', 'tmpcharts', '.ds_store'])
const VALID_KINDS = new Set(['helm', 'stack', 'manifest', 'binary', 'tool_image'])
const VALID_RUNTIMES = new Set(['k8s', 'binary', 'tool_image'])

function stripInlineComment(line) {
  let quote = ''
  for (let i = 0; i < line.length; i++) {
    const ch = line[i]
    if (quote) {
      if (ch === '\\' && quote === '"' && i + 1 < line.length) {
        i++
        continue
      }
      if (ch === quote) quote = ''
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
    } else if (ch === '#' && (i === 0 || /\s/.test(line[i - 1]))) {
      return line.slice(0, i).trimEnd()
    }
  }
  return line.trimEnd()
}

function splitTopLevelComma(inner) {
  const parts = []
  let cur = ''
  let quote = ''
  let depth = 0
  for (let i = 0; i < inner.length; i++) {
    const ch = inner[i]
    if (quote) {
      cur += ch
      if (ch === '\\' && quote === '"' && i + 1 < inner.length) {
        cur += inner[++i]
        continue
      }
      if (ch === quote) quote = ''
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
      cur += ch
    } else if (ch === '[' || ch === '{') {
      depth++
      cur += ch
    } else if (ch === ']' || ch === '}') {
      depth--
      cur += ch
    } else if (ch === ',' && depth === 0) {
      parts.push(cur.trim())
      cur = ''
    } else {
      cur += ch
    }
  }
  if (cur.trim()) parts.push(cur.trim())
  return parts
}

function parseYamlScalar(raw) {
  const s = raw.trim()
  if (s === '' || s === 'null' || s === '~') return null
  if (s === 'true') return true
  if (s === 'false') return false
  if ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'"))) {
    const inner = s.slice(1, -1)
    return s.startsWith('"')
      ? inner.replace(/\\n/g, '\n').replace(/\\"/g, '"').replace(/\\\\/g, '\\')
      : inner.replace(/''/g, "'")
  }
  if (s.startsWith('[') && s.endsWith(']')) {
    const inner = s.slice(1, -1).trim()
    return inner ? splitTopLevelComma(inner).map(parseYamlScalar) : []
  }
  if (s.startsWith('{') && s.endsWith('}')) {
    const inner = s.slice(1, -1).trim()
    const obj = {}
    if (!inner) return obj
    for (const part of splitTopLevelComma(inner)) {
      const idx = findKeyColon(part)
      if (idx > 0) {
        obj[unquoteKey(part.slice(0, idx))] = parseYamlScalar(part.slice(idx + 1))
      }
    }
    return obj
  }
  if (/^-?(?:0|[1-9]\d*)(?:\.\d+)?$/.test(s)) return Number(s)
  return s
}

function findKeyColon(text) {
  let quote = ''
  for (let i = 0; i < text.length; i++) {
    const ch = text[i]
    if (quote) {
      if (ch === '\\' && quote === '"' && i + 1 < text.length) {
        i++
        continue
      }
      if (ch === quote) quote = ''
      continue
    }
    if (ch === '"' || ch === "'") {
      quote = ch
    } else if (ch === ':' && (i + 1 === text.length || /\s/.test(text[i + 1]))) {
      return i
    }
  }
  return -1
}

function unquoteKey(raw) {
  const t = raw.trim()
  if ((t.startsWith('"') && t.endsWith('"')) || (t.startsWith("'") && t.endsWith("'"))) {
    return t.slice(1, -1)
  }
  return t
}

/**
 * Lightweight pure-JS YAML subset parser supporting nested maps, lists of maps,
 * inline arrays/objects, quoted strings, comments, and literal/folded block scalars.
 */
function parseSimpleYaml(text) {
  const rawLines = text.replace(/^\uFEFF/, '').replace(/\r\n/g, '\n').split('\n')
  const lines = []
  for (let i = 0; i < rawLines.length; i++) {
    const raw = rawLines[i]
    const trimmed = raw.trim()
    if (!trimmed || trimmed.startsWith('#') || trimmed === '---' || trimmed === '...') continue
    const indent = raw.match(/^\s*/)[0].length
    lines.push({ indent, text: stripInlineComment(raw.slice(indent)), raw, lineNo: i + 1 })
  }

  let pos = 0

  function consumeBlockScalar(parentIndent, header) {
    const buf = []
    let blockIndent = -1
    while (pos < lines.length) {
      const cur = lines[pos]
      if (cur.indent <= parentIndent) break
      if (blockIndent === -1) blockIndent = cur.indent
      buf.push(cur.raw.slice(Math.min(blockIndent, cur.raw.length)))
      pos++
    }
    return header.startsWith('>') ? buf.join(' ') : buf.join('\n')
  }

  function parseNode(expectedIndent) {
    if (pos >= lines.length) return null
    if (lines[pos].text === '-' || lines[pos].text.startsWith('- ')) {
      return parseSeq(expectedIndent)
    }
    return parseMap(expectedIndent)
  }

  function isSeqLine(idx) {
    return idx < lines.length && (lines[idx].text === '-' || lines[idx].text.startsWith('- '))
  }

  function parseValueBlock(parentIndent, minSeqIndent) {
    if (pos < lines.length && isSeqLine(pos) && lines[pos].indent >= minSeqIndent) {
      return parseSeq(lines[pos].indent)
    }
    if (pos < lines.length && lines[pos].indent > parentIndent) {
      return parseNode(lines[pos].indent)
    }
    return null
  }

  function consumeContinuation(parentIndent, firstVal) {
    const parts = [firstVal]
    while (pos < lines.length && lines[pos].indent > parentIndent) {
      parts.push(lines[pos].text)
      pos++
    }
    return parseYamlScalar(parts.join(' '))
  }

  function parseSeq(seqIndent) {
    const arr = []
    while (pos < lines.length) {
      const cur = lines[pos]
      if (cur.indent !== seqIndent || !isSeqLine(pos)) break
      const rest = cur.text === '-' ? '' : cur.text.slice(2).trim()
      pos++
      if (!rest) {
        arr.push(pos < lines.length && lines[pos].indent > seqIndent ? parseNode(lines[pos].indent) : null)
        continue
      }
      const colonIdx = findKeyColon(rest)
      if (colonIdx > 0) {
        const obj = {}
        const key = unquoteKey(rest.slice(0, colonIdx))
        const valStr = rest.slice(colonIdx + 1).trim()
        const entryIndent = cur.indent + 2
        if (valStr === '|' || valStr === '|-' || valStr === '>' || valStr === '>-') {
          obj[key] = consumeBlockScalar(cur.indent, valStr)
        } else if (valStr !== '') {
          obj[key] = consumeContinuation(entryIndent, valStr)
        } else {
          obj[key] = parseValueBlock(entryIndent, entryIndent)
        }
        if (pos < lines.length && lines[pos].indent >= entryIndent && !isSeqLine(pos)) {
          const extra = parseMap(lines[pos].indent)
          if (extra && typeof extra === 'object' && !Array.isArray(extra)) {
            Object.assign(obj, extra)
          }
        }
        arr.push(obj)
      } else {
        arr.push(consumeContinuation(seqIndent, rest))
      }
    }
    return arr
  }

  function parseMap(mapIndent) {
    const obj = {}
    while (pos < lines.length) {
      const cur = lines[pos]
      if (cur.indent !== mapIndent || isSeqLine(pos)) break
      const colonIdx = findKeyColon(cur.text)
      if (colonIdx <= 0) {
        pos++
        continue
      }
      const key = unquoteKey(cur.text.slice(0, colonIdx))
      const valStr = cur.text.slice(colonIdx + 1).trim()
      pos++
      if (valStr === '|' || valStr === '|-' || valStr === '>' || valStr === '>-') {
        obj[key] = consumeBlockScalar(cur.indent, valStr)
      } else if (valStr !== '') {
        obj[key] = consumeContinuation(cur.indent, valStr)
      } else {
        obj[key] = parseValueBlock(cur.indent, cur.indent)
      }
    }
    return obj
  }

  return lines.length === 0 ? {} : parseNode(lines[0].indent)
}

function parseYamlDocs(text) {
  return text
    .replace(/^\uFEFF/, '')
    .replace(/\r\n/g, '\n')
    .split(/^---\s*$/m)
    .map((chunk) => chunk.trim())
    .filter(Boolean)
    .map((chunk) => parseSimpleYaml(chunk))
    .filter((doc) => doc && typeof doc === 'object' && Object.keys(doc).length > 0)
}

function isTopLevelLifecycleScript(relSlash) {
  const clean = posix.normalize(relSlash.replace(/\\/g, '/').replace(/^\.\//, '')).replace(/^\/+/, '')
  const segs = clean.split('/').filter(Boolean)
  if (segs.length === 0 || segs.length > 2) return false
  if (segs.length === 2 && ['files', 'templates', 'charts', 'crds', 'scripts', 'bin'].includes(segs[0].toLowerCase())) {
    return false
  }
  const base = segs[segs.length - 1].toLowerCase()
  if (!base.endsWith('.sh')) return false
  return (
    base.startsWith('install') ||
    base.startsWith('uninstall') ||
    ['restart.sh', 'status.sh', 'podlist.sh', 'log.sh', 'logs.sh', 'deploy.sh'].includes(base)
  )
}

function formatBytes(bytes) {
  if (bytes >= 1024 ** 3) return `${(bytes / 1024 ** 3).toFixed(2)} GiB`
  if (bytes >= 1024 ** 2) return `${(bytes / 1024 ** 2).toFixed(2)} MiB`
  if (bytes >= 1024) return `${(bytes / 1024).toFixed(1)} KiB`
  return `${bytes} B`
}

function createReporter() {
  const findings = []
  return {
    findings,
    error(code, message, path = '') {
      findings.push({ level: 'ERROR', code, message, path })
    },
    warn(code, message, path = '') {
      findings.push({ level: 'WARN', code, message, path })
    },
    info(code, message, path = '') {
      findings.push({ level: 'INFO', code, message, path })
    },
  }
}

function runTar(args) {
  return execFileSync('tar', args, { encoding: 'utf8', maxBuffer: 64 * 1024 * 1024 })
}

function inspectArchiveTarEntries(archivePath) {
  const lower = archivePath.toLowerCase()
  const flag = lower.endsWith('.tar.gz') || lower.endsWith('.tgz') ? '-tzf' : lower.endsWith('.tar.xz') || lower.endsWith('.txz') ? '-tJf' : '-tf'
  const out = runTar([flag, archivePath])
  return out
    .replace(/\r\n/g, '\n')
    .split('\n')
    .map((l) => l.trim())
    .filter(Boolean)
}

function sanitizeRelEntry(raw, rep) {
  if (raw.includes('\0')) {
    rep.error('PATH_NULL_BYTE', '归档条目包含非法空字节', raw)
    return null
  }
  const slash = raw.replace(/\\/g, '/')
  if (slash.startsWith('/') || /^[a-zA-Z]:/.test(slash)) {
    rep.error('PATH_ABSOLUTE', '禁止绝对路径条目', raw)
    return null
  }
  const trimmed = slash.replace(/^\.\//, '')
  const segs = trimmed.split('/')
  if (segs.includes('..')) {
    rep.error('PATH_TRAVERSAL', '禁止 .. 目录穿越条目', raw)
    return null
  }
  return trimmed.replace(/\/+$/, '') || '.'
}

function checkArchive(archivePath, rep) {
  const st = statSync(archivePath)
  const summary = {
    mode: 'archive',
    target: archivePath,
    archive_size: st.size,
    upload_channel: st.size > SINGLE_UPLOAD_MAX_BYTES ? 'chunked (>512 MiB)' : st.size > 50 * 1024 * 1024 ? 'chunked_recommended (>50 MiB)' : 'single_upload',
    entries: 0,
    nested_tar_layers: 0,
    charts: [],
    image_tars: [],
  }
  rep.info(
    'ARCHIVE_SIZE',
    `归档体积 ${formatBytes(st.size)}，建议上传通道：${summary.upload_channel}`,
    basename(archivePath),
  )

  let rawEntries
  try {
    rawEntries = inspectArchiveTarEntries(archivePath)
  } catch (err) {
    rep.error('ARCHIVE_READ_FAILED', `无法读取归档索引: ${err.message}`, archivePath)
    return summary
  }

  summary.entries = rawEntries.length
  if (rawEntries.length > MAX_BUNDLE_FILES) {
    rep.error('TOO_MANY_FILES', `归档条目数 (${rawEntries.length}) 超出上限 (${MAX_BUNDLE_FILES})`, archivePath)
  }

  const cleaned = []
  for (const raw of rawEntries) {
    const c = sanitizeRelEntry(raw, rep)
    if (c && c !== '.') cleaned.push(c)
  }

  // Detect 1-layer nested archive wrapping (e.g. vmks.tar.gz -> vmks.tar or vmks-1.0.0/vmks-1.0.0-amd64.tar.gz + .sha256)
  const topSegments = new Set(cleaned.map((e) => e.split('/')[0]))
  const rootPrefix = topSegments.size === 1 && cleaned.some((e) => e.includes('/')) ? `${[...topSegments][0]}/` : ''
  const stripRoot = (p) => (rootPrefix && p.startsWith(rootPrefix) ? p.slice(rootPrefix.length) : p)
  const rootFiles = cleaned.map((e) => stripRoot(e)).filter(Boolean)
  const isWrapperChecksumOrNote = (p) =>
    /\.(sha256|sha256sum|md5|md5sum|asc|sig)$/i.test(p) ||
    /^(sha256sums|md5sums|checksums)(\.txt)?$/i.test(p) ||
    /^(readme(\.(md|txt))?|changelog\.md|license(\.(md|txt))?)$/i.test(p)
  const isArchiveFile = (p) => /\.(tar|tar\.gz|tgz|tar\.xz|txz)$/i.test(p)
  if (
    rootFiles.length >= 1 &&
    rootFiles.every((f) => !f.includes('/')) &&
    rootFiles.filter((f) => isArchiveFile(f)).length === 1 &&
    rootFiles.every((f) => isArchiveFile(f) || isWrapperChecksumOrNote(f))
  ) {
    const nestedFile = rootFiles.find((f) => isArchiveFile(f))
    summary.nested_tar_layers = 1
    rep.info(
      'NESTED_TAR_1_LAYER',
      `检测到合法的 1 层嵌套归档 (${nestedFile})；对源目录执行 lint 可获得深度 Chart/镜像/YAML 校验`,
      nestedFile,
    )
    return summary
  }

  let hasBundleYaml = false
  for (const entry of cleaned) {
    const rel = stripRoot(entry)
    if (!rel) continue
    const lowerSegs = rel.toLowerCase().split('/')
    if (lowerSegs.some((s) => JUNK_NAMES.has(s) || s.startsWith('._'))) {
      rep.error('JUNK_ENTRY', `发现应清理的打包残留目录或文件: ${rel}`, rel)
    }
    if (isTopLevelLifecycleScript(rel)) {
      rep.warn('LIFECYCLE_SCRIPT_IGNORED', `顶层运维脚本 ${rel} 将被 KubeZhiwei 忽略且永不执行`, rel)
    }
    const lowerRel = rel.toLowerCase()
    if (lowerRel === 'bundle.yaml' || lowerRel === 'bundle.yml' || lowerRel === 'bundle.json') {
      hasBundleYaml = true
    } else if (/^[^/]+\/chart\.yaml$/i.test(rel) || lowerRel === 'chart.yaml' || /^charts\/[^/]+\/chart\.yaml$/i.test(rel)) {
      summary.charts.push(dirname(rel) === '.' ? '.' : dirname(rel))
    } else if (/^images\/.+\.(tar|tar\.gz|tgz)$/i.test(rel)) {
      summary.image_tars.push(rel)
    }
    if (lowerRel.endsWith('.tar') && !lowerRel.startsWith('images/')) {
      rep.warn('UNEXPECTED_TAR_OUTSIDE_IMAGES', `在 images/ 之外发现 .tar 文件: ${rel}`, rel)
    }
  }

  if (!hasBundleYaml) {
    if (summary.charts.length > 1) {
      rep.warn(
        'MISSING_BUNDLE_YAML_STACK',
        `发现 ${summary.charts.length} 个 Chart 但缺少根目录 bundle.yaml（多组件套装需通过 bundle.yaml 声明 kind: stack）`,
      )
    } else {
      rep.info('NO_BUNDLE_YAML', '归档根目录未发现 bundle.yaml（单应用按兼容模式识别）')
    }
  }
  return summary
}

function walkDirectory(rootDir, rep) {
  const state = { files: [], totalBytes: 0, chartDirs: [], junkHits: [] }

  function walk(absDir, relPrefix) {
    const entries = readdirSync(absDir, { withFileTypes: true }).sort((a, b) => (a.name < b.name ? -1 : 1))
    for (const ent of entries) {
      const abs = join(absDir, ent.name)
      const rel = relPrefix ? `${relPrefix}/${ent.name}` : ent.name
      const lst = lstatSync(abs)
      if (lst.isSymbolicLink()) {
        rep.error('SYMLINK_FORBIDDEN', `禁止符号链接: ${rel}`, rel)
        continue
      }
      const lower = ent.name.toLowerCase()
      if (JUNK_NAMES.has(lower) || lower.startsWith('._')) {
        state.junkHits.push(rel)
        rep.error('JUNK_ENTRY', `发现应剔除的打包残留目录或文件: ${rel}`, rel)
        if (ent.isDirectory()) continue
      }
      if (ent.isDirectory()) {
        walk(abs, rel)
      } else if (ent.isFile()) {
        state.files.push({ rel, abs, size: lst.size })
        state.totalBytes += lst.size
        if (ent.name === 'Chart.yaml' && !rel.includes('/charts/')) {
          state.chartDirs.push(relPrefix || '.')
        }
        if (isTopLevelLifecycleScript(rel)) {
          rep.warn('LIFECYCLE_SCRIPT_IGNORED', `顶层运维脚本 ${rel} 将被 KubeZhiwei 忽略且永不执行，编排逻辑须声明在 bundle.yaml`, rel)
        }
      }
    }
  }

  walk(rootDir, '')
  if (state.files.length > MAX_BUNDLE_FILES) {
    rep.error('TOO_MANY_FILES', `文件总数量 (${state.files.length}) 超出上限 (${MAX_BUNDLE_FILES})`, rootDir)
  }
  if (state.totalBytes > MAX_BUNDLE_BYTES) {
    rep.error('BUNDLE_TOO_LARGE', `未压缩总大小 (${formatBytes(state.totalBytes)}) 超出上限 (16 GiB)`, rootDir)
  }
  return state
}

function loadBundleManifest(rootDir, overridePath, rep) {
  const candidates = overridePath
    ? [resolve(overridePath)]
    : ['bundle.yaml', 'bundle.yml', 'bundle.json'].map((f) => join(rootDir, f))

  for (const p of candidates) {
    if (!existsSync(p)) continue
    try {
      const raw = readFileSync(p, 'utf8')
      const parsed = p.toLowerCase().endsWith('.json') ? JSON.parse(raw) : parseSimpleYaml(raw)
      return { path: p, data: parsed }
    } catch (err) {
      rep.error('BUNDLE_MANIFEST_PARSE', `解析清单失败: ${err.message}`, p)
      return { path: p, data: null }
    }
  }
  if (overridePath) {
    rep.error('BUNDLE_YAML_NOT_FOUND', `指定的 --bundle-yaml 文件不存在: ${overridePath}`, overridePath)
  }
  return null
}

function validateChartDir(rootDir, relChartPath, isStackSubchart, rep) {
  const absChart = join(rootDir, relChartPath)
  const chartYamlPath = join(absChart, 'Chart.yaml')
  if (!existsSync(chartYamlPath)) {
    rep.error('CHART_YAML_MISSING', `Chart 目录下缺少 Chart.yaml: ${relChartPath}`, relChartPath)
    return
  }
  let meta
  try {
    meta = parseSimpleYaml(readFileSync(chartYamlPath, 'utf8'))
  } catch (err) {
    rep.error('CHART_YAML_INVALID', `Chart.yaml 解析失败: ${err.message}`, relChartPath)
    return
  }
  const name = String(meta?.name ?? '').trim()
  const ver = String(meta?.version ?? '').trim()
  const appVer = String(meta?.appVersion ?? '').trim()
  if (!name || !ver || !appVer) {
    rep.error('CHART_METADATA_INCOMPLETE', `Chart.yaml 缺少必填字段 (name/version/appVersion): ${relChartPath}`, relChartPath)
  } else if (!SEMVER_RE.test(ver)) {
    if (isStackSubchart && ver.startsWith('v') && SEMVER_RE.test(ver.slice(1))) {
      rep.info('SUBCHART_V_PREFIX', `子 Chart ${relChartPath} 版本含前导 v (${ver})，Stack 模式下允许并自动归一化`, relChartPath)
    } else {
      rep.error('CHART_INVALID_SEMVER', `Chart.yaml version (${ver}) 不是合法 SemVer 2.0`, relChartPath)
    }
  }

  const subChartsDir = join(absChart, 'charts')
  if (existsSync(subChartsDir) && statSync(subChartsDir).isDirectory()) {
    const entries = readdirSync(subChartsDir, { withFileTypes: true })
    const dirNames = new Set()
    for (const e of entries) {
      if (e.name.toLowerCase() === 'tmpcharts') {
        rep.error('TMPCHARTS_PRESENT', `存在未清理的 tmpcharts 目录: ${relChartPath}/charts/tmpcharts`, relChartPath)
      }
      if (e.isDirectory() && !e.name.startsWith('.')) dirNames.add(e.name.toLowerCase())
    }
    for (const e of entries) {
      if (e.isFile() && e.name.toLowerCase().endsWith('.tgz')) {
        const stem = e.name.toLowerCase().replace(/\.tgz$/, '')
        for (const dn of dirNames) {
          if (stem === dn || stem.startsWith(`${dn}-`)) {
            rep.error('DUPLICATE_SUBCHART', `子 Chart 同时存在解压目录与 .tgz 归档 (${dn} vs ${e.name})`, `${relChartPath}/charts`)
          }
        }
      }
    }
  }
}

function inspectImageTars(rootDir, files, rep) {
  const imageFiles = files.filter((f) => f.rel.toLowerCase().startsWith('images/') && /\.(tar|tar\.gz|tgz)$/i.test(f.rel))
  const seenTagLocation = new Map()
  const summary = { tar_count: imageFiles.length, image_count: 0, total_bytes: 0, latest_tags: [] }

  for (const imgFile of imageFiles) {
    summary.total_bytes += imgFile.size
    let manifestJson = ''
    let indexJson = ''
    try {
      const entries = inspectArchiveTarEntries(imgFile.abs)
      const manifestEntry = entries.find((e) => e.replace(/^\.\//, '') === 'manifest.json')
      if (manifestEntry) {
        manifestJson = runTar(['-xOf', imgFile.abs, manifestEntry])
      } else {
        const idxEntry = entries.find((e) => e.replace(/^\.\//, '') === 'index.json')
        if (idxEntry) indexJson = runTar(['-xOf', imgFile.abs, idxEntry])
      }
    } catch (err) {
      rep.error('IMAGE_TAR_UNREADABLE', `读取镜像归档 ${imgFile.rel} 失败: ${err.message}`, imgFile.rel)
      continue
    }

    const tagsInTar = []
    if (manifestJson) {
      try {
        const arr = JSON.parse(manifestJson)
        if (!Array.isArray(arr) || arr.length === 0) {
          rep.error('IMAGE_MANIFEST_EMPTY', `镜像归档 manifest.json 为空: ${imgFile.rel}`, imgFile.rel)
          continue
        }
        for (const item of arr) {
          const rts = Array.isArray(item.RepoTags) ? item.RepoTags.filter(Boolean) : []
          if (rts.length === 0) {
            rep.error('IMAGE_MISSING_REPOTAG', `镜像归档 ${imgFile.rel} 存在无 RepoTags 的 <none> 条目`, imgFile.rel)
          } else {
            tagsInTar.push(...rts)
          }
        }
      } catch (err) {
        rep.error('IMAGE_MANIFEST_INVALID', `解析 ${imgFile.rel} manifest.json 失败: ${err.message}`, imgFile.rel)
      }
    } else if (indexJson) {
      try {
        const idx = JSON.parse(indexJson)
        for (const m of idx.manifests ?? []) {
          const ref = m?.annotations?.['io.containerd.image.name'] || m?.annotations?.['org.opencontainers.image.ref.name']
          if (!ref) {
            rep.error('IMAGE_OCI_MISSING_REF', `OCI 镜像归档 ${imgFile.rel} 缺少镜像名称注解`, imgFile.rel)
          } else {
            tagsInTar.push(ref)
          }
        }
      } catch (err) {
        rep.error('IMAGE_INDEX_INVALID', `解析 ${imgFile.rel} index.json 失败: ${err.message}`, imgFile.rel)
      }
    } else {
      rep.error('IMAGE_FORMAT_UNSUPPORTED', `镜像归档 ${imgFile.rel} 既无 manifest.json 也无 index.json`, imgFile.rel)
    }

    for (const tag of tagsInTar) {
      summary.image_count++
      const tagPart = tag.includes(':') ? tag.slice(tag.lastIndexOf(':') + 1) : ''
      if (tagPart.toLowerCase() === 'latest') {
        summary.latest_tags.push(tag)
        rep.warn('IMAGE_LATEST_TAG', `发现 :latest 镜像标签 (${tag})，建议固定显式版本号以兼容 IfNotPresent 与防 409 冲突`, imgFile.rel)
      }
      if (seenTagLocation.has(tag)) {
        rep.warn('IMAGE_DUPLICATE_TAG', `镜像 ${tag} 在多个 tar 中重复出现 (${seenTagLocation.get(tag)} 与 ${imgFile.rel})`, imgFile.rel)
      } else {
        seenTagLocation.set(tag, imgFile.rel)
      }
    }
  }
  return summary
}

function validateKustomizeDirs(rootDir, bundleData, rep) {
  const dirsToCheck = new Map()
  if (Array.isArray(bundleData?.steps)) {
    for (const st of bundleData.steps) {
      if (st?.type === 'kustomize' && st.path) {
        dirsToCheck.set(String(st.path).replace(/^\.\//, ''), st)
      }
    }
  }
  const kustomizeBase = join(rootDir, 'kustomize')
  if (existsSync(kustomizeBase) && statSync(kustomizeBase).isDirectory()) {
    for (const e of readdirSync(kustomizeBase, { withFileTypes: true })) {
      if (e.isDirectory() && !e.name.startsWith('.')) {
        const rel = `kustomize/${e.name}`
        if (!dirsToCheck.has(rel)) dirsToCheck.set(rel, null)
      }
    }
  }

  for (const [relDir, step] of dirsToCheck) {
    const absDir = join(rootDir, relDir)
    if (!existsSync(absDir) || !statSync(absDir).isDirectory()) continue
    const hasKust = existsSync(join(absDir, 'kustomization.yaml')) || existsSync(join(absDir, 'kustomization.yml'))
    const yamlFiles = readdirSync(absDir).filter((f) => /\.(ya?ml)$/i.test(f) && !/^kustomization\.ya?ml$/i.test(f))

    if (!hasKust) {
      rep.error('KUSTOMIZATION_MISSING', `Kustomize 目录 ${relDir} 缺少 kustomization.yaml`, relDir)
    }

    const resMap = new Map()
    for (const yf of yamlFiles) {
      const content = readFileSync(join(absDir, yf), 'utf8')
      if (/\bip\s*:\s*masterip\b/i.test(content)) {
        rep.warn(
          'HARDCODED_MASTERIP',
          `${relDir}/${yf} 仍包含硬编码占位符 ip: masterip，建议改为 \${MASTER_IP} 并通过 template_vars 注入`,
          `${relDir}/${yf}`,
        )
      }
      if (!hasKust) {
        for (const doc of parseYamlDocs(content)) {
          const kind = doc?.kind
          const name = doc?.metadata?.name
          const ns = doc?.metadata?.namespace || ''
          if (kind && name) {
            const key = `${kind}|${ns}|${name}`
            if (resMap.has(key)) {
              rep.error(
                'KUSTOMIZE_DUPLICATE_RESOURCE',
                `${relDir} 缺少 kustomization.yaml 且存在重复资源 ${kind}/${name}（${resMap.get(key)} 与 ${yf}）`,
                relDir,
              )
            } else {
              resMap.set(key, yf)
            }
          }
        }
      }
    }

    if (step?.template_vars && typeof step.template_vars === 'object') {
      const joined = yamlFiles.map((yf) => readFileSync(join(absDir, yf), 'utf8')).join('\n')
      for (const varName of Object.keys(step.template_vars)) {
        if (!joined.includes(`\${${varName}}`)) {
          rep.warn(
            'TEMPLATE_VAR_UNUSED',
            `步骤 ${step.id} 声明了 template_vars.${varName}，但 ${relDir} 中尚未引用 \${${varName}}`,
            relDir,
          )
        }
      }
    }
  }
}

function validateStackSteps(rootDir, data, rep) {
  const steps = data.steps
  if (!Array.isArray(steps) || steps.length === 0) {
    rep.error('STACK_STEPS_EMPTY', 'kind: stack 必须声明非空 steps 编排列表', 'bundle.yaml')
    return
  }
  const byId = new Map()
  for (const s of steps) {
    const id = String(s?.id ?? '').trim()
    if (!id) {
      rep.error('STEP_ID_MISSING', 'steps 中存在缺少 id 的步骤', 'bundle.yaml')
      continue
    }
    if (byId.has(id)) {
      rep.error('STEP_ID_DUPLICATE', `steps 中存在重复步骤 id: ${id}`, 'bundle.yaml')
    }
    byId.set(id, s)

    const sType = String(s?.type ?? '').trim()
    if (!['helm', 'kustomize', 'manifest'].includes(sType)) {
      rep.error('STEP_TYPE_INVALID', `步骤 ${id} 的 type (${sType}) 必须为 helm/kustomize/manifest`, 'bundle.yaml')
    }
    if (sType === 'helm') {
      const cp = String(s?.chart_path ?? '').trim()
      if (!cp) {
        rep.error('STEP_CHART_PATH_MISSING', `Helm 步骤 ${id} 缺少 chart_path`, 'bundle.yaml')
      } else if (!existsSync(join(rootDir, cp))) {
        rep.error('STEP_CHART_NOT_FOUND', `步骤 ${id} 指定的 chart_path 不存在: ${cp}`, cp)
      } else {
        validateChartDir(rootDir, cp, true, rep)
      }
    } else if (sType === 'kustomize' || sType === 'manifest') {
      const sp = String(s?.path ?? '').trim()
      if (!sp) {
        rep.error('STEP_PATH_MISSING', `步骤 ${id} 缺少 path`, 'bundle.yaml')
      } else if (!existsSync(join(rootDir, sp))) {
        rep.error('STEP_PATH_NOT_FOUND', `步骤 ${id} 指定的 path 不存在: ${sp}`, sp)
      }
    }
  }

  for (const [id, s] of byId) {
    for (const dep of Array.isArray(s.depends_on) ? s.depends_on : []) {
      if (!byId.has(dep)) {
        rep.error('STEP_DEP_UNKNOWN', `步骤 ${id} 依赖不存在的前置步骤: ${dep}`, 'bundle.yaml')
      }
    }
  }

  // DFS cycle detection
  const color = new Map()
  function dfs(id, trail) {
    const c = color.get(id)
    if (c === 1) {
      rep.error('STEP_DEP_CYCLE', `steps.depends_on 存在环形依赖: ${[...trail, id].join(' -> ')}`, 'bundle.yaml')
      return
    }
    if (c === 2) return
    color.set(id, 1)
    const deps = Array.isArray(byId.get(id)?.depends_on) ? byId.get(id).depends_on : []
    for (const dep of deps) {
      if (byId.has(dep)) dfs(dep, [...trail, id])
    }
    color.set(id, 2)
  }
  for (const id of byId.keys()) dfs(id, [])
}

function validateBundleManifest(rootDir, manifest, dirState, rep) {
  const { data, path: mPath } = manifest
  const relLabel = relative(rootDir, mPath).startsWith('..') ? mPath : relative(rootDir, mPath)
  if (!data || typeof data !== 'object') {
    rep.error('BUNDLE_MANIFEST_INVALID', 'bundle.yaml 根节点必须为对象', relLabel)
    return
  }
  const sv = String(data.schema_version ?? '').trim()
  if (!['2.0', '2', '1.1', '1.0', '1'].includes(sv)) {
    rep.error('SCHEMA_VERSION_INVALID', `不支持的 schema_version: ${sv || '<empty>'}`, relLabel)
  }
  const kind = String(data.kind ?? 'helm').trim()
  if (!VALID_KINDS.has(kind)) {
    rep.error('KIND_INVALID', `不支持的 kind: ${kind}`, relLabel)
  }
  const rt = String(data.runtime_type ?? 'k8s').trim()
  if (!VALID_RUNTIMES.has(rt)) {
    rep.error('RUNTIME_TYPE_INVALID', `不支持的 runtime_type: ${rt}`, relLabel)
  }
  const meta = data.metadata || {}
  const slug = String(meta.app_slug ?? '').trim()
  const ver = String(meta.version ?? '').trim()
  const appVer = String(meta.app_version ?? '').trim()
  if (!slug || !DNS_SLUG_RE.test(slug)) {
    rep.error('METADATA_SLUG_INVALID', `metadata.app_slug (${slug || '<empty>'}) 必须为小写 DNS 标识`, relLabel)
  }
  if (!ver || !SEMVER_RE.test(ver)) {
    rep.error('METADATA_VERSION_INVALID', `metadata.version (${ver || '<empty>'}) 必须为严格 SemVer 2.0（不含 v 前缀）`, relLabel)
  }
  if (!appVer) {
    rep.error('METADATA_APP_VERSION_MISSING', 'metadata.app_version 不能为空', relLabel)
  }

  for (const archItem of Array.isArray(data.images?.archives) ? data.images.archives : []) {
    const f = String(archItem?.file ?? '').trim()
    if (f && !existsSync(join(rootDir, f))) {
      rep.error('DECLARED_IMAGE_TAR_MISSING', `bundle.yaml 声明的镜像归档不存在: ${f}`, f)
    }
  }

  if (kind === 'stack') {
    validateStackSteps(rootDir, data, rep)
  } else if (kind === 'helm') {
    for (const c of dirState.chartDirs) {
      validateChartDir(rootDir, c, false, rep)
    }
  }
}

function checkDirectory(rootDir, bundleYamlOverride, rep) {
  const dirState = walkDirectory(rootDir, rep)
  const manifest = loadBundleManifest(rootDir, bundleYamlOverride, rep)
  const imageSummary = inspectImageTars(rootDir, dirState.files, rep)

  if (manifest?.data) {
    validateBundleManifest(rootDir, manifest, dirState, rep)
  } else {
    if (dirState.chartDirs.length > 1) {
      rep.warn(
        'MISSING_BUNDLE_YAML_STACK',
        `检测到 ${dirState.chartDirs.length} 个独立 Chart 目录 (${dirState.chartDirs.join(', ')}) 且无 bundle.yaml；多组件套装需新增 bundle.yaml (kind: stack)`,
      )
    }
    for (const c of dirState.chartDirs) {
      validateChartDir(rootDir, c, dirState.chartDirs.length > 1, rep)
    }
  }
  validateKustomizeDirs(rootDir, manifest?.data, rep)

  return {
    mode: 'directory',
    target: rootDir,
    bundle_yaml: manifest?.path || null,
    kind: manifest?.data?.kind || (dirState.chartDirs.length > 1 ? 'unclassified_multi_chart' : 'helm'),
    file_count: dirState.files.length,
    uncompressed_bytes: dirState.totalBytes,
    chart_count: dirState.chartDirs.length,
    step_count: Array.isArray(manifest?.data?.steps) ? manifest.data.steps.length : 0,
    images: imageSummary,
  }
}

function printHumanReport(summary, rep) {
  console.log(`=== KubeZhiwei Bundle Lint (${summary.mode}) ===`)
  console.log(`Target: ${summary.target}`)
  if (summary.mode === 'directory') {
    console.log(
      `Kind: ${summary.kind} | Files: ${summary.file_count} (${formatBytes(summary.uncompressed_bytes)}) | Charts: ${summary.chart_count} | Steps: ${summary.step_count} | Images: ${summary.images.image_count} in ${summary.images.tar_count} tar(s) (${formatBytes(summary.images.total_bytes)})`,
    )
  } else {
    console.log(
      `Size: ${formatBytes(summary.archive_size)} | Entries: ${summary.entries} | Nested tar layers: ${summary.nested_tar_layers} | Charts: ${summary.charts.length} | Image tars: ${summary.image_tars.length}`,
    )
  }
  for (const f of rep.findings) {
    const loc = f.path ? ` [${f.path}]` : ''
    console.log(`[${f.level}] ${f.code}: ${f.message}${loc}`)
  }
  const counts = {
    ERROR: rep.findings.filter((x) => x.level === 'ERROR').length,
    WARN: rep.findings.filter((x) => x.level === 'WARN').length,
    INFO: rep.findings.filter((x) => x.level === 'INFO').length,
  }
  console.log(`Summary: ${counts.ERROR} error(s), ${counts.WARN} warning(s), ${counts.INFO} info(s).`)
}

function parseCliArgs(argv) {
  const opts = { target: '', bundleYaml: '', json: false, strict: false, help: false }
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i]
    if (a === '--json') opts.json = true
    else if (a === '--strict') opts.strict = true
    else if (a === '--help' || a === '-h') opts.help = true
    else if (a === '--bundle-yaml') opts.bundleYaml = argv[++i] || ''
    else if (!a.startsWith('-') && !opts.target) opts.target = a
    else {
      console.error(`Unknown argument: ${a}`)
      process.exit(2)
    }
  }
  return opts
}

function main() {
  const opts = parseCliArgs(process.argv.slice(2))
  if (opts.help || !opts.target) {
    console.log('Usage: node scripts/kubea-bundle-lint.mjs <bundle-dir-or-archive> [--bundle-yaml <path>] [--json] [--strict]')
    process.exit(opts.help ? 0 : 2)
  }
  const targetAbs = resolve(opts.target)
  if (!existsSync(targetAbs)) {
    console.error(`Target does not exist: ${targetAbs}`)
    process.exit(2)
  }

  const rep = createReporter()
  const st = statSync(targetAbs)
  const summary = st.isDirectory()
    ? checkDirectory(targetAbs, opts.bundleYaml, rep)
    : checkArchive(targetAbs, rep)

  const errCount = rep.findings.filter((x) => x.level === 'ERROR').length
  const warnCount = rep.findings.filter((x) => x.level === 'WARN').length
  const ok = errCount === 0 && (!opts.strict || warnCount === 0)

  if (opts.json) {
    console.log(JSON.stringify({ ok, summary, findings: rep.findings }, null, 2))
  } else {
    printHumanReport(summary, rep)
  }
  process.exit(ok ? 0 : 1)
}

const isMain = Boolean(process.argv[1]) && pathToFileURL(resolve(process.argv[1])).href === import.meta.url
if (isMain) {
  main()
}

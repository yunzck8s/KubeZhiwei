import test from 'node:test'
import assert from 'node:assert/strict'
import { readdirSync, readFileSync, statSync } from 'node:fs'
import { join } from 'node:path'
import { ACCENT_THEME_META, isAccentTheme } from '../src/theme.ts'

function walkFiles(dir: string, exts: Set<string>, out: string[] = []): string[] {
  for (const name of readdirSync(dir)) {
    const full = join(dir, name)
    const st = statSync(full)
    if (st.isDirectory()) {
      walkFiles(full, exts, out)
    } else if (exts.has(name.slice(name.lastIndexOf('.')))) {
      out.push(full)
    }
  }
  return out
}

test('every var(--cds-*) without fallback in web/src is defined in web/src/styles/', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const cssFiles = walkFiles(join(srcRoot, 'styles'), new Set(['.css']))
  const defined = new Set<string>()
  for (const f of cssFiles) {
    const css = readFileSync(f, 'utf8')
    for (const m of css.matchAll(/(--cds-[a-zA-Z0-9_-]+)\s*:/g)) {
      defined.add(m[1])
    }
  }

  assert.ok(defined.has('--cds-tint-info'), '--cds-tint-info must be defined in tokens.css')
  assert.ok(defined.has('--cds-tint-error'), '--cds-tint-error must be defined in tokens.css')

  const codeFiles = walkFiles(srcRoot, new Set(['.ts', '.tsx', '.css']))
  const missing: string[] = []
  for (const f of codeFiles) {
    const content = readFileSync(f, 'utf8')
    // Match var(--cds-foo) with no comma fallback (exclude test comments/strings if any aren't CSS vars)
    for (const m of content.matchAll(/var\((--cds-[a-zA-Z0-9_-]+)\s*\)/g)) {
      const tok = m[1]
      if (!defined.has(tok)) {
        missing.push(`${f}: ${tok}`)
      }
    }
  }
  assert.deepEqual(missing, [], `undefined --cds-* tokens without fallback:\n${missing.join('\n')}`)
})

test('all routed top-level views in App.tsx include cds-page-enter', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const appTsx = readFileSync(join(srcRoot, 'App.tsx'), 'utf8')
  const viewFiles = new Set<string>()
  for (const m of appTsx.matchAll(/from '\.\/views\/([^']+)'|import\('\.\/views\/([^']+)'\)/g)) {
    viewFiles.add(`${m[1] || m[2]}.tsx`)
  }
  assert.ok(viewFiles.size >= 25, `expected >= 25 routed views in App.tsx, got ${viewFiles.size}`)

  const missingEnter: string[] = []
  for (const vf of viewFiles) {
    const full = join(srcRoot, 'views', vf)
    const content = readFileSync(full, 'utf8')
    if (!content.includes('cds-page-enter')) {
      missingEnter.push(vf)
    }
  }
  assert.deepEqual(missingEnter, [], `routed views missing cds-page-enter: ${missingEnter.join(', ')}`)
})

function extractJsxTagOpenings(source: string, tagName: string): string[] {
  const tags: string[] = []
  const marker = `<${tagName}`
  let idx = 0
  while ((idx = source.indexOf(marker, idx)) !== -1) {
    const nextChar = source[idx + marker.length] ?? ''
    if (!/[\s/>]/.test(nextChar)) {
      idx += marker.length
      continue
    }
    let cursor = idx + marker.length
    let braceDepth = 0
    let quote: string | null = null
    while (cursor < source.length) {
      const ch = source[cursor]
      if (quote) {
        if (ch === '\\') {
          cursor += 2
          continue
        }
        if (ch === quote) quote = null
      } else if (ch === '"' || ch === "'" || ch === '`') {
        quote = ch
      } else if (ch === '{') {
        braceDepth++
      } else if (ch === '}') {
        braceDepth = Math.max(0, braceDepth - 1)
      } else if (braceDepth === 0 && ch === '>') {
        tags.push(source.slice(idx, cursor + 1))
        idx = cursor + 1
        break
      }
      cursor++
    }
    if (cursor >= source.length) break
  }
  return tags
}

test('embedded <Markdown> inside closed/inset containers passes embeddedSurface', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const embeddedHosts = [
    'components/ai/ArtifactPanel.tsx',
    'components/ai/McpToolDecisionCard.tsx',
    'components/ai/TurnProcessTimeline.tsx',
    'components/ai/ThinkingAccordion.tsx',
    'views/alerts/AlertInspector.tsx',
    'views/alerts/ReportInspector.tsx',
    'views/grafana/GrafanaPanelCard.tsx',
  ]
  const missing: string[] = []
  for (const rel of embeddedHosts) {
    const content = readFileSync(join(srcRoot, rel), 'utf8')
      .replace(/\/\*[\s\S]*?\*\//g, '')
      .replace(/^\s*\/\/.*$/gm, '')
    for (const tag of extractJsxTagOpenings(content, 'Markdown')) {
      if (!/\bembeddedSurface\b/.test(tag)) {
        missing.push(`${rel}: ${tag.replace(/\s+/g, ' ').slice(0, 100)}`)
      }
    }
  }
  assert.deepEqual(missing, [], `embedded <Markdown> missing embeddedSurface:\n${missing.join('\n')}`)
})

test('tokens.css defines --cds-interact and --cds-input-border without calc(16 / 17) subpixel formula', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const tokensCss = readFileSync(join(srcRoot, 'styles', 'tokens.css'), 'utf8')
  const interactMatches = [...tokensCss.matchAll(/--cds-interact\s*:/g)]
  const inputBorderMatches = [...tokensCss.matchAll(/--cds-input-border\s*:/g)]
  assert.ok(interactMatches.length >= 2, '--cds-interact must be defined for both light and dark modes in tokens.css')
  assert.ok(inputBorderMatches.length >= 2, '--cds-input-border must be defined for both light and dark modes in tokens.css')
  assert.doesNotMatch(tokensCss, /calc\(\s*16\s*\/\s*17/, 'tokens.css must not use calc(16 / 17) subpixel scaling')
})

test('every static route in nav.tsx allModules binds a unique icon component', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const navTsx = readFileSync(join(srcRoot, 'components', 'layout', 'nav.tsx'), 'utf8')
  const start = navTsx.indexOf('const allModules')
  const end = navTsx.indexOf('export const navModules')
  assert.ok(start !== -1 && end !== -1 && end > start, 'unable to locate allModules block in nav.tsx')

  const block = navTsx.slice(start, end)
  const allRoutes = [...block.matchAll(/\bto:\s*'([^']+)'/g)]
  const routeEntries = [...block.matchAll(/to:\s*'([^']+)'[^}]*?icon:\s*<([A-Za-z0-9_]+)[\s/>]/g)]
  assert.ok(routeEntries.length >= 32, `expected >= 32 static routes in allModules, got ${routeEntries.length}`)
  assert.equal(routeEntries.length, allRoutes.length, 'every static route in allModules must declare an icon JSX component')

  const seenIcons = new Map<string, string>()
  const duplicates: string[] = []
  for (const m of routeEntries) {
    const route = m[1]
    const iconName = m[2]
    const prevRoute = seenIcons.get(iconName)
    if (prevRoute) {
      duplicates.push(`${iconName}: ${prevRoute} vs ${route}`)
    } else {
      seenIcons.set(iconName, route)
    }
  }
  assert.deepEqual(duplicates, [], `duplicate route icons in nav.tsx:\n${duplicates.join('\n')}`)
})

test('tokens.css defines primary CTA and pill shadow tokens in both modes and uses anti-halation #E8EDF5 in dark mode', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const tokensCss = readFileSync(join(srcRoot, 'styles', 'tokens.css'), 'utf8')
  const darkMarker = tokensCss.indexOf('[data-mode="dark"]')
  assert.ok(darkMarker !== -1, 'tokens.css must define [data-mode="dark"] section')

  const lightCss = tokensCss.slice(0, darkMarker)
  const darkCss = tokensCss.slice(darkMarker)
  const requiredTokens = [
    '--cds-cta-bg',
    '--cds-cta-hover',
    '--cds-cta-active',
    '--cds-cta-text',
    '--cds-cta-brand-bg',
    '--cds-on-dark',
    '--cds-cta-shadow',
    '--cds-pill-active-shadow',
    '--cds-z-toast',
    '--cds-radius-bento',
    '--cds-wght-display-strong',
  ]
  for (const tok of requiredTokens) {
    assert.match(lightCss, new RegExp(`${tok}\\s*:`), `${tok} must be defined in light :root`)
    if (tok !== '--cds-z-toast' && tok !== '--cds-radius-bento') {
      assert.match(darkCss, new RegExp(`${tok}\\s*:`), `${tok} must be defined in dark mode`)
    }
  }
  assert.match(darkCss, /--cds-text-primary\s*:\s*#e8edf5\b/i, 'dark mode --cds-text-primary must use #E8EDF5')
  assert.doesNotMatch(darkCss, /--cds-text-primary\s*:\s*#f3f4f6\b/i, 'dark mode --cds-text-primary must not use harsh #f3f4f6')
})

test('tokens.css defines --cds-text-prose in both modes and only .zw-* selectors consume it', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const tokensCss = readFileSync(join(srcRoot, 'styles', 'tokens.css'), 'utf8')
  const darkMarker = tokensCss.indexOf('[data-mode="dark"]')
  assert.match(tokensCss.slice(0, darkMarker), /--cds-text-prose\s*:\s*#1e293b\b/i, 'light --cds-text-prose must be #1E293B')
  assert.match(tokensCss.slice(darkMarker), /--cds-text-prose\s*:\s*#c9d1dc\b/i, 'dark --cds-text-prose must be #C9D1DC')

  const chatCss = readFileSync(join(srcRoot, 'styles', 'zhiwei-chat.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
  const consumers = chatCss.split('}').filter((rule) => rule.includes('var(--cds-text-prose)'))
  assert.ok(consumers.length > 0, 'zhiwei-chat.css must consume --cds-text-prose for conclusion prose')
  for (const rule of consumers) {
    const selector = rule.slice(0, rule.indexOf('{')).trim()
    assert.match(selector, /^\.zw-/, `--cds-text-prose must stay scoped to .zw-* selectors: ${selector}`)
  }
})

test('CdsButton delegates variants to button-variants.ts, supports tinted/brand/onContent with --cds-cta-bg and --cds-on-dark', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const cdsButtonTsx = readFileSync(join(srcRoot, 'components', 'cds', 'CdsButton.tsx'), 'utf8')
  assert.match(cdsButtonTsx, /export\s+type\s+CdsButtonVariant\s*=[^;\n]*'tinted'/, "CdsButtonVariant must include 'tinted'")
  assert.match(cdsButtonTsx, /from\s+['"]\.\.\/ui\/button-variants['"]/, 'CdsButton.tsx must consume button-variants.ts as single source of truth')
  assert.match(cdsButtonTsx, /\bbuttonVariants\(\{\s*variant,\s*size\s*\}\)/, 'CdsButton.tsx must call buttonVariants({ variant, size })')
  assert.doesNotMatch(cdsButtonTsx, /function\s+getVariantPaint\b/, 'CdsButton.tsx must not duplicate variant paint logic')

  const variantsTs = readFileSync(join(srcRoot, 'components', 'ui', 'button-variants.ts'), 'utf8')
  assert.match(variantsTs, /\bprimary:\s*['"][^'"]*bg-primary/, "button-variants 'primary' must use bg-primary (--cds-cta-bg)")
  assert.doesNotMatch(variantsTs, /\bprimary:[^\n]*--cds-text-primary/, "button-variants 'primary' must not use --cds-text-primary")
  assert.match(variantsTs, /\btinted:\s*['"][^'"]*text-\[var\(--cds-interact-text\)\]/, "button-variants 'tinted' must use var(--cds-interact-text)")
  assert.match(variantsTs, /\bbrand:\s*['"][^'"]*bg-\[var\(--cds-cta-brand-bg\)\][^'"]*text-\[var\(--cds-on-dark\)\]/, "button-variants 'brand' must use --cds-cta-brand-bg and --cds-on-dark")
  assert.match(variantsTs, /\bonContent:\s*['"][^'"]*text-\[var\(--cds-on-dark\)\]/, "button-variants 'onContent' must use --cds-on-dark")
})

test('CdsKpiCard exposes valueColor for KPI numbers while keeping icon chip colored by accentColor', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const kpiTsx = readFileSync(join(srcRoot, 'components', 'cds', 'CdsKpiCard.tsx'), 'utf8')
  assert.match(kpiTsx, /\bvalueColor\?:\s*string\b/, 'CdsKpiCardProps must expose optional valueColor')
  assert.match(kpiTsx, /color:\s*valueColor\s*\?\?\s*['"]var\(--cds-text-primary\)['"]/, "CdsKpiCard value must render via valueColor ?? 'var(--cds-text-primary)'")
  assert.match(kpiTsx, /color:\s*accentColor\s*\?\?\s*['"]var\(--cds-text-secondary\)['"]/, "CdsKpiCard icon chip must stay colored by accentColor")
  assert.doesNotMatch(kpiTsx, /accentColor\s*\?\?\s*['"]var\(--cds-text-primary\)['"]/, 'CdsKpiCard must not color KPI value with accentColor')
})

test('Hosts row action buttons and quick-command run button use CdsButton variant="tinted" instead of primary', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  // R4-HST：主机家族已迁到 shadcn，行内按钮是 <CdsButton variant="tinted">（原 antd Button + cds-btn-tinted 类）
  const findButtonByLabel = (source: string, label: string): string => {
    const m = new RegExp(`>\\s*${label}\\s*</CdsButton>`).exec(source)
    assert.ok(m, `expected <CdsButton>...</CdsButton> with label "${label}"`)
    const openIdx = source.lastIndexOf('<CdsButton', m.index)
    assert.ok(openIdx !== -1, `expected opening <CdsButton before "${label}"`)
    return source.slice(openIdx, m.index + m[0].length)
  }

  const assetsTsx = readFileSync(join(srcRoot, 'views', 'hosts', 'HostAssetsTab.tsx'), 'utf8')
  const termBtn = findButtonByLabel(assetsTsx, '终端')
  assert.match(termBtn, /\bvariant\s*=\s*["']tinted["']/, 'HostAssetsTab.tsx [终端] row button must use variant="tinted"')
  assert.doesNotMatch(termBtn, /\bvariant\s*=\s*["']primary["']/, 'HostAssetsTab.tsx [终端] row button must not use variant="primary"')

  const quickPanelTsx = readFileSync(join(srcRoot, 'components', 'hosts', 'QuickCommandsPanel.tsx'), 'utf8')
  const execBtn = findButtonByLabel(quickPanelTsx, '执行')
  assert.match(execBtn, /\bvariant\s*=\s*["']tinted["']/, 'QuickCommandsPanel.tsx [执行] row button must use variant="tinted"')
  assert.doesNotMatch(execBtn, /\bvariant\s*=\s*["']primary["']/, 'QuickCommandsPanel.tsx [执行] row button must not use variant="primary"')
})

test('tokens.css defines --cds-interact-text in light/dark defaults and terracotta accent blocks without hardcoded cobalt shadow rgba', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const tokensCss = readFileSync(join(srcRoot, 'styles', 'tokens.css'), 'utf8')
  const darkMarker = tokensCss.indexOf('[data-mode="dark"]')
  const terracottaLightMarker = tokensCss.indexOf(':root[data-accent="terracotta"]')
  const terracottaDarkMarker = tokensCss.indexOf(':is([data-mode="dark"], .dark)[data-accent="terracotta"]')
  assert.ok(darkMarker !== -1, 'tokens.css must define [data-mode="dark"]')
  assert.ok(terracottaLightMarker !== -1, 'tokens.css must define :root[data-accent="terracotta"]')
  assert.ok(terracottaDarkMarker !== -1, 'tokens.css must define :is([data-mode="dark"], .dark)[data-accent="terracotta"]')

  const lightCss = tokensCss.slice(0, darkMarker)
  const darkCss = tokensCss.slice(darkMarker, terracottaLightMarker)
  const terracottaLightCss = tokensCss.slice(terracottaLightMarker, terracottaDarkMarker)
  const terracottaDarkCss = tokensCss.slice(terracottaDarkMarker)

  assert.match(lightCss, /--cds-interact-text\s*:/, 'light :root must define --cds-interact-text')
  assert.match(darkCss, /--cds-interact-text\s*:/, 'dark mode must define --cds-interact-text')

  assert.match(terracottaLightCss, /--cds-interact\s*:\s*#b85030\b/i, 'light terracotta --cds-interact must be #b85030')
  assert.match(terracottaLightCss, /--cds-interact-text\s*:\s*#9f4326\b/i, 'light terracotta --cds-interact-text must be #9f4326')
  assert.match(terracottaDarkCss, /--cds-interact\s*:\s*#e07a59\b/i, 'dark terracotta --cds-interact must be #e07a59')
  assert.match(terracottaDarkCss, /--cds-interact-text\s*:\s*#ec8d6f\b/i, 'dark terracotta --cds-interact-text must be #ec8d6f')
  assert.match(terracottaDarkCss, /--cds-cta-hover\s*:\s*#a34427\b/i, 'dark terracotta --cds-cta-hover must be #a34427')
  assert.match(terracottaDarkCss, /--cds-cta-active\s*:\s*#8a381e\b/i, 'dark terracotta --cds-cta-active must be #8a381e')

  const dynamicShadowVars = [
    '--cds-cta-shadow-hover',
    '--cds-shadow-composer-focus',
    '--cds-focus-shadow',
    '--cds-shadow-drop-glow',
  ]
  for (const v of dynamicShadowVars) {
    const matches = [...tokensCss.matchAll(new RegExp(`${v}\\s*:([^;]+);`, 'g'))]
    assert.ok(matches.length >= 2, `${v} must be defined in both light and dark modes`)
    for (const m of matches) {
      assert.doesNotMatch(
        m[1],
        /rgba\(\s*(?:37,\s*99,\s*235|59,\s*130,\s*246)\b/,
        `${v} must use color-mix(...) instead of hardcoded Cobalt rgba(...)`,
      )
    }
  }
})

/** 取 tokens.css 里 `selector {` 起到配对 `}` 的块体（块内无嵌套花括号）。 */
function tokensBlock(css: string, selector: string): string {
  const start = css.indexOf(`${selector} {`)
  assert.ok(start !== -1, `tokens.css must contain a block for ${selector}`)
  const open = css.indexOf('{', start)
  return css.slice(open + 1, css.indexOf('}', open))
}

test('theme.ts exports ACCENT_THEME_META for teal/terracotta/ink and tokens.css decouples --cds-interact from --cds-info', () => {
  assert.equal(ACCENT_THEME_META.teal.label, '精密青')
  assert.equal(ACCENT_THEME_META.terracotta.label, '赤陶橙')
  assert.equal(ACCENT_THEME_META.ink.label, '墨韵黑')

  assert.equal(isAccentTheme('teal'), true)
  assert.equal(isAccentTheme('terracotta'), true)
  assert.equal(isAccentTheme('ink'), true)
  assert.equal(isAccentTheme('cobalt'), false)
  assert.equal(isAccentTheme('invalid'), false)
  assert.equal(isAccentTheme(null), false)
  assert.equal(isAccentTheme(undefined), false)

  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const themeTs = readFileSync(join(srcRoot, 'theme.ts'), 'utf8')
  assert.match(themeTs, /export\s+function\s+isAccentTheme\b/, 'theme.ts must export isAccentTheme guard')
  assert.match(themeTs, /export\s+function\s+normalizeAccentTheme\b/, 'theme.ts must export normalizeAccentTheme migration helper')

  const tokensCss = readFileSync(join(srcRoot, 'styles', 'tokens.css'), 'utf8')
  const lightBlock = tokensBlock(tokensCss, ':root')
  const darkBlock = tokensCss.match(/\[data-mode="dark"\],[^{]*\{([^}]*)\}/)?.[1] ?? ''
  const lightInteract = lightBlock.match(/--cds-interact:\s*(#[0-9a-f]{6})/i)?.[1]?.toLowerCase()
  const lightInfo = lightBlock.match(/--cds-info:\s*(#[0-9a-f]{6})/i)?.[1]?.toLowerCase()
  const darkInteract = darkBlock.match(/--cds-interact:\s*(#[0-9a-f]{6})/i)?.[1]?.toLowerCase()
  const darkInfo = darkBlock.match(/--cds-info:\s*(#[0-9a-f]{6})/i)?.[1]?.toLowerCase()
  assert.equal(lightInteract, '#0b7285', 'teal light --cds-interact must be #0B7285')
  assert.equal(darkInteract, '#1098ad', 'teal dark --cds-interact must be #1098AD')
  assert.notEqual(lightInteract, lightInfo, 'light --cds-interact must not collide with --cds-info')
  assert.notEqual(darkInteract, darkInfo, 'dark --cds-interact must not collide with --cds-info')

  const terracottaLight = tokensBlock(tokensCss, ':root[data-accent="terracotta"]')
  assert.match(terracottaLight, /--cds-interact:\s*#b85030\s*;/i)
  assert.match(terracottaLight, /--cds-interact-hover:\s*#9f4326\s*;/i)
  assert.match(terracottaLight, /--cds-interact-active:\s*#8a381e\s*;/i)
  assert.match(terracottaLight, /--cds-cta-bg:\s*#b85030\s*;/i)
  const terracottaDark = tokensBlock(tokensCss, ':is([data-mode="dark"], .dark)[data-accent="terracotta"]')
  assert.match(terracottaDark, /--cds-interact:\s*#e07a59\s*;/i)
  assert.match(terracottaDark, /--cds-interact-hover:\s*#eb9275\s*;/i)
  assert.match(terracottaDark, /--cds-interact-active:\s*#c86242\s*;/i)
  assert.match(terracottaDark, /--cds-cta-bg:\s*#b85030\s*;/i)
  assert.match(terracottaDark, /--cds-cta-hover:\s*#a34427\s*;/i)
  assert.match(terracottaDark, /--cds-cta-active:\s*#8a381e\s*;/i)

  const inkLight = tokensBlock(tokensCss, ':root[data-accent="ink"]')
  assert.match(inkLight, /--cds-interact:\s*#0f172a\s*;/i)
  assert.match(inkLight, /--cds-cta-text:\s*#f8fafc\s*;/i)
  const inkDark = tokensBlock(tokensCss, ':is([data-mode="dark"], .dark)[data-accent="ink"]')
  assert.match(inkDark, /--cds-interact:\s*#e2e8f0\s*;/i)
  assert.match(inkDark, /--cds-cta-text:\s*#090b10\s*;/i)

  assert.notEqual(terracottaDark, darkBlock)
  assert.notEqual(inkDark, darkBlock)

  // 非法 accent 回落 teal，旧 cobalt 在 localStorage 与 BroadcastChannel 双端迁移
  const appCtxTsx = readFileSync(join(srcRoot, 'context', 'AppContext.tsx'), 'utf8')
  assert.match(appCtxTsx, /isAccentTheme\(next\)\s*\?\s*next\s*:\s*'teal'/, 'AppContext must fall back to teal for an invalid accent')
  assert.match(appCtxTsx, /raw === 'cobalt'/, 'AppContext must migrate legacy cobalt to teal')
  assert.match(appCtxTsx, /normalizeAccentTheme\(raw\)/, 'AppContext BroadcastChannel receiver must normalize legacy cobalt to teal')
})

test('AppContext persists kubea_accent_theme, syncs dataset.accent, and TopNav + CommandPalette wire 3-way accent switcher', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const appCtxTsx = readFileSync(join(srcRoot, 'context', 'AppContext.tsx'), 'utf8')
  assert.match(appCtxTsx, /kubea_accent_theme/, 'AppContext.tsx must persist kubea_accent_theme')
  assert.match(appCtxTsx, /dataset\.accent\b/, 'AppContext.tsx must sync root.dataset.accent')
  assert.ok(
    [...appCtxTsx.matchAll(/isAccentTheme\(/g)].length >= 3,
    'AppContext.tsx must guard localStorage read, setAccentTheme, and BroadcastChannel sync with isAccentTheme',
  )

  const topNavTsx = readFileSync(join(srcRoot, 'components', 'layout', 'TopNav.tsx'), 'utf8')
  assert.match(topNavTsx, /setAccentTheme/, 'TopNav.tsx must wire setAccentTheme')
  assert.match(topNavTsx, /ACCENT_THEME_META/, 'TopNav.tsx must read ACCENT_THEME_META for 精密青 / 赤陶橙 / 墨韵黑')
  assert.match(topNavTsx, /'teal'/, 'TopNav.tsx must wire teal option')
  assert.match(topNavTsx, /'terracotta'/, 'TopNav.tsx must wire terracotta option')
  assert.match(topNavTsx, /'ink'/, 'TopNav.tsx must wire ink option')
  assert.match(topNavTsx, /主题色调/, 'TopNav.tsx must render 主题色调 switcher block')
  assert.doesNotMatch(topNavTsx, /background:\s*token\.colorPrimary/, 'TopNav.tsx avatar circle must not use token.colorPrimary')
  assert.match(topNavTsx, /background:\s*['"]var\(--cds-cta-bg\)['"]/, 'TopNav.tsx avatar circle must use var(--cds-cta-bg)')

  const cmdPaletteTsx = readFileSync(join(srcRoot, 'components', 'layout', 'CommandPalette.tsx'), 'utf8')
  assert.match(cmdPaletteTsx, /toggleAccentTheme/, 'CommandPalette.tsx must wire toggleAccentTheme')
  assert.match(cmdPaletteTsx, /精密青.*赤陶橙.*墨韵黑/, 'CommandPalette.tsx must describe 精密青 / 赤陶橙 / 墨韵黑 switching')
})

test('interactive tinted controls use var(--cds-interact-text) instead of hardcoded --cds-info', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const variantsTs = readFileSync(join(srcRoot, 'components', 'ui', 'button-variants.ts'), 'utf8')
  const tintedBranch = variantsTs.match(/tinted:\s*\n?\s*(['"][^'"]+['"])/)
  assert.ok(tintedBranch, "unable to locate tinted variant in button-variants.ts")
  assert.match(tintedBranch[1], /var\(--cds-interact-text\)/, "button-variants 'tinted' text must use var(--cds-interact-text)")

  const segTsx = readFileSync(join(srcRoot, 'components', 'cds', 'SegmentedControl.tsx'), 'utf8')
  assert.match(
    segTsx,
    /color:\s*active\s*\?\s*['"]var\(--cds-interact-text\)['"]\s*:\s*['"]var\(--cds-text-muted\)['"]/,
    'SegmentedControl active badge must use var(--cds-interact-text)',
  )

  const confirmTsx = readFileSync(join(srcRoot, 'components', 'cds', 'ConfirmationDialog.tsx'), 'utf8')
  assert.match(confirmTsx, /var\(--cds-interact-text\)/, 'ConfirmationDialog non-danger icon box must use var(--cds-interact-text)')

  const cmdTsx = readFileSync(join(srcRoot, 'components', 'layout', 'CommandPalette.tsx'), 'utf8')
  assert.match(cmdTsx, /var\(--cds-interact-text\)/, 'CommandPalette selected badge must use var(--cds-interact-text)')

  const sftpTsx = readFileSync(join(srcRoot, 'components', 'hosts', 'HostSftpPanel.tsx'), 'utf8')
  assert.match(sftpTsx, /var\(--cds-interact-text\)/, 'HostSftpPanel drag-drop banner must use var(--cds-interact-text)')

  const scalingTabsTsx = readFileSync(join(srcRoot, 'views', 'workload-detail', 'ScalingRevisionsTabs.tsx'), 'utf8')
  assert.match(scalingTabsTsx, /var\(--cds-tint-interact\)/, 'ScalingRevisionsTabs.tsx must keep var(--cds-tint-interact) card fill')
  assert.match(scalingTabsTsx, /var\(--cds-interact-text\)/, 'ScalingRevisionsTabs.tsx must use var(--cds-interact-text) on --cds-tint-interact')
  assert.doesNotMatch(scalingTabsTsx, /r\.current\s*\?\s*['"]var\(--cds-info\)['"]/, 'ScalingRevisionsTabs.tsx must not use --cds-info on --cds-tint-interact')
})

test('TraceHeatmapCard.tsx adapts selection box fill dynamically without hardcoded Cobalt rgba', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const heatmapTsx = readFileSync(join(srcRoot, 'views', 'apm', 'TraceHeatmapCard.tsx'), 'utf8')
  assert.doesNotMatch(
    heatmapTsx,
    /rgba\(\s*(?:37,\s*99,\s*235|59,\s*130,\s*246)\b/,
    'TraceHeatmapCard.tsx must not hardcode Cobalt rgba(37, 99, 235 / 59, 130, 246)',
  )
  assert.match(heatmapTsx, /\baccentTheme\b/, 'TraceHeatmapCard.tsx must react to accentTheme changes')
})

test('TopNav stays 48px across densities and AppLayout enables full-bleed viewport lock for /logs', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const tokensCss = readFileSync(join(srcRoot, 'styles', 'tokens.css'), 'utf8')
  const topnavMatches = [...tokensCss.matchAll(/--cds-topnav-h:\s*48px\s*;/g)]
  assert.equal(topnavMatches.length, 3, 'tokens.css must set --cds-topnav-h: 48px in :root, comfortable, and compact')

  // 原 buildThemeConfig 的 Layout.headerHeight 48 / token.fontSize 13（舒适）与 12（紧凑）现读 tokens.css 的密度块。
  assert.match(tokensBlock(tokensCss, '[data-density="comfortable"]'), /--cds-font-size-body:\s*13px\s*;/)
  assert.match(tokensBlock(tokensCss, '[data-density="compact"]'), /--cds-font-size-body:\s*12px\s*;/)

  const appLayoutTsx = readFileSync(join(srcRoot, 'components', 'layout', 'AppLayout.tsx'), 'utf8')
  assert.match(appLayoutTsx, /isFullBleedWorkspace[\s\S]*\/logs/, 'AppLayout.tsx must mark /logs as full-bleed workspace')
  assert.match(appLayoutTsx, /hasSider && <MobileSubNav \/>/, 'AppLayout.tsx must keep MobileSubNav for /logs on <640px mobile viewports')
  assert.match(appLayoutTsx, /'12px 18px 0'/, 'AppLayout.tsx must tighten regular page padding to 12px 18px 0')
  assert.match(appLayoutTsx, /height:\s*24\b/, 'AppLayout.tsx must tighten bottom spacer to 24px')
})

test('Logs explorer omits PageHeader, supports collapsible histogram and persisted LogLineMode, and list/ui headers stay compact', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const logsTsx = readFileSync(join(srcRoot, 'views', 'Logs.tsx'), 'utf8')
  assert.doesNotMatch(logsTsx, /<PageHeader\b/, 'Logs.tsx must not render <PageHeader>')
  assert.match(logsTsx, /kubea_logs_histogram_visible/, 'Logs.tsx must persist histogram visibility')
  assert.match(logsTsx, /kubea_logs_line_mode/, 'Logs.tsx must persist line display mode')
  assert.match(logsTsx, /section="outliers"/, 'Logs.tsx must place Outlier Insights strip inside LogTableView')

  const logTableTsx = readFileSync(join(srcRoot, 'views', 'logs', 'LogTableView.tsx'), 'utf8')
  assert.match(logTableTsx, /export type LogLineMode\s*=\s*'single'\s*\|\s*'clamp3'\s*\|\s*'wrap'/, 'LogTableView.tsx must export LogLineMode')
  assert.match(logTableTsx, /data-line-mode=\{lineMode\}/, 'LogTableView.tsx must wire data-line-mode attribute')

  const listViews = ['Workloads.tsx', 'Services.tsx', 'Storage.tsx', 'Config.tsx', 'Helm.tsx', 'Events.tsx', 'Nodes.tsx']
  for (const vf of listViews) {
    const content = readFileSync(join(srcRoot, 'views', vf), 'utf8')
    assert.doesNotMatch(content, /<PageHeader\b/, `${vf} must not render standalone <PageHeader>`)
    assert.match(content, /<ResourceToolbar[\s\S]*?\btitle=/, `${vf} must embed compact title inside <ResourceToolbar>`)
  }

  const listTsx = readFileSync(join(srcRoot, 'components', 'list.tsx'), 'utf8')
  assert.match(listTsx, /title\?:\s*ReactNode/, 'ResourceToolbar must accept optional title prop')
  assert.match(listTsx, /badge\?:\s*ReactNode/, 'ResourceToolbar must accept optional badge prop')

  const uiTsx = readFileSync(join(srcRoot, 'components', 'ui', 'index.tsx'), 'utf8')
  const pageHeaderStart = uiTsx.indexOf('export function PageHeader')
  const pageHeaderEnd = uiTsx.indexOf('\nexport function ReadonlyDisabled', pageHeaderStart)
  assert.notEqual(pageHeaderStart, -1, 'ui/index.tsx must export PageHeader')
  assert.ok(pageHeaderEnd > pageHeaderStart, 'ui/index.tsx must bound PageHeader before ReadonlyDisabled')
  const pageHeaderSlice = uiTsx.slice(pageHeaderStart, pageHeaderEnd)
  assert.match(pageHeaderSlice, /var\(--cds-font-size-heading\)/, 'PageHeader must use compact --cds-font-size-heading')
  assert.match(pageHeaderSlice, /minHeight:\s*32\b/, 'PageHeader must use compact 32px minHeight')
  assert.match(pageHeaderSlice, /marginBottom:\s*10\b/, 'PageHeader must use compact 10px marginBottom')
  assert.match(pageHeaderSlice, /center\b/, 'PageHeader must expose center slot')
  assert.match(pageHeaderSlice, /right\b/, 'PageHeader must expose right slot')
  assert.doesNotMatch(pageHeaderSlice, /<Typography\.Text\s+type="secondary"/, 'PageHeader must not render stacked secondary Typography.Text subtitle block')
})

test('composite and bare raw inputs are shielded from inner rectangular :focus-visible rings', () => {
  const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
  const globalCss = readFileSync(join(srcRoot, 'styles', 'global.css'), 'utf8')
  const focusNotMatch = globalCss.match(/:focus-visible:not\(([\s\S]*?)\)\s*\{/)
  const focusResetMatch = globalCss.match(/:is\(([\s\S]*?)\):is\(:focus,\s*:focus-visible\)\s*\{/)
  assert.ok(focusNotMatch, 'global.css must define :focus-visible:not(...) exclusion list')
  assert.ok(focusResetMatch, 'global.css must define :is(...):is(:focus, :focus-visible) reset block')

  const requiredSelectors = [
    '[data-cds-composite-input] input',
    '[data-cds-composite-input] textarea',
    '.logs-dsl-composer input',
    '[data-cds-bare-input]',
  ]
  for (const sel of requiredSelectors) {
    assert.ok(focusNotMatch[1].includes(sel), `global.css :focus-visible:not(...) missing selector: ${sel}`)
    assert.ok(focusResetMatch[1].includes(sel), `global.css focus reset block missing selector: ${sel}`)
  }
  assert.match(globalCss, /\.cds-composite-input:focus-within\s*\{/, 'global.css must define .cds-composite-input:focus-within')

  const logTopBar = readFileSync(join(srcRoot, 'views', 'logs', 'LogTopBar.tsx'), 'utf8')
  assert.match(
    logTopBar,
    /data-cds-composite-input=""[\s\S]{0,80}className="[^"]*\blogs-dsl-composer\b[^"]*\bcds-composite-input\b|data-cds-composite-input=""[\s\S]{0,80}className="[^"]*\bcds-composite-input\b[^"]*\blogs-dsl-composer\b/,
    'LogTopBar.tsx must attach data-cds-composite-input and .cds-composite-input to .logs-dsl-composer',
  )

  const modelPopover = readFileSync(join(srcRoot, 'components', 'ai', 'ModelSwitcherPopover.tsx'), 'utf8')
  assert.match(modelPopover, /data-cds-composite-input=""/, 'ModelSwitcherPopover.tsx must attach data-cds-composite-input')
  assert.match(modelPopover, /className="cds-composite-input"/, 'ModelSwitcherPopover.tsx must attach .cds-composite-input')

  const findCompositeSpans = (src: string): Array<[number, number]> => {
    const spans: Array<[number, number]> = []
    const attrRe = /\bdata-cds-composite-input\b/g
    let m: RegExpExecArray | null
    while ((m = attrRe.exec(src)) !== null) {
      const openStart = src.lastIndexOf('<', m.index)
      if (openStart === -1) continue
      const tagMatch = /^<([A-Za-z0-9_]+)/.exec(src.slice(openStart))
      if (!tagMatch) continue
      const el = tagMatch[1]
      const openTagRe = new RegExp(`<${el}(?=[\\s/>])`, 'g')
      const closeTagRe = new RegExp(`</${el}>`, 'g')
      openTagRe.lastIndex = openStart
      closeTagRe.lastIndex = openStart
      let depth = 0
      let cursor = openStart
      while (cursor < src.length) {
        openTagRe.lastIndex = cursor
        closeTagRe.lastIndex = cursor
        const nextOpen = openTagRe.exec(src)
        const nextClose = closeTagRe.exec(src)
        if (!nextClose) break
        if (nextOpen && nextOpen.index < nextClose.index) {
          depth++
          cursor = nextOpen.index + el.length + 1
        } else {
          depth--
          cursor = nextClose.index + el.length + 3
          if (depth <= 0) {
            spans.push([openStart, cursor])
            break
          }
        }
      }
    }
    return spans
  }

  const unshielded: string[] = []
  for (const filePath of walkFiles(srcRoot, new Set(['.tsx']))) {
    const raw = readFileSync(filePath, 'utf8')
    const stripped = raw.replace(/\/\*[\s\S]*?\*\//g, '').replace(/^\s*\/\/.*$/gm, '')
    const spans = findCompositeSpans(stripped)
    for (const tagName of ['input', 'textarea']) {
      let searchFrom = 0
      for (const tag of extractJsxTagOpenings(stripped, tagName)) {
        const tagIdx = stripped.indexOf(tag, searchFrom)
        searchFrom = tagIdx === -1 ? searchFrom : tagIdx + tag.length
        if (/\btype\s*=\s*["'](?:file|checkbox|radio|range|hidden)["']/.test(tag)) continue
        if (/\bborderRadius\s*:/.test(tag) && /\bboxShadow\s*:/.test(tag)) continue
        const insideComposite = tagIdx !== -1 && spans.some(([s, e]) => tagIdx > s && tagIdx < e)
        if (/\bdata-cds-bare-input\b/.test(tag) || insideComposite) continue
        unshielded.push(`${filePath}: ${tag.replace(/\s+/g, ' ').slice(0, 120)}`)
      }
    }
  }
  assert.deepEqual(unshielded, [], `visible raw <input>/<textarea> missing data-cds-bare-input or composite wrapper:\n${unshielded.join('\n')}`)
})

// ───────────────────────── shadcn 地基门禁（DESIGN.md §4.2 N3 / N4 / N5 / N6 / N8） ─────────────────────────

function srcDir(): string {
  return new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')
}

/** 去掉块注释与行注释。行注释只在「行首或空白之后的 //」处剥离，避免误伤字符串里的 URL（https://…）。 */
function stripComments(code: string): string {
  return code.replace(/\/\*[\s\S]*?\*\//g, '').replace(/(^|\s)\/\/.*$/gm, '$1')
}

const SHADCN_ALIASES = [
  'background', 'foreground', 'card', 'card-foreground', 'popover', 'popover-foreground',
  'primary', 'primary-foreground', 'secondary', 'secondary-foreground', 'muted', 'muted-foreground',
  'accent', 'accent-foreground', 'destructive', 'border', 'input', 'ring', 'radius',
]

test('N3: shadcn alias variables are all declared, point only to var(--cds-*), and components/ui has no color literals', () => {
  const css = stripComments(readFileSync(join(srcDir(), 'styles', 'shadcn-alias.css'), 'utf8'))
  for (const name of SHADCN_ALIASES) {
    const m = css.match(new RegExp(`(?:^|[\\s;{])--${name}:\\s*([^;]+);`))
    assert.ok(m, `shadcn alias --${name} must be declared in styles/shadcn-alias.css`)
    assert.match(m![1].trim(), /^var\(--cds-[a-z0-9-]+\)$/, `--${name} must alias exactly one var(--cds-*)`)
  }
  assert.doesNotMatch(css, /#[0-9a-fA-F]{3,8}\b|rgba?\(|hsla?\(|oklch\(/, 'alias layer must not contain color literals')
  assert.doesNotMatch(css, /--chart-\d/, 'must not declare --chart-* aliases (charts go through echartTheme.ts)')

  for (const f of walkFiles(join(srcDir(), 'components', 'ui'), new Set(['.ts', '.tsx', '.css']))) {
    const code = stripComments(readFileSync(f, 'utf8'))
    assert.doesNotMatch(code, /#[0-9a-fA-F]{3,8}\b/, `${f} must not contain #hex literals`)
    assert.doesNotMatch(code, /\b(?:rgba?|hsla?|oklch|oklab|lab|lch)\(/, `${f} must not contain rgb()/hsl()/oklch() color literals`)
  }
})

test('R6: shadcn aliases are re-evaluated on every element that redefines --cds-* (nested data-mode / data-accent)', () => {
  const css = stripComments(readFileSync(join(srcDir(), 'styles', 'shadcn-alias.css'), 'utf8'))
  const selector = css.slice(0, css.indexOf('{'))
  for (const s of [':root', '[data-mode]', '.dark', '[data-accent]']) assert.ok(selector.includes(s), `alias selector must include ${s}`)
})

test('N4: no stylesheet under src/styles may contain .ant-* (ratchet is now fixed at 0)', () => {
  // 口径：匹配出现次数（/\.ant-/g）。antd 已删除，所有样式表基线恒为 0；全仓范围由 noAntdContract (c) 覆盖。
  const dir = join(srcDir(), 'styles')
  for (const name of readdirSync(dir).filter((n) => n.endsWith('.css'))) {
    const count = (readFileSync(join(dir, name), 'utf8').match(/\.ant-/g) ?? []).length
    assert.equal(count, 0, `${name} has ${count} .ant-* occurrences, must be 0`)
  }
})

// N5「白名单 + 默认拒绝」：components/ui 下的文件默认必须读 ReadonlyContext，只有下面这些「不产生写入」的文件可以不读。
// 新增文件落在这里之外就会被测试要求读取只读上下文；要加进白名单必须改本测试（审查可见）。
const READONLY_EXEMPT_UI_FILES = new Set([
  'alert.tsx', 'badge.tsx', 'breadcrumb.tsx', 'calendar.tsx', 'collapsible.tsx', 'dialog.tsx', 'field.tsx', 'index.tsx', 'pagination.tsx',
  'popover.tsx', 'progress.tsx', 'separator.tsx', 'sheet.tsx', 'skeleton.tsx', 'sonner.tsx', 'stepper.tsx', 'table.tsx', 'tabs.tsx',
  'data-table.tsx', 'tooltip.tsx', 'typography.tsx',
  // R4-P0b：纯展示原语，不渲染任何可写控件（行内 actions 由调用方传入的按钮自己读只读上下文）
  'timeline.tsx', 'list.tsx',
])

// ignoreReadonly 只允许出现在这些文件、这么多次（全部是取消 / 关闭 / 翻页 / 过滤 / 重试 / 展开 / 缩放等非写操作）。
// 新增或增加用法必须改本表，审查才看得见；写按钮（保存 / 删除 / 确定 / 提交）绝不能出现在这里。
const IGNORE_READONLY_ALLOWLIST: Record<string, number> = {
  'components/ArthasUploadPanel.tsx': 1,
  'components/cds/CdsButton.tsx': 3,
  'components/cds/ConfirmationDialog.tsx': 1,
  'components/cds/MediaLightboxViewer.tsx': 6,
  'components/cds/SplitWorkbench.tsx': 1,
  'components/ui/button.tsx': 3,
  'components/ui/checkbox.tsx': 3,
  'components/ui/dialog.tsx': 1,
  'components/ui/dropdown-menu.tsx': 9,
  'components/ui/index.tsx': 1,
  'components/ui/pagination.tsx': 4,
  'components/ui/select.tsx': 3,
  'components/ui/data-table.tsx': 1,
}

test('N5: write controls read ReadonlyContext (allowlist + default deny) and never reset it', () => {
  const uiDir = join(srcDir(), 'components', 'ui')
  const src = (name: string) => stripComments(readFileSync(join(uiDir, name), 'utf8'))
  const files = readdirSync(uiDir).filter((n) => n.endsWith('.tsx'))
  // 白名单里的文件必须真实存在（防止改名后白名单悄悄失效）
  for (const f of READONLY_EXEMPT_UI_FILES) assert.ok(files.includes(f), `exempt file ${f} no longer exists — update the allowlist`)
  for (const name of files.filter((n) => !READONLY_EXEMPT_UI_FILES.has(n))) {
    const code = src(name)
    assert.match(code, /\buseReadonly\(\)/, `${name} must call useReadonly() (or be added to READONLY_EXEMPT_UI_FILES with a reason)`)
    assert.match(code, /(\|\||&&)\s*\(?readonly\b|\breadonly\s*(\|\||&&)|\bif \(readonly\)/, `${name} must merge readonly into disabled / block the action`)
  }
  // §1.3 豁免属性：直接写字面量，或经 control-styles 的 controlAttrs() 统一输出
  for (const name of files.filter((n) => /^(input|textarea|select|combobox)\.tsx$/.test(n))) {
    const code = src(name)
    assert.match(code, /data-status|controlAttrs\(/, `${name} must output data-status="warning" (DESIGN §1.3 exemptions)`)
    assert.match(code, /data-variant|controlAttrs\(/, `${name} must output data-variant="borderless|underlined"`)
  }
  // 不得把 ReadonlyContext 重置成 false；只有 ReadonlyDisabled（index.tsx）可以提供 Provider
  // 扫整个 web/src（views/、components/cds/ 里将来加 Provider 同样拦住），唯一例外是 components/ui/index.tsx
  for (const f of walkFiles(srcDir(), new Set(['.ts', '.tsx']))) {
    const code = stripComments(readFileSync(f, 'utf8'))
    assert.doesNotMatch(code, /ReadonlyContext\.Provider\s+value=\{?\s*false\s*\}?/, `${f} must not reset ReadonlyContext to false`)
    if (f !== join(uiDir, 'index.tsx')) assert.doesNotMatch(code, /ReadonlyContext\.Provider/, `${f} must not provide ReadonlyContext (it would also leak into portals)`)
  }
  const cds = stripComments(readFileSync(join(srcDir(), 'components', 'cds', 'CdsButton.tsx'), 'utf8'))
  assert.match(cds, /Boolean\(disabled \|\| loading \|\| \(readonly && !ignoreReadonly\)\)/, 'CdsButton must not let disabled={false} override readonly, and must honor ignoreReadonly')
  assert.match(src('button.tsx'), /\(readonly && !ignoreReadonly\)/, 'Button must honor ignoreReadonly')
})

test('N5: DropdownMenu is locked by default; only items that opt in with ignoreReadonly stay clickable', () => {
  const code = stripComments(readFileSync(join(srcDir(), 'components', 'ui', 'dropdown-menu.tsx'), 'utf8'))
  assert.doesNotMatch(code, /\bwrite\b\s*\??:|write === true|\bwrite=\{/, 'opt-in `write` flag must not come back (default must be locked)')
  assert.equal((code.match(/\(readonly && !ignoreReadonly\)/g) ?? []).length, 2, 'both DropdownMenuItem and DropdownMenuCheckboxItem must read readonly')
})

test('ignoreReadonly may only appear in allowlisted files, with exact counts (all non-write actions)', () => {
  const found: Record<string, number> = {}
  for (const f of walkFiles(srcDir(), new Set(['.ts', '.tsx']))) {
    const rel = f.slice(srcDir().length + 1).split('\\').join('/')
    const n = (stripComments(readFileSync(f, 'utf8')).match(/\bignoreReadonly\b/g) ?? []).length
    if (n > 0) found[rel] = n
  }
  assert.deepEqual(
    found,
    IGNORE_READONLY_ALLOWLIST,
    `ignoreReadonly usage changed: only non-write actions (cancel/close/page/filter/retry/expand/zoom) may use it; update the allowlist in review. Actual: ${JSON.stringify(found)}`,
  )
})

/**
 * N5 位置断言（B-1）：只数「文件 + 次数」挡不住「把取消钮的 ignoreReadonly 挪到确认钮上」。
 * 这里用 TypeScript AST 逐个取 <Button> / <CdsButton> 元素，按 onClick / variant 定位具体哪一个，
 * 断言「取消 / 关闭 / 重试 / 翻页」带 ignoreReadonly，「确认 / 确定」不带。
 */
async function buttonElements(file: string): Promise<Array<{ tag: string; attrs: Map<string, string>; line: number }>> {
  const ts = (await import('typescript')).default
  const sf = ts.createSourceFile(file, readFileSync(file, 'utf8'), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
  const out: Array<{ tag: string; attrs: Map<string, string>; line: number }> = []
  const visit = (node: import('typescript').Node) => {
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const tag = node.tagName.getText(sf)
      if (tag === 'Button' || tag === 'CdsButton' || tag === 'HoldButton' || tag === 'SlideCommit') {
        const attrs = new Map<string, string>()
        for (const p of node.attributes.properties) if (ts.isJsxAttribute(p)) attrs.set(p.name.getText(sf), p.initializer ? p.initializer.getText(sf) : 'true')
        out.push({ tag, attrs, line: sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1 })
      }
    }
    ts.forEachChild(node, visit)
  }
  visit(sf)
  return out
}

/** ignoreReadonly={false} 不算「带」（等于没带）；裸属性与 {true} / 表达式算带 */
const ignores = (b: { attrs: Map<string, string> }) => b.attrs.has('ignoreReadonly') && b.attrs.get('ignoreReadonly') !== '{false}'

test('N5 positions: cancel / retry / pagination buttons carry ignoreReadonly, confirm buttons never do', async () => {
  const ui = (f: string) => join(srcDir(), 'components', 'ui', f)
  const cds = (f: string) => join(srcDir(), 'components', 'cds', f)

  const confirm = await buttonElements(cds('ConfirmationDialog.tsx'))
  const cancel = confirm.filter((b) => b.attrs.get('onClick') === '{onClose}')
  const ok = confirm.filter((b) => b.attrs.get('onClick') === '{handleConfirm}')
  assert.equal(cancel.length, 1, 'ConfirmationDialog must have exactly one cancel button (onClick={onClose})')
  assert.equal(ok.length, 1, 'ConfirmationDialog must have exactly one confirm button (onClick={handleConfirm})')
  assert.ok(ignores(cancel[0]), 'ConfirmationDialog cancel must ignore readonly')
  assert.ok(!ignores(ok[0]), 'ConfirmationDialog confirm must stay locked under readonly')
  const guardControls = confirm.filter((b) => b.tag === 'HoldButton' || b.tag === 'SlideCommit')
  assert.ok(guardControls.length === 2, 'ConfirmationDialog must wire HoldButton and SlideCommit for confirmMode="hold"|"slide"')
  for (const b of guardControls) {
    assert.ok(!ignores(b), `ConfirmationDialog <${b.tag}> must never carry ignoreReadonly`)
  }
  const confirmSrc = stripComments(readFileSync(cds('ConfirmationDialog.tsx'), 'utf8'))
  assert.match(confirmSrc, /useCdsConfirm[\s\S]*useReadonly\(\)/, 'useCdsConfirm must read useReadonly()')
  assert.match(confirmSrc, /confirmDisabled:\s*Boolean\(opts\.confirmDisabled\s*\|\|\s*readonly\)/, 'useCdsConfirm must merge readonly into confirmDisabled')
  assert.doesNotMatch(confirmSrc, /createRoot\(/, 'ImperativeConfirmHost must be mounted inside ThemedRoot, not standalone createRoot()')
  for (const m of ['HoldButton.tsx', 'SlideCommit.tsx']) {
    const mSrc = stripComments(readFileSync(join(srcDir(), 'components', 'motion', m), 'utf8'))
    assert.match(mSrc, /\buseReadonly\(\)/, `${m} must read useReadonly() internally`)
    assert.doesNotMatch(mSrc, /\bignoreReadonly\b/, `${m} must NEVER accept ignoreReadonly`)
  }

  const idx = await buttonElements(ui('index.tsx'))
  const retry = idx.filter((b) => b.attrs.get('onClick') === '{retry}')
  assert.equal(retry.length, 1, 'ErrorState must have exactly one retry button')
  assert.ok(ignores(retry[0]), 'ErrorState retry must ignore readonly')

  const dlg = await buttonElements(ui('dialog.tsx'))
  const dlgCancel = dlg.filter((b) => b.attrs.get('variant') === '"secondary"')
  const dlgOk = dlg.filter((b) => b.attrs.get('onClick') === '{onOk}')
  assert.equal(dlgCancel.length, 1, 'DialogModal must have exactly one secondary (cancel) button')
  assert.equal(dlgOk.length, 1, 'DialogModal must have exactly one ok button (onClick={onOk})')
  assert.ok(ignores(dlgCancel[0]), 'DialogModal cancel must ignore readonly')
  assert.ok(!ignores(dlgOk[0]), 'DialogModal ok must stay locked under readonly')

  const pg = await buttonElements(ui('pagination.tsx'))
  assert.ok(pg.length >= 3, 'pagination has prev / page / next buttons')
  for (const b of pg) assert.ok(ignores(b), `pagination.tsx line ${b.line}: every <Button> must ignore readonly`)
})

test('date range picker presets / confirm are write-like: no ignoreReadonly, commit re-checks the lock', async () => {
  const file = join(srcDir(), 'components', 'ui', 'date-range-picker.tsx')
  const code = stripComments(readFileSync(file, 'utf8'))
  assert.doesNotMatch(code, /ignoreReadonly/)
  for (const b of await buttonElements(file)) assert.ok(!b.attrs.has('ignoreReadonly'), `date-range-picker.tsx line ${b.line}: <Button> must not ignore readonly`)
  assert.match(code, /const commit = \(r: DateRangeValue\) => \{\s*if \(locked\) return/)
})

test('B1: overlays must be translucent, never the raw --cds-overlay colour', () => {
  for (const f of ['dialog.tsx', 'sheet.tsx']) {
    const code = stripComments(readFileSync(join(srcDir(), 'components', 'ui', f), 'utf8'))
    assert.doesNotMatch(code, /bg-\[var\(--cds-overlay\)\]/, `${f}: --cds-overlay is opaque #000; use color-mix(... transparent)`)
    assert.match(code, /bg-\[color-mix\(in_srgb,var\(--cds-overlay\)_\d+%,transparent\)\]/)
  }
})

test('B3: every <button> and Close/Trigger/Clear/ChipRemove primitive in components/ui carries data-slot', async () => {
  const ts = (await import('typescript')).default
  const uiDir = join(srcDir(), 'components', 'ui')
  const missing: string[] = []
  const wantsSlot = (tag: string) => tag === 'button' || /Primitive\.(Close|Trigger|Clear|ChipRemove|Tab)$/.test(tag)
  for (const name of readdirSync(uiDir).filter((n) => n.endsWith('.tsx'))) {
    const sf = ts.createSourceFile(name, readFileSync(join(uiDir, name), 'utf8'), ts.ScriptTarget.Latest, true, ts.ScriptKind.TSX)
    const visit = (node: import('typescript').Node) => {
      // A1：`const XClose = Primitive.Close` 这类原样别名渲染出的 <button> 没有 data-slot，拿不到 base 重置；必须包一层带 data-slot 的组件
      if (ts.isVariableDeclaration(node) && node.initializer && ts.isPropertyAccessExpression(node.initializer) && wantsSlot(node.initializer.getText(sf))) {
        missing.push(`${name}: alias "${node.name.getText(sf)} = ${node.initializer.getText(sf)}" at line ${sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1} must be a wrapper with data-slot`)
      }
      if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
        const tag = node.tagName.getText(sf)
        if (wantsSlot(tag)) {
          const hasSlot = node.attributes.properties.some((p) => ts.isJsxAttribute(p) && p.name.getText(sf) === 'data-slot') || node.attributes.properties.some((p) => ts.isJsxSpreadAttribute(p))
          if (!hasSlot) missing.push(`${name}: <${tag}> at line ${sf.getLineAndCharacterOfPosition(node.getStart(sf)).line + 1}`)
        }
      }
      ts.forEachChild(node, visit)
    }
    visit(sf)
  }
  assert.deepEqual(missing, [], 'without data-slot the base-layer button reset (zhiwei-tw.css) does not apply and the browser default button look leaks')
})

test('B4: composite shells have their error/warning/borderless/underlined/disabled states in the (unlayered) global.css', () => {
  const css = readFileSync(join(srcDir(), 'styles', 'global.css'), 'utf8')
  for (const sel of ['.cds-composite-input[aria-invalid="true"]', '.cds-composite-input[data-status="warning"]', '.cds-composite-input[data-variant="borderless"]', '.cds-composite-input[data-variant="underlined"]', '.cds-composite-input[data-disabled]']) {
    assert.ok(css.includes(sel), `global.css must style ${sel} (layered Tailwind utilities cannot beat unlayered global.css)`)
  }
  const shell = readFileSync(join(srcDir(), 'components', 'ui', 'control-styles.ts'), 'utf8')
  assert.doesNotMatch(shell, /aria-\[invalid=true\]:shadow|data-\[variant=borderless\]:shadow/, 'compositeShell must not rely on utilities that global.css overrides')
})

test('S19/S20: Dialog/Sheet use Surface 2, table head Surface 3, and no fixed-pixel radius tokens in components/ui', () => {
  const read = (f: string) => stripComments(readFileSync(join(srcDir(), 'components', 'ui', f), 'utf8'))
  for (const f of ['dialog.tsx', 'sheet.tsx']) assert.match(read(f), /bg-\[var\(--cds-surface-2\)\]/, `${f} must sit on Surface 2 (DESIGN §1.2)`)
  assert.match(read('table.tsx'), /<thead[^>]*bg-\[var\(--cds-surface-3\)\]/, 'table head must use Surface 3')
  for (const f of walkFiles(join(srcDir(), 'components', 'ui'), new Set(['.ts', '.tsx']))) {
    assert.doesNotMatch(stripComments(readFileSync(f, 'utf8')), /rounded-\[var\(--radius-(xs|sm|md|lg|xl|2xl|3xl)\)\]|shadow-\[var\(--/, `${f}: use rounded-cds-* / shadow-<token>, not fixed-pixel radius vars or shadow-[var()] (cn() cannot merge them)`)
  }
  const zwPrim = stripComments(readFileSync(join(srcDir(), 'features', 'zhiwei', 'ui', 'primitives.tsx'), 'utf8'))
  assert.doesNotMatch(zwPrim, /rounded-\[var\(--radius-(xs|sm|md|lg|xl|2xl|3xl)\)\]|shadow-\[var\(--/, 'features/zhiwei/ui/primitives.tsx must use rounded-cds-* / shadow-<token>')
  assert.match(zwPrim, /useReadonly\(\)/, 'features/zhiwei/ui/primitives.tsx must read ReadonlyContext')
  assert.doesNotMatch(zwPrim, /\bbrand:\s*'bg-\[var\(--cds-tint-brand\)\]/, 'ZwBadge must not expose brand clay tone')
  assert.doesNotMatch(read('badge.tsx'), /\bbrand:\s*'bg-\[var\(--cds-tint-brand\)\]/, 'Badge must not expose brand clay tone')
})

/**
 * N7 整文件兜底（lint 只检查 className / cn() 实参，常量传 className 的写法由这里扫描）：
 * 用 TypeScript AST 取 components/ui/** 与 features/zhiwei/ui/** 里每个「像类名的字符串」（全 ASCII、含空白分隔的 Tailwind 记号），再套固定刻度正则。
 * 含中文的普通文案不会被误伤。已知限制：运行时拼接的类名无法静态发现。
 */
test('N7 whole-file: no fixed Tailwind scales in any class-like string literal under components/ui and features/zhiwei/ui', async () => {
  const ts = (await import('typescript')).default
  const FIXED = /(^|[\s:!])((min-|max-)?h-(0\.\d+|[1-9]\d*(\.\d+)?|\[\d+(\.\d+)?px\])|text-(xs|sm|base|lg|xl|[2-9]xl)|rounded(-(t|b|l|r|s|e|tl|tr|bl|br))?-(sm|md|lg|xl|2xl|3xl)|rounded-\[(\d+(\.\d+)?px|var\(--radius-(xs|sm|md|lg|xl|2xl|3xl)\))\]|text-\[\d+(\.\d+)?px\])!?(\s|$)/
  const offenders: string[] = []
  const targets = [
    ...walkFiles(join(srcDir(), 'components', 'ui'), new Set(['.ts', '.tsx'])),
    ...walkFiles(join(srcDir(), 'features', 'zhiwei', 'ui'), new Set(['.ts', '.tsx'])),
  ]
  for (const f of targets) {
    const sf = ts.createSourceFile(f, readFileSync(f, 'utf8'), ts.ScriptTarget.Latest, true, f.endsWith('x') ? ts.ScriptKind.TSX : ts.ScriptKind.TS)
    const visit = (node: import('typescript').Node) => {
      if (ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node) || ts.isTemplateHead(node) || ts.isTemplateMiddle(node) || ts.isTemplateTail(node)) {
        const text = node.text
        if (/^[\x20-\x7e]+$/.test(text) && FIXED.test(text)) offenders.push(`${f.split(/[\\/]/).pop()}: "${text.slice(0, 80)}"`)
      }
      ts.forEachChild(node, visit)
    }
    visit(sf)
  }
  assert.deepEqual(offenders, [])
})

test('ReadonlyDisabled provides ReadonlyContext on one stable tree', () => {
  const ui = readFileSync(join(srcDir(), 'components', 'ui', 'index.tsx'), 'utf8')
  const start = ui.indexOf('export function ReadonlyDisabled')
  const end = ui.indexOf('export function WriteOnly')
  assert.ok(start !== -1 && end > start, 'ReadonlyDisabled must be bounded before WriteOnly')
  const body = stripComments(ui.slice(start, end))
  assert.match(body, /<ReadonlyContext\.Provider value=\{outerReadonly \|\| disabled\}>/, 'ReadonlyContext must be provided and must never reset an outer true')
  assert.doesNotMatch(body, /\?\s*\(?\s*<ReadonlyContext\.Provider|<>\{children\}<\/>/, 'must not switch tree shape when disabled flips (remounts children)')
  const ctx = readFileSync(join(srcDir(), 'components', 'ui', 'readonly-context.ts'), 'utf8')
  assert.match(ctx, /createContext\(false\)/, 'ReadonlyContext must default to false (writable)')
})

test('N8: Tailwind has no preflight; [data-slot] border reset and dark custom variant are bound to data-mode', () => {
  const dir = join(srcDir(), 'styles')
  const all = readdirSync(dir).filter((n) => n.endsWith('.css')).map((n) => stripComments(readFileSync(join(dir, n), 'utf8'))).join('\n')
  assert.doesNotMatch(all, /tailwindcss\/preflight|@import\s+["']tailwindcss["']/, 'must not import Tailwind preflight')
  assert.match(
    all,
    /@custom-variant\s+dark\s*\(&:is\(\[data-mode="dark"\],\s*\[data-mode="dark"\]\s*\*\)\)/,
    'dark variant must bind to [data-mode="dark"] and also match the element itself',
  )
  assert.match(all, /\[data-slot\]\s*\{[^}]*border-style:\s*solid[^}]*border-width:\s*0/, '[data-slot] must reset border-style/width')
  assert.match(all, /--font-weight-extrabold:\s*var\(--cds-wght-bold\)/, 'extrabold must be capped at 600')
  assert.match(all, /--font-weight-black:\s*var\(--cds-wght-bold\)/, 'black must be capped at 600')
})

test('N6: nav.tsx icons come only from lucide-react (no @ant-design/icons) and stay unique per route', () => {
  const nav = readFileSync(join(srcDir(), 'components', 'layout', 'nav.tsx'), 'utf8')
  assert.match(nav, /from 'lucide-react'/, 'nav.tsx must import its icons from lucide-react')
  // 正则用字符串拼接构造：写成字面量的导入语句会被 noAntdContract 的导入扫描器当成真实导入（S3）。
  const antIcons = ['@ant-design', '/icons'].join('')
  const antdFrom = ["from '", 'an', "td'"].join('')
  assert.doesNotMatch(nav, new RegExp(`${antIcons.replace('/', '\\/')}|${antdFrom}`), 'nav.tsx must switch as a whole file: no antd icon imports left')
  assert.doesNotMatch(nav, /Outlined\b/, 'no antd *Outlined icon names may remain in nav.tsx')
})

test('control-styles outputs the §1.3 exemption attributes (aria-invalid / data-status / data-variant)', () => {
  const css = readFileSync(join(srcDir(), 'components', 'ui', 'control-styles.ts'), 'utf8')
  assert.match(css, /'aria-invalid'/)
  assert.match(css, /'data-status'/)
  assert.match(css, /'data-variant'/)
})

test('Combobox follows §1.3 slots: border on input-group / combobox-chips, no combobox-input slot', () => {
  const src = readFileSync(join(srcDir(), 'components', 'ui', 'combobox.tsx'), 'utf8')
  assert.match(src, /data-slot="input-group"/)
  assert.match(src, /data-slot="combobox-chips"/)
  assert.match(src, /data-slot="input-group-control"/)
  assert.match(src, /data-slot="combobox-chip-input"/)
  assert.doesNotMatch(src, /data-slot="combobox-input"/, 'Base UI has no combobox-input slot')
  const sel = readFileSync(join(srcDir(), 'components', 'ui', 'select.tsx'), 'utf8')
  assert.match(sel, /data-slot="select-trigger"/)
  const date = readFileSync(join(srcDir(), 'components', 'ui', 'date-range-picker.tsx'), 'utf8')
  assert.match(date, /data-slot="date-range-trigger"/)
  const num = readFileSync(join(srcDir(), 'components', 'ui', 'number-input.tsx'), 'utf8')
  assert.match(num, /data-slot="input"/, 'NumberInput must output data-slot="input"')
})

test('A6: roots that Base UI renders as <span> style disabled via data-[disabled], never the :disabled pseudo-class', () => {
  const uiDir = join(srcDir(), 'components', 'ui')
  for (const f of ['checkbox.tsx', 'switch.tsx', 'radio-group.tsx']) {
    const code = stripComments(readFileSync(join(uiDir, f), 'utf8'))
    assert.doesNotMatch(code, /(^|[\s'"`])disabled:(opacity|cursor|bg|border|pointer)/, `${f}: root is a <span>, :disabled never matches — use data-[disabled]:`)
    assert.match(code, /data-\[disabled\]:opacity-\[0\.48\]/, `${f} must grey out via data-[disabled]`)
  }
})

test('§1.3 disabled wins over validation: SURFACE gates the error/warning ring with enabled:, span roots override with data-[disabled]:aria-[invalid=true]:', () => {
  const uiDir = join(srcDir(), 'components', 'ui')
  const styles = stripComments(readFileSync(join(uiDir, 'control-styles.ts'), 'utf8'))
  assert.match(styles, /enabled:aria-\[invalid=true\]:border-\[var\(--cds-error\)\]/, 'SURFACE error ring must be gated by enabled:')
  assert.match(styles, /enabled:data-\[status=warning\]:border-\[var\(--cds-warning\)\]/, 'SURFACE warning ring must be gated by enabled:')
  assert.match(readFileSync(join(uiDir, 'control-styles.ts'), 'utf8'), /SURFACE 只能用在原生 form 元素/, 'control-styles.ts must say SURFACE is for native form elements only')
  assert.match(readFileSync(join(srcDir(), '..', '..', 'DESIGN.md'), 'utf8'), /禁用态与校验态同时出现时禁用优先/, 'DESIGN §1.3 must state disabled-over-validation')
  // 不是原生元素的根（span）：:enabled 不成立，必须用 data-[disabled]:aria-[invalid=true]: 且排在 invalid 之后
  for (const f of ['checkbox.tsx', 'radio-group.tsx']) {
    const code = stripComments(readFileSync(join(uiDir, f), 'utf8'))
    const invalid = code.indexOf('aria-[invalid=true]:border-[var(--cds-error)]')
    const locked = code.indexOf('data-[disabled]:aria-[invalid=true]:border-input')
    assert.ok(invalid >= 0 && locked > invalid, `${f}: data-[disabled]:aria-[invalid=true]:border-input must follow the invalid border class`)
  }
})

test('A2: transitions that animate translate / rotate name those properties (Tailwind 4 emits them as standalone properties)', () => {
  const uiDir = join(srcDir(), 'components', 'ui')
  for (const f of ['switch.tsx', 'collapsible.tsx']) {
    const code = stripComments(readFileSync(join(uiDir, f), 'utf8'))
    assert.doesNotMatch(code, /transition-transform/, `${f}: transition-transform does not cover translate-* / rotate-*`)
    assert.match(code, /motion-reduce:transition-none/, `${f} must turn transitions off under prefers-reduced-motion`)
  }
  assert.match(stripComments(readFileSync(join(uiDir, 'switch.tsx'), 'utf8')), /transition-\[translate\]/)
  assert.match(stripComments(readFileSync(join(uiDir, 'collapsible.tsx'), 'utf8')), /transition-\[rotate\]/)
  // 每个带 duration 的过渡都要配令牌缓动，否则回落到浏览器默认 ease（面板与箭头两处）
  for (const f of ['switch.tsx', 'collapsible.tsx']) {
    const code = stripComments(readFileSync(join(uiDir, f), 'utf8'))
    const durations = code.match(/duration-\[var\(--cds-dur-snap\)\]/g)?.length ?? 0
    const eases = code.match(/ease-\[var\(--cds-ease-swift\)\]/g)?.length ?? 0
    assert.ok(durations > 0 && eases >= durations, `${f}: every duration-[var(--cds-dur-snap)] needs ease-[var(--cds-ease-swift)] (${durations} durations, ${eases} eases)`)
  }
})

test('SimpleTooltip must not directly wrap a non-interactive <Badge> or <Tag> (prevents Base UI onClick injection turning it into role="button")', () => {
  const offenders: string[] = []
  const skipOpeningTag = (code: string, from: number): number => {
    let j = from
    let brace = 0
    let quote: string | null = null
    while (j < code.length) {
      const c = code[j]
      if (quote) {
        if (c === '\\') {
          j += 2
          continue
        }
        if (c === quote) quote = null
      } else if (c === '"' || c === "'" || c === '`') {
        quote = c
      } else if (c === '{') {
        brace++
      } else if (c === '}') {
        brace--
      } else if (c === '>' && brace === 0) {
        return j
      }
      j++
    }
    return -1
  }
  for (const filePath of walkFiles(srcDir(), new Set(['.tsx']))) {
    const code = stripComments(readFileSync(filePath, 'utf8'))
    let i = 0
    while ((i = code.indexOf('<SimpleTooltip', i)) !== -1) {
      const tipEnd = skipOpeningTag(code, i + 14)
      if (tipEnd === -1) break
      const rest = code.slice(tipEnd + 1).trimStart()
      const badgeMatch = /^<(Badge|Tag)\b/.exec(rest)
      if (badgeMatch) {
        const badgeEnd = skipOpeningTag(rest, badgeMatch[0].length)
        const badgeOpen = badgeEnd === -1 ? rest.slice(0, 200) : rest.slice(0, badgeEnd + 1)
        if (!/\bonClick\s*=/.test(badgeOpen)) {
          offenders.push(filePath.slice(srcDir().length + 1))
        }
      }
      i = tipEnd + 1
    }
  }
  assert.deepEqual(offenders, [], `Wrap <Badge>/<Tag> in <span> inside <SimpleTooltip>: ${offenders.join(', ')}`)
})

test('zhiwei-tw.css excludes eslint.config.js and global.css drops obsolete data-cds-keyword-composer rules', () => {
  const twCss = readFileSync(join(srcDir(), 'styles', 'zhiwei-tw.css'), 'utf8')
  assert.match(twCss, /@source\s+not\s+"\.\.\/\.\.\/eslint\.config\.js";/, 'zhiwei-tw.css must exclude eslint.config.js')
  const globalCss = readFileSync(join(srcDir(), 'styles', 'global.css'), 'utf8')
  assert.doesNotMatch(globalCss, /data-cds-keyword-composer/, 'global.css must not retain dead data-cds-keyword-composer selectors')
})

test('mermaidSvgExport fallback hexes stay synced with tokens.css (light & dark)', () => {
  const tokens = readFileSync(join(srcDir(), 'styles', 'tokens.css'), 'utf8')
  const darkMarker = tokens.indexOf('[data-mode="dark"],')
  assert.ok(darkMarker > 0, 'could not locate dark token block in tokens.css')
  const lightBlock = tokens.slice(0, darkMarker)
  const darkBlock = tokens.slice(darkMarker, tokens.indexOf('data-accent="terracotta"', darkMarker))

  const extractVars = (block: string): Record<string, string> => {
    const out: Record<string, string> = {}
    for (const m of block.matchAll(/(--cds-[a-z0-9-]+)\s*:\s*(#[0-9a-fA-F]{3,8})\s*;/g)) {
      out[m[1]] = m[2].toLowerCase()
    }
    return out
  }
  const lightTokens = extractVars(lightBlock)
  const darkTokens = extractVars(darkBlock)

  const exporter = readFileSync(join(srcDir(), 'lib', 'mermaidSvgExport.ts'), 'utf8')
  const parseFallback = (name: string): Record<string, string> => {
    const re = new RegExp(`const ${name}[\\s\\S]*?=\\s*\\{([\\s\\S]*?)\\}`)
    const match = exporter.match(re)
    assert.ok(match, `missing ${name} in mermaidSvgExport.ts`)
    const out: Record<string, string> = {}
    for (const m of match[1].matchAll(/'(--cds-[a-z0-9-]+)'\s*:\s*'(#[0-9a-fA-F]{3,8})'/g)) {
      out[m[1]] = m[2].toLowerCase()
    }
    return out
  }
  const lightFallbacks = parseFallback('LIGHT_FALLBACK_VARS')
  const darkFallbacks = parseFallback('DARK_FALLBACK_VARS')
  assert.ok(Object.keys(lightFallbacks).length >= 9, 'expected at least 9 light fallback vars')
  assert.ok(Object.keys(darkFallbacks).length >= 9, 'expected at least 9 dark fallback vars')

  for (const [k, v] of Object.entries(lightFallbacks)) {
    assert.equal(v, lightTokens[k], `LIGHT_FALLBACK_VARS[${k}] drifted from tokens.css`)
  }
  for (const [k, v] of Object.entries(darkFallbacks)) {
    assert.equal(v, darkTokens[k], `DARK_FALLBACK_VARS[${k}] drifted from tokens.css`)
  }
})

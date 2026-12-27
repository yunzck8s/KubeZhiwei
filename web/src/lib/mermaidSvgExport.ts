// Pure helpers for exporting inline themed Mermaid SVGs into standalone data URLs
// suitable for isolated <img> rendering inside MediaLightboxViewer.

export interface SvgViewBox {
  minX: number
  minY: number
  width: number
  height: number
}

const SHARED_FONT_FALLBACK_VARS: Readonly<Record<string, string>> = {
  '--font-cjk-sans-fallback':
    '"PingFang SC", "PingFang TC", "Hiragino Sans GB", "Microsoft YaHei UI", "Microsoft YaHei"',
  '--font-anthropic-sans':
    '"Geist Variable", -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, var(--font-cjk-sans-fallback), sans-serif',
}

const DARK_FALLBACK_VARS: Readonly<Record<string, string>> = {
  '--cds-surface-1': '#0E1117',
  '--cds-surface-2': '#151922',
  '--cds-surface-3': '#1C222E',
  '--cds-border': '#262E3D',
  '--cds-border-strong': '#384256',
  '--cds-text-primary': '#E8EDF5',
  '--cds-text-secondary': '#B2BCCB',
  '--cds-text-tertiary': '#8B96AA',
  '--cds-clay': '#D97757',
  ...SHARED_FONT_FALLBACK_VARS,
}

const LIGHT_FALLBACK_VARS: Readonly<Record<string, string>> = {
  '--cds-surface-1': '#F7F8FA',
  '--cds-surface-2': '#FFFFFF',
  '--cds-surface-3': '#EEF1F5',
  '--cds-border': '#DCE1E9',
  '--cds-border-strong': '#C4CCD9',
  '--cds-text-primary': '#0F172A',
  '--cds-text-secondary': '#334155',
  '--cds-text-tertiary': '#526074',
  '--cds-clay': '#c6613f',
  ...SHARED_FONT_FALLBACK_VARS,
}

const DEFAULT_WIDTH = 800
const DEFAULT_HEIGHT = 400
const SVG_NS = 'http://www.w3.org/2000/svg'

export function parseSvgViewBox(viewBox: string | null): SvgViewBox | null {
  if (!viewBox) return null
  const parts = viewBox
    .trim()
    .split(/[\s,]+/)
    .map((p) => Number(p))
  if (parts.length !== 4 || parts.some((n) => !Number.isFinite(n))) {
    return null
  }
  const [minX, minY, width, height] = parts
  if (width <= 0 || height <= 0) return null
  return { minX, minY, width, height }
}

function findMatchingParen(input: string, openIndex: number): number {
  let depth = 0
  for (let i = openIndex; i < input.length; i++) {
    const ch = input[i]
    if (ch === '(') depth += 1
    else if (ch === ')') {
      depth -= 1
      if (depth === 0) return i
    }
  }
  return -1
}

function splitTopLevelComma(inner: string): [string, string | undefined] {
  let depth = 0
  for (let i = 0; i < inner.length; i++) {
    const ch = inner[i]
    if (ch === '(') depth += 1
    else if (ch === ')') depth -= 1
    else if (ch === ',' && depth === 0) {
      return [inner.slice(0, i).trim(), inner.slice(i + 1).trim()]
    }
  }
  return [inner.trim(), undefined]
}

export function replaceCssVars(
  input: string,
  resolveToken: (name: string) => string,
  maxDepth = 5,
): string {
  const resolveWithStack = (text: string, depth: number, stack: Set<string>): string => {
    if (depth > maxDepth || !text.includes('var(')) {
      return text
    }

    let out = ''
    let cursor = 0
    while (cursor < text.length) {
      const start = text.indexOf('var(', cursor)
      if (start === -1) {
        out += text.slice(cursor)
        break
      }
      out += text.slice(cursor, start)
      const openIdx = start + 3
      const closeIdx = findMatchingParen(text, openIdx)
      if (closeIdx === -1) {
        out += text.slice(start)
        break
      }

      const fullExpr = text.slice(start, closeIdx + 1)
      const inner = text.slice(openIdx + 1, closeIdx)
      const [varName, fallback] = splitTopLevelComma(inner)

      if (varName.startsWith('--') && !stack.has(varName)) {
        const resolved = resolveToken(varName).trim()
        if (resolved) {
          const nextStack = new Set(stack)
          nextStack.add(varName)
          out += resolveWithStack(resolved, depth + 1, nextStack)
          cursor = closeIdx + 1
          continue
        }
        if (fallback !== undefined) {
          const nextStack = new Set(stack)
          nextStack.add(varName)
          out += resolveWithStack(fallback, depth + 1, nextStack)
          cursor = closeIdx + 1
          continue
        }
      } else if (fallback !== undefined && depth < maxDepth) {
        out += resolveWithStack(fallback, depth + 1, stack)
        cursor = closeIdx + 1
        continue
      }

      out += fullExpr
      cursor = closeIdx + 1
    }
    return out
  }

  return resolveWithStack(input, 0, new Set())
}

function parseNumericAttr(value: string | null): number | null {
  if (!value) return null
  const trimmed = value.trim()
  if (!/^\d+(?:\.\d+)?$/.test(trimmed)) return null
  const n = Number(trimmed)
  return Number.isFinite(n) && n > 0 ? n : null
}

function resolveDimensions(svgEl: SVGSVGElement): SvgViewBox {
  const fromViewBox = parseSvgViewBox(svgEl.getAttribute('viewBox'))
  if (fromViewBox) return fromViewBox

  const attrW = parseNumericAttr(svgEl.getAttribute('width'))
  const attrH = parseNumericAttr(svgEl.getAttribute('height'))
  if (attrW && attrH) {
    return { minX: 0, minY: 0, width: attrW, height: attrH }
  }

  if (typeof svgEl.getBoundingClientRect === 'function') {
    const rect = svgEl.getBoundingClientRect()
    if (rect.width > 0 && rect.height > 0) {
      return { minX: 0, minY: 0, width: rect.width, height: rect.height }
    }
  }

  return { minX: 0, minY: 0, width: DEFAULT_WIDTH, height: DEFAULT_HEIGHT }
}

export function serializeSvgForLightbox(svgEl: SVGSVGElement): string {
  const doc = svgEl.ownerDocument
  const view = doc.defaultView ?? globalThis
  const { minX, minY, width, height } = resolveDimensions(svgEl)

  const clone = svgEl.cloneNode(true) as SVGSVGElement
  clone.setAttribute('xmlns', SVG_NS)
  clone.setAttribute('width', String(Math.ceil(width)))
  clone.setAttribute('height', String(Math.ceil(height)))
  clone.setAttribute('viewBox', `${minX} ${minY} ${width} ${height}`)

  clone.style.removeProperty('width')
  clone.style.removeProperty('max-width')
  clone.style.removeProperty('height')
  clone.style.removeProperty('cursor')

  const liveStyle = view.getComputedStyle(svgEl)
  const rootStyle = view.getComputedStyle(doc.documentElement)
  const isLight = doc.documentElement.getAttribute('data-mode') === 'light'
  const fallbackVars = isLight ? LIGHT_FALLBACK_VARS : DARK_FALLBACK_VARS

  const resolveToken = (name: string): string => {
    const fromLive = liveStyle.getPropertyValue(name).trim()
    if (fromLive) return fromLive
    const fromRoot = rootStyle.getPropertyValue(name).trim()
    if (fromRoot) return fromRoot
    return fallbackVars[name] ?? ''
  }

  const liveFontFamily = liveStyle.fontFamily?.trim() ?? ''
  if (liveFontFamily && !liveFontFamily.includes('var(')) {
    clone.style.fontFamily = liveFontFamily
  } else {
    clone.style.fontFamily = replaceCssVars('var(--font-anthropic-sans)', resolveToken)
  }

  const elements: Element[] = [clone, ...Array.from(clone.querySelectorAll('*'))]
  for (const el of elements) {
    for (const attr of Array.from(el.attributes)) {
      if (attr.value.includes('var(')) {
        el.setAttribute(attr.name, replaceCssVars(attr.value, resolveToken))
      }
    }
  }

  const styleAttr = clone.getAttribute('style')
  if (styleAttr !== null && styleAttr.trim() === '') {
    clone.removeAttribute('style')
  }

  const bgRect = doc.createElementNS(SVG_NS, 'rect')
  bgRect.setAttribute('data-mermaid-export-bg', 'true')
  bgRect.setAttribute('x', String(minX))
  bgRect.setAttribute('y', String(minY))
  bgRect.setAttribute('width', String(width))
  bgRect.setAttribute('height', String(height))
  bgRect.setAttribute('fill', replaceCssVars('var(--cds-surface-1)', resolveToken))
  clone.insertBefore(bgRect, clone.firstChild)

  const serializer = new XMLSerializer()
  const rawSvg = serializer.serializeToString(clone)
  return `data:image/svg+xml;charset=utf-8,${encodeURIComponent(rawSvg)}`
}

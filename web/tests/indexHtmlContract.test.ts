import test from 'node:test'
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { resolve } from 'node:path'

const WEB_ROOT = resolve(import.meta.dirname, '..')

function extractAttr(tag: string, attrName: string): string | null {
  const re = new RegExp(`\\b${attrName}\\s*=\\s*["']([^"']*)["']`, 'i')
  return tag.match(re)?.[1] ?? null
}

test('web/index.html uses root-absolute icon and module script URLs backed by real assets', () => {
  const html = readFileSync(resolve(WEB_ROOT, 'index.html'), 'utf8')

  const linkTags = [...html.matchAll(/<link\b[^>]*>/gi)].map((m) => m[0])
  const iconLinks = linkTags.filter((tag) => {
    const rel = extractAttr(tag, 'rel')
    return rel !== null && /(?:^|\s)(?:shortcut\s+icon|icon|apple-touch-icon)(?:\s|$)/i.test(rel)
  })
  assert.ok(iconLinks.length >= 1, 'web/index.html must declare at least one icon <link>')

  for (const tag of iconLinks) {
    const href = extractAttr(tag, 'href')
    assert.ok(href, `icon <link> missing href: ${tag}`)
    assert.ok(
      href.startsWith('/') && !href.startsWith('//'),
      `icon href must be root-absolute (start with '/'), got ${JSON.stringify(href)}`,
    )

    const cleanRelPath = href.split(/[?#]/, 1)[0].replace(/^\/+/, '')
    const publicAssetPath = resolve(WEB_ROOT, 'public', cleanRelPath)
    assert.ok(
      existsSync(publicAssetPath),
      `icon target ${href} does not exist under web/public/ (${publicAssetPath})`,
    )
    if (cleanRelPath.toLowerCase().endsWith('.svg')) {
      const svg = readFileSync(publicAssetPath, 'utf8').trimStart()
      assert.ok(svg.startsWith('<svg'), `SVG icon ${publicAssetPath} must start with <svg`)
    }
  }

  const scriptTags = [...html.matchAll(/<script\b[^>]*>/gi)].map((m) => m[0])
  const moduleScripts = scriptTags.filter((tag) => extractAttr(tag, 'type')?.toLowerCase() === 'module')
  assert.ok(moduleScripts.length >= 1, 'web/index.html must declare at least one <script type="module">')

  for (const tag of moduleScripts) {
    const src = extractAttr(tag, 'src')
    assert.ok(src, `<script type="module"> missing src: ${tag}`)
    assert.ok(
      src.startsWith('/') && !src.startsWith('//'),
      `module script src must be root-absolute (start with '/'), got ${JSON.stringify(src)}`,
    )
  }
})

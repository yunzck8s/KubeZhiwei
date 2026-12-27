import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

import { CUSTOM_FONT_SIZES, CUSTOM_RADII, CUSTOM_SHADOWS, cn } from '../src/lib/cn.ts'
import { buttonVariants } from '../src/components/ui/button-variants.ts'

// B1：默认 twMerge 不认识 zhiwei-tw.css @theme 里的 text-body / text-footnote 等，会把它们当成颜色类，
// 与 text-primary-foreground 互相覆盖。cn 必须保留「字号 + 前景色」两个类。

test('cn keeps both the custom font-size class and the foreground color class', () => {
  for (const size of CUSTOM_FONT_SIZES) {
    const out = cn(`text-${size}`, 'text-primary-foreground').split(' ')
    assert.ok(out.includes(`text-${size}`), `text-${size} must survive`)
    assert.ok(out.includes('text-primary-foreground'), `text-primary-foreground must survive next to text-${size}`)
    const rev = cn('text-primary-foreground', `text-${size}`).split(' ')
    assert.ok(rev.includes(`text-${size}`) && rev.includes('text-primary-foreground'), `order must not matter for text-${size}`)
  }
  // 同组仍然后者覆盖前者
  assert.equal(cn('text-body', 'text-prose'), 'text-prose')
  assert.equal(cn('text-primary-foreground', 'text-destructive'), 'text-destructive')
  assert.equal(cn('rounded-cds', 'rounded-panel'), 'rounded-panel')
  assert.equal(cn('shadow-panel', 'shadow-popover'), 'shadow-popover')
  assert.deepEqual(cn('rounded-cds text-body', 'text-[var(--cds-interact-text)]').split(' ').sort(), ['rounded-cds', 'text-[var(--cds-interact-text)]', 'text-body'])
})

test('cn: directional radii, token shadows and arbitrary shadows merge like built-in scales (S17)', () => {
  assert.equal(cn('rounded-cds', 'rounded-t-none'), 'rounded-cds rounded-t-none')
  assert.equal(cn('rounded-t-cds', 'rounded-cds-sm'), 'rounded-cds-sm', 'a later full-radius class overrides the directional one')
  assert.equal(cn('rounded-tl-cds-lg', 'rounded-tl-none'), 'rounded-tl-none')
  assert.equal(cn('shadow-cta', 'shadow-none'), 'shadow-none')
  assert.equal(cn('shadow-popover', 'shadow-panel'), 'shadow-panel')
  assert.equal(cn('shadow-cta hover:shadow-cta-hover', 'hover:shadow-none'), 'shadow-cta hover:shadow-none')
})

test('every --text-* / --radius-* / --shadow-* in zhiwei-tw.css @theme is registered in cn.ts', () => {
  const css = readFileSync(new URL('../src/styles/zhiwei-tw.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')
  const names = (prefix: string) => [...css.matchAll(new RegExp(`--${prefix}-([a-z0-9-]+):`, 'g'))].map((m) => m[1]).filter((n) => !n.endsWith('--line-height'))
  const text = names('text').filter((n) => !n.includes('line-height'))
  for (const n of text) assert.ok((CUSTOM_FONT_SIZES as readonly string[]).includes(n), `--text-${n} is not registered in CUSTOM_FONT_SIZES`)
  // radius：排除 tokens.css 里 --radius-card 这类别名在 @theme 内的引用，只看 @theme 声明
  for (const n of names('radius')) assert.ok((CUSTOM_RADII as readonly string[]).includes(n), `--radius-${n} is not registered in CUSTOM_RADII`)
  for (const n of names('shadow')) assert.ok((CUSTOM_SHADOWS as readonly string[]).includes(n), `--shadow-${n} is not registered in CUSTOM_SHADOWS`)
})

test('Button variants keep their foreground color after cn() merging (every variant × size)', () => {
  const fg: Record<string, string> = {
    primary: 'text-primary-foreground',
    secondary: 'text-foreground',
    outline: 'text-foreground',
    ghost: 'text-[var(--cds-text-secondary)]',
    tinted: 'text-[var(--cds-interact-text)]',
    danger: 'text-destructive',
    brand: 'text-[var(--cds-on-dark)]',
    onContent: 'text-[var(--cds-on-dark)]',
  }
  const fontSize = { xxs: 'text-caption', xs: 'text-footnote', sm: 'text-footnote', md: 'text-body', lg: 'text-prose', icon: 'text-body' }
  for (const variant of Object.keys(fg) as (keyof typeof fg)[]) {
    for (const size of Object.keys(fontSize) as (keyof typeof fontSize)[]) {
      const out = cn(buttonVariants({ variant: variant as never, size }), 'extra-class').split(' ')
      assert.ok(out.includes(fg[variant]), `${variant}/${size}: ${fg[variant]} was dropped → ${out.join(' ')}`)
      assert.ok(out.includes(fontSize[size]), `${variant}/${size}: ${fontSize[size]} was dropped`)
    }
  }
  // 调用方传入的覆盖类仍然生效
  assert.ok(cn(buttonVariants({ variant: 'primary' }), 'text-destructive').split(' ').includes('text-destructive'))
  assert.ok(!cn(buttonVariants({ variant: 'primary' }), 'text-destructive').split(' ').includes('text-primary-foreground'))
})

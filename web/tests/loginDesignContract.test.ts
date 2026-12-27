import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'

const srcRoot = new URL('../src', import.meta.url).pathname.replace(/^\/([A-Za-z]:)/, '$1')

test('Login.tsx preserves auth flow, 429 lockout, must_change_password redirect, and wires CDS 4.0 showcase', () => {
  const loginTsx = readFileSync(join(srcRoot, 'views', 'Login.tsx'), 'utf8')

  assert.match(loginTsx, /fetch\(['"]\/api\/login['"]/, 'Login.tsx must call /api/login')
  assert.match(loginTsx, /username\.trim\(\)/, 'Login.tsx must trim username before posting')
  assert.match(loginTsx, /resp\.status === 429/, 'Login.tsx must preserve 429 lockout handling')
  assert.match(loginTsx, /Retry-After/, 'Login.tsx must read Retry-After header on 429')
  assert.match(loginTsx, /retry_after_seconds/, 'Login.tsx must inspect retry_after_seconds')
  assert.match(loginTsx, /retry_after_minutes/, 'Login.tsx must inspect retry_after_minutes')
  assert.match(loginTsx, /setToken\(token\)/, 'Login.tsx must persist token via setToken')
  assert.match(loginTsx, /setRole\(/, 'Login.tsx must persist role via setRole')
  assert.match(loginTsx, /must_change_password/, 'Login.tsx must preserve must_change_password redirect')
  assert.match(loginTsx, /cds-page-enter/, 'Login.tsx root must include cds-page-enter')

  assert.match(loginTsx, /<BrandAnimatedLogo\b/, 'Login.tsx must render animated BrandAnimatedLogo')
  assert.match(loginTsx, /orbColor="var\(--cds-clay\)"/, 'Login.tsx must tint the center orb with var(--cds-clay)')
  assert.match(loginTsx, /<BrandLogo\b/, 'Login.tsx must render BrandLogo in card header')
  assert.match(loginTsx, /<LoginAmbientCanvas\b/, 'Login.tsx must render LoginAmbientCanvas')
  assert.match(loginTsx, /<Popover\b/, 'Login.tsx must consolidate appearance controls into a single Popover')
  assert.match(loginTsx, /<SegmentedControl\b/, 'Login.tsx must expose theme/accent/motion controls inside Popover')
  assert.match(loginTsx, /<BlurText\b/, 'Login.tsx must use BlurText for display headline')
  assert.match(loginTsx, /<DecryptedText\b/, 'Login.tsx must use one-shot DecryptedText telemetry metadata')
  assert.match(loginTsx, /<GlareHover\b/, 'Login.tsx must wrap primary submit CTA in GlareHover')
  assert.match(loginTsx, /KubeZhiwei Telemetry · v4/, 'Login.tsx must show updated v4 telemetry badge')
  assert.doesNotMatch(loginTsx, /CDS 2\.0 Observability/, 'Login.tsx must remove stale CDS 2.0 Observability label')
  assert.match(loginTsx, /kubea_login_motion/, 'Login.tsx must persist motion mode to kubea_login_motion')
  assert.match(loginTsx, /<StatusDot\b/, 'Login.tsx must use geometric StatusDot indicators')
  assert.match(loginTsx, /useApp\(/, 'Login.tsx must sync with AppContext theme & accent')
  assert.match(loginTsx, /kubea-login-brand-pane/, 'Login.tsx must render left brand pane')
  assert.match(loginTsx, /kubea-login-auth-pane/, 'Login.tsx must render right full-height auth pane')
  assert.match(loginTsx, /prefers-reduced-motion:\s*reduce/, 'Login.tsx must respect prefers-reduced-motion')
})

test('LoginAmbientCanvas.tsx pairs TopographyBg + NoiseOverlay with zero-WebGL DottedGlowBg fallback', () => {
  const canvasTsx = readFileSync(join(srcRoot, 'components', 'LoginAmbientCanvas.tsx'), 'utf8')
  const topoTsx = readFileSync(join(srcRoot, 'components', 'motion', 'TopographyBg.tsx'), 'utf8')
  const dottedTsx = readFileSync(join(srcRoot, 'components', 'motion', 'DottedGlowBg.tsx'), 'utf8')

  assert.match(canvasTsx, /resolvedTheme/, 'LoginAmbientCanvas must accept and react to resolvedTheme')
  assert.match(canvasTsx, /accentTheme/, 'LoginAmbientCanvas must accept and react to accentTheme')
  assert.match(canvasTsx, /terracotta/, 'LoginAmbientCanvas must handle terracotta palette')
  assert.match(canvasTsx, /<TopographyBg\b/, 'LoginAmbientCanvas must render TopographyBg in vivid mode')
  assert.match(canvasTsx, /<NoiseOverlay\b/, 'LoginAmbientCanvas must overlay subtle Noise grain')
  assert.match(canvasTsx, /<DottedGlowBg\b/, 'LoginAmbientCanvas must fall back to DottedGlowBg')
  assert.match(canvasTsx, /prefers-reduced-motion:\s*reduce/, 'LoginAmbientCanvas must check prefers-reduced-motion')

  assert.match(topoTsx, /webglcontextlost/, 'TopographyBg must listen for webglcontextlost')
  assert.match(topoTsx, /WEBGL_lose_context/, 'TopographyBg must release WebGL2 context on unmount')
  assert.match(topoTsx, /loseContext\(\)/, 'TopographyBg must invoke loseContext() on cleanup')
  assert.match(topoTsx, /visibilitychange/, 'TopographyBg must pause on hidden tab')
  assert.match(topoTsx, /cancelAnimationFrame/, 'TopographyBg must cancel animation frames on cleanup')
  assert.match(dottedTsx, /visibilitychange/, 'DottedGlowBg must pause on hidden tab')
  assert.match(dottedTsx, /cancelAnimationFrame/, 'DottedGlowBg must cancel animation frames on cleanup')
})

test('login.css uses single-layer glass with triple fallback, reduced-motion/calm guards, and no fixed layers inside cds-page-enter', () => {
  const loginCss = readFileSync(join(srcRoot, 'styles', 'login.css'), 'utf8')

  assert.match(loginCss, /\[data-motion="calm"\]/, 'login.css must disable animations in calm mode')
  assert.match(loginCss, /prefers-reduced-motion:\s*reduce/, 'login.css must define prefers-reduced-motion guard')
  assert.match(loginCss, /prefers-reduced-transparency:\s*reduce/, 'login.css must define reduced-transparency fallback')
  assert.match(loginCss, /prefers-contrast:\s*more/, 'login.css must define high-contrast fallback')
  assert.match(loginCss, /@supports not/, 'login.css must define @supports backdrop-filter fallback')
  assert.match(loginCss, /\[data-cds="StatusDot"\]/, 'login.css must suppress StatusDot animations under calm/reduced-motion')
  assert.match(loginCss, /\.kubea-login-card\s+\[data-slot="input"\][\s\S]*border-radius:\s*var\(--cds-radius\)/, 'login.css must enforce concentric inner border-radius')
  assert.doesNotMatch(loginCss, /\.kubea-login-shell\s*\{[^}]*max-width:\s*1320px/, 'login.css must keep split shell full-bleed')
  assert.doesNotMatch(loginCss, /\.kubea-login-main\s*\{[^}]*max-width:\s*1080px/, 'login.css must not re-center main into a 1080px island')
  assert.match(loginCss, /\.kubea-login-shell[\s\S]*grid-template-columns:\s*minmax\(0,\s*1fr\)\s*clamp\(/, 'login.css must use asymmetric full-bleed split grid')
  assert.match(loginCss, /min-block-size:\s*100dvh\b/, 'login.css must use 100dvh dynamic viewport block-size')
  assert.match(loginCss, /--login-auth-pane-bg:\s*color-mix\(in srgb,\s*var\(--cds-surface-1\)/, 'login.css must derive auth pane background from --cds-surface-1')
  assert.match(loginCss, /\.kubea-login-auth-pane[\s\S]*border-inline-start:\s*var\(--cds-ring-hairline\)\s+solid\s+var\(--cds-border\)/, 'login.css must separate auth pane with single hairline divider')
  assert.doesNotMatch(loginCss, /kubea-login-wave-glider/, 'login.css must remove obsolete static wave glider')
  assert.doesNotMatch(loginCss, /stroke-dashoffset/, 'login.css must use compositor transform/opacity instead of stroke-dashoffset')
  assert.doesNotMatch(loginCss, /position:\s*fixed/, 'login.css must use absolute layers inside cds-page-enter')

  const mainTsx = readFileSync(join(srcRoot, 'main.tsx'), 'utf8')
  assert.match(mainTsx, /import\s+['"]\.\/styles\/login\.css['"]/, 'main.tsx must import ./styles/login.css')
})

test('BrandLogo.tsx BrandAnimatedLogo supports optional orbColor and ariaLabel', () => {
  const brandTsx = readFileSync(join(srcRoot, 'components', 'BrandLogo.tsx'), 'utf8')

  assert.match(brandTsx, /\borbColor\?:\s*string\b/, 'BrandAnimatedLogoProps must expose optional orbColor')
  assert.match(brandTsx, /orbColor\s*\?\?\s*['"]currentColor['"]/, 'BrandAnimatedLogo must default orbColor to currentColor')
  assert.match(brandTsx, /\bariaLabel\?:\s*string\b/, 'BrandAnimatedLogoProps must expose optional ariaLabel')
})

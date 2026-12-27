import { useEffect, useRef } from 'react'
import { cn } from '@/lib/cn'

export interface TopographyBgProps {
  /** Accent color CSS variable or hex (reads computed value of cssVarName if provided). */
  cssVarName?: string
  /** Fallback hex color when CSS var is unavailable. */
  accentHex?: string
  /** Layer opacity (defaults to 0.18 per CDS 4.0 spec). */
  opacity?: number
  /** Disable animation loop (renders static contour frame). */
  calm?: boolean
  /** Called if WebGL2 is unavailable or context is lost so parent can fall back to DottedGlowBg. */
  onContextLost?: () => void
  className?: string
}

const VERT_SRC = `#version 300 es
in vec2 a_pos;
out vec2 v_uv;
void main() {
  v_uv = a_pos * 0.5 + 0.5;
  gl_Position = vec4(a_pos, 0.0, 1.0);
}
`

const FRAG_SRC = `#version 300 es
precision highp float;
in vec2 v_uv;
out vec4 fragColor;

uniform vec2 u_res;
uniform float u_time;
uniform vec3 u_color;
uniform float u_isDark;
uniform vec2 u_pointer;

vec2 hash2(vec2 p) {
  p = vec2(dot(p, vec2(127.1, 311.7)), dot(p, vec2(269.5, 183.3)));
  return -1.0 + 2.0 * fract(sin(p) * 43758.5453123);
}

float noise(vec2 p) {
  vec2 i = floor(p);
  vec2 f = fract(p);
  vec2 u = f * f * (3.0 - 2.0 * f);
  return mix(
    mix(dot(hash2(i + vec2(0.0, 0.0)), f - vec2(0.0, 0.0)),
        dot(hash2(i + vec2(1.0, 0.0)), f - vec2(1.0, 0.0)), u.x),
    mix(dot(hash2(i + vec2(0.0, 1.0)), f - vec2(0.0, 1.0)),
        dot(hash2(i + vec2(1.0, 1.0)), f - vec2(1.0, 1.0)), u.x),
    u.y
  );
}

float fbm(vec2 p) {
  float v = 0.0;
  float a = 0.52;
  mat2 rot = mat2(0.80, 0.60, -0.60, 0.80);
  for (int i = 0; i < 4; i++) {
    v += a * noise(p);
    p = rot * p * 1.98;
    a *= 0.5;
  }
  return v;
}

void main() {
  float aspect = u_res.x / max(u_res.y, 1.0);
  vec2 p = vec2((v_uv.x - 0.34) * aspect, v_uv.y - 0.5);
  vec2 warp = p * 2.15 + vec2(u_time * 0.045, -u_time * 0.032);
  float ptrDist = length(v_uv - u_pointer);
  float ptrLift = exp(-ptrDist * 3.2) * 0.14;

  float field = fbm(warp + fbm(warp * 0.72 + vec2(1.7, 9.2)) * 0.55) + ptrLift;
  float scaled = field * 12.0;
  float fracLine = abs(fract(scaled) - 0.5);
  float fw = fwidth(scaled) * 1.15 + 0.004;
  float minorLine = 1.0 - smoothstep(0.0, fw * 1.3, fracLine);

  float majorScaled = field * 3.0;
  float majorLine = 1.0 - smoothstep(0.0, fwidth(majorScaled) * 1.6 + 0.006, abs(fract(majorScaled) - 0.5));

  // Focus gently toward the editorial left pane while keeping subtle continuity under right card
  float vignette = smoothstep(1.35, 0.15, length(vec2((v_uv.x - 0.28) * 1.15, v_uv.y - 0.48)));
  float edgeFade = smoothstep(0.0, 0.08, v_uv.x) * smoothstep(1.0, 0.92, v_uv.x) *
                   smoothstep(0.0, 0.08, v_uv.y) * smoothstep(1.0, 0.92, v_uv.y);

  float alpha = (minorLine * 0.55 + majorLine * 0.95) * mix(0.28, 1.0, vignette) * edgeFade;
  vec3 lineColor = mix(u_color, vec3(1.0), u_isDark * 0.12 * majorLine);
  fragColor = vec4(lineColor, clamp(alpha, 0.0, 1.0));
}
`

function parseCssColorToRgb(input: string, fallback: [number, number, number]): [number, number, number] {
  const raw = input.trim()
  if (raw.startsWith('#')) {
    const hex = raw.slice(1)
    if (hex.length === 3) {
      const r = parseInt(hex[0] + hex[0], 16)
      const g = parseInt(hex[1] + hex[1], 16)
      const b = parseInt(hex[2] + hex[2], 16)
      if ([r, g, b].every(Number.isFinite)) return [r / 255, g / 255, b / 255]
    }
    if (hex.length >= 6) {
      const r = parseInt(hex.slice(0, 2), 16)
      const g = parseInt(hex.slice(2, 4), 16)
      const b = parseInt(hex.slice(4, 6), 16)
      if ([r, g, b].every(Number.isFinite)) return [r / 255, g / 255, b / 255]
    }
  }
  const m = /rgba?\(\s*([\d.]+)[,\s]+([\d.]+)[,\s]+([\d.]+)/i.exec(raw)
  if (m) {
    return [Number(m[1]) / 255, Number(m[2]) / 255, Number(m[3]) / 255]
  }
  return fallback
}

function compileShader(gl: WebGL2RenderingContext, type: number, src: string): WebGLShader | null {
  const shader = gl.createShader(type)
  if (!shader) return null
  gl.shaderSource(shader, src)
  gl.compileShader(shader)
  if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) {
    gl.deleteShader(shader)
    return null
  }
  return shader
}

/**
 * React Bits `Backgrounds/Topography` adapted to KubeZhiwei CDS 4.0:
 * - Zero-dependency inline WebGL2 contour-line shader (`0.18` default opacity).
 * - Pauses rAF on `document.hidden`, `calm`, or `prefers-reduced-motion: reduce`.
 * - Listens for `webglcontextlost` (`e.preventDefault()`) and invokes `onContextLost` fallback.
 * - Explicitly calls `gl.getExtension('WEBGL_lose_context')?.loseContext()` on unmount.
 */
export function TopographyBg({
  cssVarName = '--cds-interact',
  accentHex = '#1098AD',
  opacity = 0.18,
  calm = false,
  onContextLost,
  className,
}: TopographyBgProps) {
  const canvasRef = useRef<HTMLCanvasElement>(null)
  const calmRef = useRef(calm)
  const colorRef = useRef<{ cssVarName: string; accentHex: string }>({ cssVarName, accentHex })
  const onLostRef = useRef(onContextLost)
  const triggerRenderRef = useRef<(() => void) | null>(null)
  const refreshThemeRef = useRef<(() => void) | null>(null)

  useEffect(() => {
    calmRef.current = calm
    colorRef.current = { cssVarName, accentHex }
    onLostRef.current = onContextLost
    refreshThemeRef.current?.()
    triggerRenderRef.current?.()
  }, [calm, cssVarName, accentHex, onContextLost])

  useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return

    const gl = canvas.getContext('webgl2', {
      alpha: true,
      antialias: false,
      depth: false,
      stencil: false,
      premultipliedAlpha: true,
      powerPreference: 'low-power',
    })
    if (!gl) {
      onLostRef.current?.()
      return
    }

    const handleContextLost = (e: Event) => {
      e.preventDefault()
      onLostRef.current?.()
    }
    canvas.addEventListener('webglcontextlost', handleContextLost, false)

    const vs = compileShader(gl, gl.VERTEX_SHADER, VERT_SRC)
    const fs = compileShader(gl, gl.FRAGMENT_SHADER, FRAG_SRC)
    if (!vs || !fs) {
      if (vs) gl.deleteShader(vs)
      if (fs) gl.deleteShader(fs)
      onLostRef.current?.()
      return () => {
        canvas.removeEventListener('webglcontextlost', handleContextLost)
        gl.getExtension('WEBGL_lose_context')?.loseContext()
      }
    }

    const program = gl.createProgram()
    if (!program) {
      gl.deleteShader(vs)
      gl.deleteShader(fs)
      onLostRef.current?.()
      return () => {
        canvas.removeEventListener('webglcontextlost', handleContextLost)
        gl.getExtension('WEBGL_lose_context')?.loseContext()
      }
    }
    gl.attachShader(program, vs)
    gl.attachShader(program, fs)
    gl.linkProgram(program)
    if (!gl.getProgramParameter(program, gl.LINK_STATUS)) {
      gl.deleteProgram(program)
      gl.deleteShader(vs)
      gl.deleteShader(fs)
      onLostRef.current?.()
      return () => {
        canvas.removeEventListener('webglcontextlost', handleContextLost)
        gl.getExtension('WEBGL_lose_context')?.loseContext()
      }
    }

    const buf = gl.createBuffer()
    gl.bindBuffer(gl.ARRAY_BUFFER, buf)
    gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 1, -1, -1, 1, 1, 1]), gl.STATIC_DRAW)
    const posLoc = gl.getAttribLocation(program, 'a_pos')
    gl.enableVertexAttribArray(posLoc)
    gl.vertexAttribPointer(posLoc, 2, gl.FLOAT, false, 0, 0)

    const uRes = gl.getUniformLocation(program, 'u_res')
    const uTime = gl.getUniformLocation(program, 'u_time')
    const uColor = gl.getUniformLocation(program, 'u_color')
    const uIsDark = gl.getUniformLocation(program, 'u_isDark')
    const uPointer = gl.getUniformLocation(program, 'u_pointer')

    gl.useProgram(program)
    gl.enable(gl.BLEND)
    gl.blendFunc(gl.SRC_ALPHA, gl.ONE_MINUS_SRC_ALPHA)

    let rafId = 0
    let disposed = false
    let elapsed = 0
    let lastTs = performance.now()
    const ptr = { x: 0.3, y: 0.5, tx: 0.3, ty: 0.5 }

    const motionQuery =
      typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-reduced-motion: reduce)') : null

    const shouldAnimate = () => !disposed && !calmRef.current && !(motionQuery?.matches ?? false) && !document.hidden

    let cachedTheme: { rgb: [number, number, number]; isDark: number } = {
      rgb: parseCssColorToRgb(colorRef.current.accentHex, [16 / 255, 152 / 255, 173 / 255]),
      isDark: document.documentElement.dataset.mode === 'dark' ? 1 : 0,
    }

    const refreshThemeState = () => {
      const fallback = parseCssColorToRgb(colorRef.current.accentHex, [16 / 255, 152 / 255, 173 / 255])
      const computed = getComputedStyle(document.documentElement)
        .getPropertyValue(colorRef.current.cssVarName)
        .trim()
      const rgb = computed ? parseCssColorToRgb(computed, fallback) : fallback
      const isDark = document.documentElement.dataset.mode === 'dark' ? 1 : 0
      cachedTheme = { rgb, isDark }
    }

    refreshThemeState()
    refreshThemeRef.current = refreshThemeState

    const resize = () => {
      const parent = canvas.parentElement
      const dpr = Math.min(window.devicePixelRatio || 1, 1.5)
      const w = parent ? parent.clientWidth : window.innerWidth
      const h = parent ? parent.clientHeight : window.innerHeight
      const cw = Math.max(1, Math.floor(w * dpr))
      const ch = Math.max(1, Math.floor(h * dpr))
      if (canvas.width !== cw || canvas.height !== ch) {
        canvas.width = cw
        canvas.height = ch
      }
      gl.viewport(0, 0, canvas.width, canvas.height)
    }

    const draw = () => {
      if (disposed || gl.isContextLost()) return
      const { rgb, isDark } = cachedTheme
      gl.clearColor(0, 0, 0, 0)
      gl.clear(gl.COLOR_BUFFER_BIT)
      gl.uniform2f(uRes, canvas.width, canvas.height)
      gl.uniform1f(uTime, elapsed)
      gl.uniform3f(uColor, rgb[0], rgb[1], rgb[2])
      gl.uniform1f(uIsDark, isDark)
      gl.uniform2f(uPointer, ptr.x, ptr.y)
      gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4)
    }

    const stopLoop = () => {
      if (rafId) {
        cancelAnimationFrame(rafId)
        rafId = 0
      }
    }

    const tick = (now: number) => {
      if (!shouldAnimate()) {
        stopLoop()
        draw()
        return
      }
      const dt = Math.min((now - lastTs) / 1000, 0.05)
      lastTs = now
      elapsed += dt
      ptr.x += (ptr.tx - ptr.x) * 0.04
      ptr.y += (ptr.ty - ptr.y) * 0.04
      draw()
      rafId = requestAnimationFrame(tick)
    }

    const syncLoop = () => {
      stopLoop()
      if (shouldAnimate()) {
        lastTs = performance.now()
        rafId = requestAnimationFrame(tick)
      } else {
        draw()
      }
    }

    triggerRenderRef.current = syncLoop

    const onPointerMove = (e: PointerEvent) => {
      if (!shouldAnimate()) return
      const rect = canvas.getBoundingClientRect()
      if (rect.width <= 0 || rect.height <= 0) return
      ptr.tx = (e.clientX - rect.left) / rect.width
      ptr.ty = 1 - (e.clientY - rect.top) / rect.height
    }

    const onResize = () => {
      resize()
      draw()
    }

    resize()
    syncLoop()

    const parentEl = canvas.parentElement
    let ro: ResizeObserver | null = null
    if (typeof ResizeObserver !== 'undefined' && parentEl) {
      ro = new ResizeObserver(onResize)
      ro.observe(parentEl)
    }

    const mo = new MutationObserver(() => {
      refreshThemeState()
      draw()
    })
    mo.observe(document.documentElement, {
      attributes: true,
      attributeFilter: ['data-mode', 'data-accent', 'class'],
    })

    window.addEventListener('resize', onResize)
    window.addEventListener('pointermove', onPointerMove, { passive: true })
    document.addEventListener('visibilitychange', syncLoop)
    motionQuery?.addEventListener('change', syncLoop)

    return () => {
      disposed = true
      triggerRenderRef.current = null
      refreshThemeRef.current = null
      stopLoop()
      ro?.disconnect()
      mo.disconnect()
      window.removeEventListener('resize', onResize)
      window.removeEventListener('pointermove', onPointerMove)
      document.removeEventListener('visibilitychange', syncLoop)
      motionQuery?.removeEventListener('change', syncLoop)
      canvas.removeEventListener('webglcontextlost', handleContextLost)
      gl.deleteBuffer(buf)
      gl.deleteProgram(program)
      gl.deleteShader(vs)
      gl.deleteShader(fs)
      gl.getExtension('WEBGL_lose_context')?.loseContext()
    }
  }, [])

  return (
    <canvas
      ref={canvasRef}
      aria-hidden="true"
      style={{ opacity }}
      className={cn('pointer-events-none absolute inset-0 block size-full', className)}
    />
  )
}

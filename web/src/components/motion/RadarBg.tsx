import { useEffect, useRef, useState } from 'react'
import { useReducedMotion } from 'motion/react'
import { cn } from '@/lib/cn'

export interface RadarBgProps {
  /** CSS variable name for the radar sweep tint (defaults to `--cds-interact`). */
  cssVarName?: string
  /** Fallback hex color when CSS var cannot be parsed. */
  accentHex?: string
  /** Overall opacity of the radar layer (kept subtle for scanning/empty states). */
  opacity?: number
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
precision mediump float;
in vec2 v_uv;
out vec4 fragColor;

uniform vec2 u_res;
uniform float u_time;
uniform vec3 u_color;

const float PI = 3.14159265359;
const float TWO_PI = 6.28318530718;

void main() {
  vec2 centered = v_uv - 0.5;
  float aspect = u_res.x / max(u_res.y, 1.0);
  centered.x *= aspect;

  float r = length(centered);
  float angle = atan(centered.y, centered.x);
  float sweep = mod(u_time * 0.85, TWO_PI) - PI;

  // Sweep trail angular distance
  float diff = mod(angle - sweep + TWO_PI, TWO_PI);
  float trail = smoothstep(1.35, 0.0, diff) * step(r, 0.48);

  // Concentric range rings
  float ringFreq = abs(fract(r * 8.5) - 0.5);
  float rings = (1.0 - smoothstep(0.0, 0.025, ringFreq)) * step(r, 0.48) * 0.35;

  // Subtle crosshairs
  float crossH = (1.0 - smoothstep(0.0, 0.004, abs(centered.y))) * step(r, 0.48) * 0.22;
  float crossV = (1.0 - smoothstep(0.0, 0.004, abs(centered.x))) * step(r, 0.48) * 0.22;

  float outerMask = 1.0 - smoothstep(0.45, 0.49, r);
  float alpha = (trail * 0.42 + rings + crossH + crossV) * outerMask;
  fragColor = vec4(u_color, clamp(alpha, 0.0, 1.0));
}
`

function parseCssRgb(input: string, fallback: [number, number, number]): [number, number, number] {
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
  if (m) return [Number(m[1]) / 255, Number(m[2]) / 255, Number(m[3]) / 255]
  return fallback
}

function compile(gl: WebGL2RenderingContext, type: number, src: string): WebGLShader | null {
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
 * Zero-WebGL SVG/CSS radar fallback used when WebGL2 is unavailable, context is lost,
 * or `prefers-reduced-motion: reduce` is active.
 */
function StaticRadarFallback({ opacity, className }: { opacity: number; className?: string }) {
  return (
    <div
      aria-hidden="true"
      style={{ opacity }}
      className={cn('pointer-events-none flex items-center justify-center overflow-hidden', className)}
    >
      <svg viewBox="0 0 240 240" className="h-full w-full max-w-[260px] text-[var(--cds-interact)]">
        <circle cx="120" cy="120" r="100" fill="none" stroke="currentColor" strokeOpacity="0.18" strokeWidth="1" />
        <circle cx="120" cy="120" r="68" fill="none" stroke="currentColor" strokeOpacity="0.15" strokeWidth="1" />
        <circle cx="120" cy="120" r="36" fill="none" stroke="currentColor" strokeOpacity="0.14" strokeWidth="1" />
        <line x1="20" y1="120" x2="220" y2="120" stroke="currentColor" strokeOpacity="0.12" strokeWidth="1" />
        <line x1="120" y1="20" x2="120" y2="220" stroke="currentColor" strokeOpacity="0.12" strokeWidth="1" />
        <path
          d="M120,120 L120,20 A100,100 0 0,1 206,70 Z"
          fill="currentColor"
          fillOpacity="0.08"
        />
      </svg>
    </div>
  )
}

/**
 * React Bits `Backgrounds/Radar` 0-dep WebGL2 strictly for empty/scanning states.
 * - Never mount behind live ECharts or data tables.
 * - Pauses rAF on `document.hidden`.
 * - Calls `gl.getExtension('WEBGL_lose_context')?.loseContext()` on unmount.
 * - Falls back cleanly to zero-WebGL SVG/CSS on `webglcontextlost` or reduced motion.
 */
export function RadarBg({
  cssVarName = '--cds-interact',
  accentHex = '#1098AD',
  opacity = 0.55,
  className,
}: RadarBgProps) {
  const reduce = Boolean(useReducedMotion())
  const canvasRef = useRef<HTMLCanvasElement>(null)
  const [fallback, setFallback] = useState(false)

  useEffect(() => {
    if (reduce || fallback) return
    const canvas = canvasRef.current
    if (!canvas) return

    let gl: WebGL2RenderingContext | null = null
    try {
      gl = canvas.getContext('webgl2', { alpha: true, antialias: false, depth: false, stencil: false })
    } catch {
      gl = null
    }
    if (!gl) {
      queueMicrotask(() => setFallback(true))
      return
    }

    const onLost = (e: Event) => {
      e.preventDefault()
      setFallback(true)
    }
    canvas.addEventListener('webglcontextlost', onLost)

    const vs = compile(gl, gl.VERTEX_SHADER, VERT_SRC)
    const fs = compile(gl, gl.FRAGMENT_SHADER, FRAG_SRC)
    if (!vs || !fs) {
      canvas.removeEventListener('webglcontextlost', onLost)
      gl.getExtension('WEBGL_lose_context')?.loseContext()
      queueMicrotask(() => setFallback(true))
      return
    }

    const program = gl.createProgram()
    if (!program) {
      gl.deleteShader(vs)
      gl.deleteShader(fs)
      canvas.removeEventListener('webglcontextlost', onLost)
      gl.getExtension('WEBGL_lose_context')?.loseContext()
      queueMicrotask(() => setFallback(true))
      return
    }

    gl.attachShader(program, vs)
    gl.attachShader(program, fs)
    gl.linkProgram(program)
    if (!gl.getProgramParameter(program, gl.LINK_STATUS)) {
      gl.deleteProgram(program)
      gl.deleteShader(vs)
      gl.deleteShader(fs)
      canvas.removeEventListener('webglcontextlost', onLost)
      gl.getExtension('WEBGL_lose_context')?.loseContext()
      queueMicrotask(() => setFallback(true))
      return
    }

    const buffer = gl.createBuffer()
    gl.bindBuffer(gl.ARRAY_BUFFER, buffer)
    gl.bufferData(gl.ARRAY_BUFFER, new Float32Array([-1, -1, 1, -1, -1, 1, 1, 1]), gl.STATIC_DRAW)

    const posLoc = gl.getAttribLocation(program, 'a_pos')
    const uRes = gl.getUniformLocation(program, 'u_res')
    const uTime = gl.getUniformLocation(program, 'u_time')
    const uColor = gl.getUniformLocation(program, 'u_color')

    gl.useProgram(program)
    gl.enableVertexAttribArray(posLoc)
    gl.vertexAttribPointer(posLoc, 2, gl.FLOAT, false, 0, 0)
    gl.enable(gl.BLEND)
    gl.blendFunc(gl.SRC_ALPHA, gl.ONE_MINUS_SRC_ALPHA)

    const readTint = () => {
      const val = getComputedStyle(document.documentElement).getPropertyValue(cssVarName)
      return parseCssRgb(val || accentHex, [0.06, 0.6, 0.68])
    }

    const resize = () => {
      if (!gl) return
      const dpr = Math.min(window.devicePixelRatio || 1, 1.5)
      const w = Math.max(1, Math.floor(canvas.clientWidth * dpr))
      const h = Math.max(1, Math.floor(canvas.clientHeight * dpr))
      if (canvas.width !== w || canvas.height !== h) {
        canvas.width = w
        canvas.height = h
      }
      gl.viewport(0, 0, w, h)
      gl.uniform2f(uRes, w, h)
    }

    resize()
    const ro = typeof ResizeObserver !== 'undefined' ? new ResizeObserver(resize) : null
    ro?.observe(canvas)

    let rafId = 0
    const start = performance.now()
    let lastTint = readTint()
    let tintTick = 0

    const renderFrame = (now: number) => {
      if (!gl || document.hidden) {
        rafId = 0
        return
      }
      if (tintTick++ % 60 === 0) lastTint = readTint()
      gl.clearColor(0, 0, 0, 0)
      gl.clear(gl.COLOR_BUFFER_BIT)
      gl.uniform1f(uTime, (now - start) / 1000)
      gl.uniform3f(uColor, lastTint[0], lastTint[1], lastTint[2])
      gl.drawArrays(gl.TRIANGLE_STRIP, 0, 4)
      rafId = requestAnimationFrame(renderFrame)
    }

    const onVisibility = () => {
      if (document.hidden) {
        if (rafId) {
          cancelAnimationFrame(rafId)
          rafId = 0
        }
      } else if (!rafId) {
        rafId = requestAnimationFrame(renderFrame)
      }
    }

    document.addEventListener('visibilitychange', onVisibility)
    if (!document.hidden) rafId = requestAnimationFrame(renderFrame)

    return () => {
      if (rafId) cancelAnimationFrame(rafId)
      document.removeEventListener('visibilitychange', onVisibility)
      ro?.disconnect()
      canvas.removeEventListener('webglcontextlost', onLost)
      if (gl) {
        gl.deleteBuffer(buffer)
        gl.deleteProgram(program)
        gl.deleteShader(vs)
        gl.deleteShader(fs)
        gl.getExtension('WEBGL_lose_context')?.loseContext()
      }
    }
  }, [accentHex, cssVarName, fallback, reduce])

  if (reduce || fallback) {
    return <StaticRadarFallback opacity={opacity} className={className} />
  }

  return (
    <canvas
      ref={canvasRef}
      aria-hidden="true"
      style={{ opacity }}
      className={cn('pointer-events-none block h-full w-full', className)}
    />
  )
}

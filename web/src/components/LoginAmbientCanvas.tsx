import { useCallback, useEffect, useState } from 'react'
import { DottedGlowBg } from './motion/DottedGlowBg'
import { NoiseOverlay } from './motion/NoiseOverlay'
import { TopographyBg } from './motion/TopographyBg'
import type { AccentTheme, ResolvedTheme } from '../theme'

interface LoginAmbientCanvasProps {
  resolvedTheme: ResolvedTheme
  accentTheme: AccentTheme
  calm: boolean
}

function getAccentFallbackHex(resolvedTheme: ResolvedTheme, accentTheme: AccentTheme): string {
  const isDark = resolvedTheme === 'dark'
  if (accentTheme === 'terracotta') return isDark ? '#E07A59' : '#B85030'
  if (accentTheme === 'ink') return isDark ? '#E2E8F0' : '#0F172A'
  return isDark ? '#1098AD' : '#0B7285'
}

function readReducedMotion(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

/**
 * 登录页单槽环境背景画布（CDS 4.0）：
 * - 标准模式挂载 `React Bits Backgrounds/Topography`（<=1 WebGL2 上下文，卸载强制 `loseContext()`）+ `NoiseOverlay`（4% 胶片颗粒）；
 * - 在静谧模式（calm）、`prefers-reduced-motion: reduce` 或 `webglcontextlost` 发生时，自动降级为零 WebGL 的 `DottedGlowBg`；
 * - 动态跟随深/浅模式与精密青（teal）/ 赤陶橙（terracotta）/ 墨韵黑（ink）交互主色。
 */
export function LoginAmbientCanvas({ resolvedTheme, accentTheme, calm }: LoginAmbientCanvasProps) {
  const [osReducedMotion, setOsReducedMotion] = useState<boolean>(() => readReducedMotion())
  const [webglFailed, setWebglFailed] = useState(false)

  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mql = window.matchMedia('(prefers-reduced-motion: reduce)')
    const onChange = (e: MediaQueryListEvent) => setOsReducedMotion(e.matches)
    mql.addEventListener('change', onChange)
    return () => mql.removeEventListener('change', onChange)
  }, [])

  const handleContextLost = useCallback(() => {
    setWebglFailed(true)
  }, [])

  const accentHex = getAccentFallbackHex(resolvedTheme, accentTheme)
  const useFallback = calm || osReducedMotion || webglFailed

  return (
    <div className="kubea-login-canvas" aria-hidden="true">
      {useFallback ? (
        <DottedGlowBg
          calm={calm || osReducedMotion}
          glowColorVar="--cds-interact"
          glowFallbackHex={accentHex}
        />
      ) : (
        <>
          <TopographyBg
            cssVarName="--cds-interact"
            accentHex={accentHex}
            opacity={resolvedTheme === 'dark' ? 0.18 : 0.14}
            calm={calm}
            onContextLost={handleContextLost}
          />
          <NoiseOverlay opacity={0.04} />
        </>
      )}
    </div>
  )
}

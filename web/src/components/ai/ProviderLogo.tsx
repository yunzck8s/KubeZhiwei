// 离线矢量供应商图标组件（@lobehub/icons-static-svg 静态打包内嵌，零外部网络请求，兼容 CDS 2.0 深浅双模）。
import type { CSSProperties } from 'react'
import claudeColorUrl from '@lobehub/icons-static-svg/icons/claude-color.svg'
import deepseekColorUrl from '@lobehub/icons-static-svg/icons/deepseek-color.svg'
import doubaoColorUrl from '@lobehub/icons-static-svg/icons/doubao-color.svg'
import kimiMonoUrl from '@lobehub/icons-static-svg/icons/kimi.svg'
import minimaxColorUrl from '@lobehub/icons-static-svg/icons/minimax-color.svg'
import ollamaMonoUrl from '@lobehub/icons-static-svg/icons/ollama.svg'
import openaiMonoUrl from '@lobehub/icons-static-svg/icons/openai.svg'
import openrouterMonoUrl from '@lobehub/icons-static-svg/icons/openrouter.svg'
import qwenColorUrl from '@lobehub/icons-static-svg/icons/qwen-color.svg'
import siliconcloudColorUrl from '@lobehub/icons-static-svg/icons/siliconcloud-color.svg'
import zhipuColorUrl from '@lobehub/icons-static-svg/icons/zhipu-color.svg'
import { resolveProviderLogo, type ProviderLogoKey } from '../../lib/providerTemplates'

export type { ProviderLogoKey }

const COLOR_ICON_URLS: Partial<Record<ProviderLogoKey, string>> = {
  claude: claudeColorUrl,
  bailian: qwenColorUrl,
  deepseek: deepseekColorUrl,
  glm: zhipuColorUrl,
  minimax: minimaxColorUrl,
  doubao: doubaoColorUrl,
  siliconflow: siliconcloudColorUrl,
}

const MONO_MASK_URLS: Partial<Record<ProviderLogoKey, string>> = {
  openai: openaiMonoUrl,
  ollama: ollamaMonoUrl,
  kimi: kimiMonoUrl,
  openrouter: openrouterMonoUrl,
}

function GatewayHexIcon({ size }: { size: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      aria-hidden="true"
      style={{ flexShrink: 0, display: 'block' }}
    >
      <polygon
        points="12,2.8 19.9,7.4 19.9,16.6 12,21.2 4.1,16.6 4.1,7.4"
        stroke="#0D9488"
        strokeWidth="1.75"
        strokeLinejoin="round"
      />
      <path
        d="M12 12V6.4M12 12L16.9 14.8M12 12L7.1 14.8"
        stroke="#14B8A6"
        strokeWidth="1.7"
        strokeLinecap="round"
      />
      <circle cx="12" cy="12" r="2.2" fill="#0D9488" />
      <circle cx="12" cy="6.1" r="1.4" fill="#14B8A6" />
      <circle cx="17.1" cy="15.0" r="1.4" fill="#14B8A6" />
      <circle cx="6.9" cy="15.0" r="1.4" fill="#14B8A6" />
    </svg>
  )
}

export function ProviderLogo({
  logo,
  provider,
  size = 18,
}: {
  logo?: ProviderLogoKey | null
  provider?: { logo?: string; template?: string } | null
  size?: number
}) {
  const key = logo !== undefined ? logo : resolveProviderLogo(provider)
  if (!key) return null

  if (key === 'gateway') {
    return <GatewayHexIcon size={size} />
  }

  const colorUrl = COLOR_ICON_URLS[key]
  if (colorUrl) {
    return (
      <img
        src={colorUrl}
        alt=""
        aria-hidden="true"
        width={size}
        height={size}
        draggable={false}
        style={{
          width: size,
          height: size,
          display: 'block',
          flexShrink: 0,
          objectFit: 'contain',
        }}
      />
    )
  }

  const monoUrl = MONO_MASK_URLS[key]
  if (!monoUrl) return null

  const maskValue = `url("${monoUrl}")`
  const maskStyle: CSSProperties = {
    width: size,
    height: size,
    display: 'inline-block',
    flexShrink: 0,
    color: 'var(--cds-text-primary)',
    backgroundColor: 'currentColor',
    WebkitMaskImage: maskValue,
    maskImage: maskValue,
    WebkitMaskRepeat: 'no-repeat',
    maskRepeat: 'no-repeat',
    WebkitMaskPosition: 'center',
    maskPosition: 'center',
    WebkitMaskSize: 'contain',
    maskSize: 'contain',
  }

  return <span aria-hidden="true" style={maskStyle} />
}

// 登录页 —— 平台自建账号密码与会话认证（PostgreSQL IAM 用户 + Valkey/Redis 锁定保护与短时票据体系）。
// 登录成功将 32B 不透明 Session Token 存入 localStorage（见 api/auth.ts），并支持首次登录强制改密跳转。
import { useEffect, useRef, useState } from 'react'
import type { PointerEvent as ReactPointerEvent } from 'react'
import { Moon, SlidersHorizontal, Sun } from 'lucide-react'
import { z } from 'zod'
import { motion } from 'motion/react'
import { setRole, setToken } from '../api/auth'
import { PLATFORM_NAME, BrandAnimatedLogo, BrandLogo } from '../components/BrandLogo'
import { LoginAmbientCanvas } from '../components/LoginAmbientCanvas'
import { BlurText } from '../components/motion/BlurText'
import { DecryptedText } from '../components/motion/DecryptedText'
import { GlareHover } from '../components/motion/GlareHover'
import { SegmentedControl } from '../components/cds/SegmentedControl'
import { StatusDot } from '../components/cds/StatusIndicators'
import type { StatusDotKind } from '../components/cds/StatusIndicators'
import { CdsButton } from '../components/ui'
import { Alert } from '../components/ui/alert'
import { Form, FormField, useZodForm } from '../components/ui/form'
import { Input, PasswordInput } from '../components/ui/input'
import { Popover, PopoverContent, PopoverTrigger } from '../components/ui/popover'
import { Text, Title } from '../components/ui/typography'
import { useApp } from '../context/AppContext'
import { rise, scaleIn, staggerParent } from '../lib/motion'
import { ACCENT_THEME_META } from '../theme'
import type { AccentTheme, ResolvedTheme } from '../theme'

// 校验文案与迁移前一字不差：账号必填且不能全是空白，密码必填（密码不 trim，空白也算有值）
const loginSchema = z.object({
  username: z.string().refine((v) => v.trim() !== '', '请输入账号'),
  password: z.string().min(1, '请输入密码'),
})
type LoginValues = { username: string; password: string }
type LoginMotionMode = 'vivid' | 'calm'

const LOGIN_MOTION_STORAGE_KEY = 'kubea_login_motion'

interface LoginResponsePayload {
  msg?: string
  data?: {
    token?: string
    role?: string
    must_change_password?: boolean
    retry_after_seconds?: number
    retry_after_minutes?: number
  }
}

interface CapabilityItem {
  kind: StatusDotKind
  title: string
  description: string
}

const CAPABILITIES: readonly CapabilityItem[] = [
  {
    kind: 'ready',
    title: '多集群统一管控',
    description: '工作负载、节点运维与细粒度 RBAC 权限隔离',
  },
  {
    kind: 'running',
    title: '网关 SLA 与全链路追踪',
    description: '原生 eBPF / OTLP 拓扑、火焰图与实时日志检索',
  },
  {
    kind: 'warning',
    title: '隔离式 OOM 自动诊断',
    description: '内存溢出瞬间自动 Dump 现场并保留诊断快照',
  },
  {
    kind: 'clay',
    title: '知微台根因推理',
    description: '多智能体 MCP 协同排查、经验沉淀与受控自愈执行',
  },
]

const HERO_SEGMENTS = [
  { text: '精密可观测，洞见每一' },
  { text: 'millisecond', className: 'kubea-login-hero-serif' },
] as const

function readPrefersReducedMotion(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return false
  return window.matchMedia('(prefers-reduced-motion: reduce)').matches
}

function readInitialLoginMotion(): LoginMotionMode {
  try {
    const saved = localStorage.getItem(LOGIN_MOTION_STORAGE_KEY)
    if (saved === 'vivid' || saved === 'calm') return saved
  } catch {
    /* ignore */
  }
  return readPrefersReducedMotion() ? 'calm' : 'vivid'
}

function saveLoginMotion(mode: LoginMotionMode): void {
  try {
    localStorage.setItem(LOGIN_MOTION_STORAGE_KEY, mode)
  } catch {
    /* ignore */
  }
}

export function Login() {
  const { resolvedTheme, accentTheme, setThemePreference, setAccentTheme } = useApp()
  const [motionMode, setMotionMode] = useState<LoginMotionMode>(() => readInitialLoginMotion())
  const [osReducedMotion, setOsReducedMotion] = useState<boolean>(() => readPrefersReducedMotion())
  const [err, setErr] = useState('')
  const [errType, setErrType] = useState<'error' | 'warning'>('error')
  const [loading, setLoading] = useState(false)
  const cardHostRef = useRef<HTMLDivElement>(null)
  const formHostRef = useRef<HTMLDivElement>(null)
  // 迁移前 antd Form 在输入变化时校验（输入后清空立刻报「请输入…」），所以用 onChange；不弹提示，错误显示在字段下
  const form = useZodForm(loginSchema, {
    mode: 'onChange',
    shouldFocusError: false,
    defaultValues: { username: '', password: '' },
  })
  const { submitCount } = form.formState

  // 提交校验失败：聚焦第一个出错的输入框
  useEffect(() => {
    if (submitCount > 0) formHostRef.current?.querySelector<HTMLElement>('input[aria-invalid="true"]')?.focus()
  }, [submitCount])

  useEffect(() => {
    if (typeof window.matchMedia !== 'function') return
    const mql = window.matchMedia('(prefers-reduced-motion: reduce)')
    const onChange = (e: MediaQueryListEvent) => setOsReducedMotion(e.matches)
    mql.addEventListener('change', onChange)
    return () => mql.removeEventListener('change', onChange)
  }, [])

  const vivid = motionMode !== 'calm' && !osReducedMotion
  const currentAccentMeta = ACCENT_THEME_META[accentTheme]

  const handleMotionChange = (next: LoginMotionMode) => {
    setMotionMode(next)
    saveLoginMotion(next)
  }

  const handleCardPointerMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    if (!vivid || e.pointerType !== 'mouse') return
    const el = cardHostRef.current
    if (!el) return
    const rect = el.getBoundingClientRect()
    el.style.setProperty('--login-spot-x', `${Math.round(e.clientX - rect.left)}px`)
    el.style.setProperty('--login-spot-y', `${Math.round(e.clientY - rect.top)}px`)
    el.style.setProperty('--login-spot-opacity', '1')
  }

  const handleCardPointerLeave = () => {
    const el = cardHostRef.current
    if (!el) return
    el.style.setProperty('--login-spot-opacity', '0')
  }

  const submit = async ({ username, password }: LoginValues) => {
    if (loading) return
    setErr('')
    setErrType('error')
    setLoading(true)
    try {
      const resp = await fetch('/api/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
        body: JSON.stringify({ username: username.trim(), password }),
      })
      const j = (await resp.json().catch(() => null)) as LoginResponsePayload | null
      if (resp.status === 429) {
        setErrType('warning')
        const headerSec = Number(resp.headers.get('Retry-After') || 0)
        const sec = j?.data?.retry_after_seconds ?? (headerSec > 0 ? headerSec : 0)
        const mins = j?.data?.retry_after_minutes ?? (sec > 0 ? Math.ceil(sec / 60) : 0)
        const hint =
          sec > 0 && sec < 60
            ? `，请约 ${sec} 秒后再试`
            : mins > 0
              ? `，请约 ${mins} 分钟后再试`
              : '，请稍后再试'
        throw new Error(j?.msg || `登录失败次数过多，账号已临时锁定${hint}`)
      }
      if (!resp.ok) throw new Error(j?.msg || `登录失败 (${resp.status})`)
      const token = j?.data?.token
      if (!token) throw new Error('后端未返回访问 token')
      setToken(token)
      setRole(j?.data?.role ?? 'admin')
      // 整页跳转而非 SPA navigate：保证首次进入控制台按新登录身份初始化 AuthContext 与多集群状态；
      // 首次登录或被管理员重置密码后强制进入个人设置页修改密码。
      const base = import.meta.env.BASE_URL.endsWith('/')
        ? import.meta.env.BASE_URL
        : `${import.meta.env.BASE_URL}/`
      const target = j?.data?.must_change_password ? `${base}profile` : import.meta.env.BASE_URL
      window.location.assign(target)
    } catch (e) {
      setErr((e as Error).message)
    } finally {
      setLoading(false)
    }
  }

  return (
    <div className="cds-page-enter kubea-login-stage" data-motion={motionMode}>
      <div className="kubea-login-dot-grid" aria-hidden="true" />
      <LoginAmbientCanvas resolvedTheme={resolvedTheme} accentTheme={accentTheme} calm={!vivid} />

      <main className="kubea-login-shell">
        <section className="kubea-login-brand-pane" aria-label="平台概览">
          <header className="kubea-login-brand-top">
            <span className="kubea-login-badge">
              <StatusDot kind="running" pulse={vivid} />
              <span>KubeZhiwei Telemetry · v4</span>
            </span>
          </header>

          <motion.div
            className="kubea-login-hero"
            variants={staggerParent(0.055)}
            initial={vivid ? 'hidden' : false}
            animate="show"
          >
            <div className="flex flex-col items-start gap-4">
              <motion.div variants={scaleIn} className="inline-flex items-center">
                <BrandAnimatedLogo
                  variant="hero"
                  height={56}
                  orbColor="var(--cds-clay)"
                  ariaLabel="KubeZhiwei"
                  className="py-1"
                />
              </motion.div>

              <motion.div variants={rise} className="flex flex-col gap-3">
                <BlurText
                  as="h1"
                  className="kubea-login-hero-title"
                  segments={HERO_SEGMENTS}
                  disabled={!vivid}
                />
                <p className="kubea-login-hero-subtitle">
                  统一纳管多集群基础设施、网关 SLA 实时监控与链路追踪、隔离式 OOM 自动 Dump 及知微台根因推理引擎。
                </p>
              </motion.div>
            </div>

            <motion.div variants={rise} className="kubea-login-matrix">
              {CAPABILITIES.map((item) => (
                <div key={item.title} className="kubea-login-cell">
                  <div className="flex items-center gap-2 text-body font-semibold text-[var(--cds-text-primary)]">
                    <StatusDot
                      kind={item.kind}
                      pulse={!vivid ? false : item.kind === 'running' ? true : undefined}
                    />
                    <span>{item.title}</span>
                  </div>
                  <span className="text-footnote text-[var(--cds-text-tertiary)]">{item.description}</span>
                </div>
              ))}
            </motion.div>

            <motion.div variants={rise} className="kubea-login-telemetry">
              <div className="flex items-center gap-3 font-mono text-caption text-[var(--cds-text-muted)] tabular-nums">
                <DecryptedText text="TLS 1.3 · SESSION GUARD" disabled={!vivid} />
                <span aria-hidden="true" className="h-2.5 w-px bg-[var(--cds-border)]" />
                <DecryptedText text="MULTI-CLUSTER · RBAC" disabled={!vivid} />
              </div>
            </motion.div>
          </motion.div>

          <footer className="kubea-login-brand-footer">
            <span>{PLATFORM_NAME}</span>
          </footer>
        </section>

        <section className="kubea-login-auth-pane" aria-label="控制台登录">
          <header className="kubea-login-auth-top">
            <Popover>
              <PopoverTrigger className="kubea-login-appearance-trigger" aria-label="外观设置">
                <span
                  aria-hidden="true"
                  style={{
                    background:
                      resolvedTheme === 'dark' ? currentAccentMeta.dotDark : currentAccentMeta.dotLight,
                  }}
                  className="inline-block size-2 rounded-full"
                />
                <SlidersHorizontal size={13} aria-hidden="true" />
                <span>外观</span>
              </PopoverTrigger>
              <PopoverContent align="end" sideOffset={8} className="w-[292px] max-w-[calc(100vw-24px)] p-3">
                <div className="flex flex-col gap-3">
                  <div className="flex flex-col gap-1.5">
                    <span className="text-caption font-medium text-[var(--cds-text-muted)]">界面主题</span>
                    <SegmentedControl<ResolvedTheme>
                      size="sm"
                      layoutId="login-theme-pill"
                      aria-label="界面主题"
                      block
                      value={resolvedTheme}
                      onChange={(mode) => setThemePreference(mode)}
                      options={[
                        { value: 'dark', label: '深色', icon: <Moon size={11} /> },
                        { value: 'light', label: '浅色', icon: <Sun size={11} /> },
                      ]}
                    />
                  </div>

                  <div className="flex flex-col gap-1.5">
                    <span className="text-caption font-medium text-[var(--cds-text-muted)]">强调主色</span>
                    <SegmentedControl<AccentTheme>
                      size="sm"
                      layoutId="login-accent-pill"
                      aria-label="强调主色"
                      block
                      value={accentTheme}
                      onChange={(next) => setAccentTheme(next)}
                      options={(['teal', 'terracotta', 'ink'] as const).map((key) => {
                        const meta = ACCENT_THEME_META[key]
                        return {
                          value: key,
                          label: meta.label,
                          icon: (
                            <span
                              aria-hidden="true"
                              style={{
                                background: resolvedTheme === 'dark' ? meta.dotDark : meta.dotLight,
                              }}
                              className="inline-block size-[7px] rounded-full"
                            />
                          ),
                        }
                      })}
                    />
                  </div>

                  <div className="flex flex-col gap-1.5">
                    <span className="text-caption font-medium text-[var(--cds-text-muted)]">动效偏好</span>
                    <SegmentedControl<LoginMotionMode>
                      size="sm"
                      layoutId="login-motion-pill"
                      block
                      value={motionMode}
                      onChange={handleMotionChange}
                      options={[
                        { value: 'vivid', label: '标准动效' },
                        { value: 'calm', label: '静谧模式' },
                      ]}
                    />
                  </div>
                </div>
              </PopoverContent>
            </Popover>
          </header>

          <div className="kubea-login-auth-body">
            <div
              ref={cardHostRef}
              className="kubea-login-card-host"
              onPointerMove={handleCardPointerMove}
              onPointerLeave={handleCardPointerLeave}
            >
              <div data-slot="login-card" className="kubea-login-card">
                <div className="relative z-[1] px-[30px] pb-[26px] pt-8">
                  <div className="kubea-login-specular" aria-hidden="true" />
                  <div className="kubea-login-card-aura" aria-hidden="true" />

                  <div className="mb-[22px] flex flex-col items-center text-center">
                    <BrandLogo height={36} className="mb-3.5" />
                    <Title
                      level={2}
                      className="m-0 whitespace-nowrap font-sans text-title font-semibold tracking-[-0.02em] text-[var(--cds-text-primary)]"
                    >
                      {PLATFORM_NAME}
                    </Title>
                    <Text type="secondary" size="footnote" className="mt-1">
                      请使用平台账号登录控制台
                    </Text>
                  </div>

                  {err && <Alert tone={errType} title={err} showIcon className="mb-4" />}

                  <div ref={formHostRef}>
                    <Form form={form} onSubmit={submit}>
                      <FormField<LoginValues, 'username'>
                        name="username"
                        label="账号"
                        render={({ field, controlProps }) => (
                          <Input
                            {...controlProps}
                            size="large"
                            placeholder="请输入账号"
                            autoFocus
                            autoComplete="username"
                            value={field.value}
                            onChange={field.onChange}
                            onBlur={field.onBlur}
                          />
                        )}
                      />
                      <FormField<LoginValues, 'password'>
                        name="password"
                        label="密码"
                        render={({ field, controlProps }) => (
                          <PasswordInput
                            {...controlProps}
                            size="large"
                            placeholder="••••••••"
                            autoComplete="current-password"
                            value={field.value}
                            onChange={field.onChange}
                            onBlur={field.onBlur}
                          />
                        )}
                      />
                      <GlareHover disabled={!vivid || loading} className="mt-1 w-full">
                        <CdsButton type="submit" variant="primary" size="lg" loading={loading} className="w-full">
                          {loading ? '登录中…' : '登 录'}
                        </CdsButton>
                      </GlareHover>
                    </Form>
                  </div>

                  <div className="kubea-login-card-footer">
                    <span>会话令牌与防爆破锁定保护</span>
                    <span className="font-mono">Zhiwei IAM</span>
                  </div>
                </div>
              </div>
            </div>
          </div>

          <footer className="kubea-login-auth-footer">
            <span className="kubea-login-auth-footer-platform">{PLATFORM_NAME}</span>
            <span className="font-mono tabular-nums">KubeZhiwei Console</span>
          </footer>
        </section>
      </main>
    </div>
  )
}

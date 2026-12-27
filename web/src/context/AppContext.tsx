import { createContext, useCallback, useContext, useEffect, useMemo, useState } from 'react'
import type { ReactNode } from 'react'
import { getClusters, getNamespaces } from '../api/k8s'
import { getToken } from '../api/auth'
import { useOptionalAuth } from './AuthContext'
import { ACCENT_THEME_ORDER, isAccentTheme, normalizeAccentTheme } from '../theme'
import type { AccentTheme, DensityMode, ResolvedTheme, ThemePreference } from '../theme'
import { publishSyncEvent, useSyncChannel } from '../lib/broadcast'

export interface NsOption {
  v: string
  label: string
}

interface AppState {
  /** 已授权且当前选中的集群列表 */
  clusters: string[]
  /** 当前选中的集群名（持久化至 localStorage['kubea-cluster']，随 RBAC 授权列表校验） */
  cluster: string
  /** 展示用集群名（多集群与单集群均取当前生效集群名） */
  clusterLabel: string
  namespace: string
  /** 命名空间下拉项（来自 /api/k8s/namespaces，"" = 全部/全部已授权） */
  namespaceOptions: NsOption[]
  /** 递增的刷新令牌：变化时各视图重新拉取数据 */
  refreshToken: number
  /** 主题偏好（'dark' | 'light' | 'system'，默认 'dark'） */
  themePreference: ThemePreference
  /** 实际解析出的主题模式（'dark' | 'light'） */
  resolvedTheme: ResolvedTheme
  /** 交互主色调（'teal' 精密青 | 'terracotta' 赤陶橙 | 'ink' 墨韵黑，默认 'teal'） */
  accentTheme: AccentTheme
  /** 界面密度（'comfortable' | 'compact'，默认 'comfortable'） */
  density: DensityMode
  setCluster: (cluster: string) => void
  setNamespace: (ns: string) => void
  refresh: () => void
  setThemePreference: (p: ThemePreference) => void
  toggleTheme: () => void
  setAccentTheme: (a: AccentTheme) => void
  toggleAccentTheme: () => void
  setDensity: (d: DensityMode) => void
}

const AppContext = createContext<AppState | null>(null)

const CLUSTER_STORAGE_KEY = 'kubea-cluster'
const THEME_STORAGE_KEY = 'kubea_theme_mode'
const ACCENT_STORAGE_KEY = 'kubea_accent_theme'
const DENSITY_STORAGE_KEY = 'kubea_density'

function readInitialCluster(): string {
  try {
    return localStorage.getItem(CLUSTER_STORAGE_KEY) ?? ''
  } catch {
    return ''
  }
}

function saveStoredCluster(next: string): void {
  try {
    if (next) localStorage.setItem(CLUSTER_STORAGE_KEY, next)
    else localStorage.removeItem(CLUSTER_STORAGE_KEY)
  } catch {
    /* ignore */
  }
}

function readInitialThemePreference(): ThemePreference {
  try {
    const raw = localStorage.getItem(THEME_STORAGE_KEY)
    if (raw === 'dark' || raw === 'light' || raw === 'system') return raw
  } catch {
    /* ignore */
  }
  return 'dark'
}

function readInitialAccentTheme(): AccentTheme {
  try {
    const raw = localStorage.getItem(ACCENT_STORAGE_KEY)
    if (raw === 'cobalt') {
      try {
        localStorage.setItem(ACCENT_STORAGE_KEY, 'teal')
      } catch {
        /* ignore */
      }
      return 'teal'
    }
    if (isAccentTheme(raw)) return raw
  } catch {
    /* ignore */
  }
  return 'teal'
}

function readInitialDensity(): DensityMode {
  try {
    const raw = localStorage.getItem(DENSITY_STORAGE_KEY)
    if (raw === 'comfortable' || raw === 'compact') return raw
  } catch {
    /* ignore */
  }
  return 'comfortable'
}

function getSystemDark(): boolean {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return true
  return window.matchMedia('(prefers-color-scheme: dark)').matches
}

function resolveThemeMode(pref: ThemePreference, systemDark: boolean): ResolvedTheme {
  if (pref === 'system') return systemDark ? 'dark' : 'light'
  return pref
}

function applyRootDataset(mode: ResolvedTheme, density: DensityMode, accent: AccentTheme) {
  if (typeof document === 'undefined') return
  const root = document.documentElement
  root.dataset.mode = mode
  root.dataset.density = density
  root.dataset.accent = accent
  root.classList.toggle('dark', mode === 'dark')
  root.style.colorScheme = mode
}

// 模块加载阶段立即同步一次，防止首屏闪烁 (FOUC)
applyRootDataset(
  resolveThemeMode(readInitialThemePreference(), getSystemDark()),
  readInitialDensity(),
  readInitialAccentTheme(),
)

export function AppProvider({ children }: { children: ReactNode }) {
  const auth = useOptionalAuth()
  const isLoginRoute = typeof window !== 'undefined' && window.location.pathname.endsWith('/login')
  const isAuthenticated = auth ? auth.authenticated : Boolean(getToken())
  const canQueryCluster = isAuthenticated && !isLoginRoute
  const authIdentityKey = auth?.me
    ? `${auth.me.user.id}:${auth.me.is_super_admin}:${auth.allowedClusters.join(',')}`
    : ''

  const [clusters, setClusters] = useState<string[]>([])
  const [clustersLoaded, setClustersLoaded] = useState(false)
  const [cluster, setClusterState] = useState<string>(readInitialCluster)
  const [namespace, setNamespaceState] = useState('')
  const [nsNames, setNsNames] = useState<string[]>([])
  const [refreshToken, setRefreshToken] = useState(0)
  const [themePreference, setThemePreferenceState] = useState<ThemePreference>(readInitialThemePreference)
  const [systemDark, setSystemDark] = useState<boolean>(getSystemDark)
  const [accentTheme, setAccentThemeState] = useState<AccentTheme>(readInitialAccentTheme)
  const [density, setDensityState] = useState<DensityMode>(readInitialDensity)

  const [prevCanQuery, setPrevCanQuery] = useState(canQueryCluster)
  if (prevCanQuery !== canQueryCluster) {
    setPrevCanQuery(canQueryCluster)
    if (!canQueryCluster) {
      setClusters([])
      setClustersLoaded(false)
      setNamespaceState('')
      setNsNames([])
    }
  }

  const resolvedTheme: ResolvedTheme = useMemo(
    () => resolveThemeMode(themePreference, systemDark),
    [themePreference, systemDark],
  )

  // 监听操作系统级主题变化（当偏好为 'system' 时实时响应）
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return
    const mq = window.matchMedia('(prefers-color-scheme: dark)')
    const onChange = (e: MediaQueryListEvent) => setSystemDark(e.matches)
    mq.addEventListener('change', onChange)
    return () => mq.removeEventListener('change', onChange)
  }, [])

  // 同步 <html data-mode data-density data-accent> 与 colorScheme
  useEffect(() => {
    applyRootDataset(resolvedTheme, density, accentTheme)
  }, [resolvedTheme, density, accentTheme])

  // 集群切换：写回 localStorage 并重置命名空间（命名空间按集群隔离）
  const setCluster = useCallback(
    (next: string) => {
      if (next === cluster) return
      saveStoredCluster(next)
      setClusterState(next)
      setNamespaceState('')
      setNsNames([])
    },
    [cluster],
  )

  // 命名空间刻意按标签页隔离、不跨窗口广播：运维常开多个标签页对照不同命名空间，
  // 一处切换静默改掉其它页的作用域会让后续写操作落到非本人选择的命名空间
  const setNamespace = useCallback((next: string) => {
    setNamespaceState(next)
  }, [])

  const setThemePreference = useCallback((next: ThemePreference) => {
    setThemePreferenceState(next)
    try {
      localStorage.setItem(THEME_STORAGE_KEY, next)
    } catch {
      /* ignore */
    }
    publishSyncEvent({ type: 'theme_changed', themePreference: next })
  }, [])

  const toggleTheme = useCallback(() => {
    const next: ThemePreference = resolvedTheme === 'dark' ? 'light' : 'dark'
    setThemePreference(next)
  }, [resolvedTheme, setThemePreference])

  const setAccentTheme = useCallback((next: AccentTheme) => {
    const valid: AccentTheme = isAccentTheme(next) ? next : 'teal'
    setAccentThemeState(valid)
    try {
      localStorage.setItem(ACCENT_STORAGE_KEY, valid)
    } catch {
      /* ignore */
    }
    publishSyncEvent({ type: 'accent_changed', accentTheme: valid })
  }, [])

  const toggleAccentTheme = useCallback(() => {
    const idx = ACCENT_THEME_ORDER.indexOf(accentTheme)
    const next = ACCENT_THEME_ORDER[(idx + 1) % ACCENT_THEME_ORDER.length]
    setAccentTheme(next)
  }, [accentTheme, setAccentTheme])

  const setDensity = useCallback((next: DensityMode) => {
    setDensityState(next)
    try {
      localStorage.setItem(DENSITY_STORAGE_KEY, next)
    } catch {
      /* ignore */
    }
    publishSyncEvent({ type: 'density_changed', density: next })
  }, [])

  useSyncChannel(
    useCallback((evt) => {
      if (evt.type === 'theme_changed') {
        setThemePreferenceState(evt.themePreference)
      } else if (evt.type === 'accent_changed') {
        const raw: unknown = evt.accentTheme
        if (raw === 'cobalt' || isAccentTheme(raw)) {
          setAccentThemeState(normalizeAccentTheme(raw))
        }
      } else if (evt.type === 'density_changed') {
        setDensityState(evt.density)
      }
    }, []),
  )

  // 已认证后拉取 RBAC 过滤的集群目录并校验选中集群
  useEffect(() => {
    if (!canQueryCluster) return
    let alive = true
    getClusters()
      .then((list) => {
        if (!alive) return
        const validList = Array.isArray(list)
          ? list.filter((x): x is string => typeof x === 'string' && x.length > 0)
          : []
        setClusters(validList)
        setClusterState((cur) => {
          const preferred = cur || readInitialCluster()
          const resolved =
            validList.length > 0
              ? preferred && validList.includes(preferred)
                ? preferred
                : validList[0]
              : ''
          if (resolved !== cur) {
            setNamespaceState('')
            setNsNames([])
          }
          saveStoredCluster(resolved)
          return resolved
        })
        setClustersLoaded(true)
      })
      .catch(() => {
        if (!alive) return
        setClusters([])
        setClustersLoaded(true)
      })
    return () => {
      alive = false
    }
  }, [canQueryCluster, authIdentityKey, refreshToken])

  // 命名空间下拉：仅在已认证且集群列表就绪后拉取，切换集群时同步重拉
  useEffect(() => {
    if (!canQueryCluster || !clustersLoaded) return
    if (clusters.length === 0 || !cluster) return
    let alive = true
    getNamespaces(cluster)
      .then((resp) => {
        if (!alive) return
        const names = Array.from(
          new Set((resp.items ?? []).map((n) => n.metadata?.name).filter((x): x is string => !!x)),
        ).toSorted()
        setNsNames(names)
        setNamespaceState((curNs) => (curNs && !names.includes(curNs) ? '' : curNs))
      })
      .catch(() => {
        if (alive) setNsNames([])
      })
    return () => {
      alive = false
    }
  }, [canQueryCluster, clustersLoaded, clusters.length, cluster, refreshToken])

  const refresh = useCallback(() => setRefreshToken((t) => t + 1), [])

  const allNsRestricted = Boolean(auth?.me && cluster && !auth.allNamespacesAllowed(cluster))
  const namespaceOptions = useMemo<NsOption[]>(() => {
    const allLabel = allNsRestricted ? '全部已授权命名空间' : '全部命名空间'
    return [{ v: '', label: allLabel }, ...nsNames.map((name) => ({ v: name, label: name }))]
  }, [allNsRestricted, nsNames])
  const clusterLabel = cluster || (clusters.length === 1 ? (clusters[0] ?? '') : '')

  const value = useMemo<AppState>(
    () => ({
      clusters,
      cluster,
      clusterLabel,
      namespace,
      namespaceOptions,
      refreshToken,
      themePreference,
      resolvedTheme,
      accentTheme,
      density,
      setCluster,
      setNamespace,
      refresh,
      setThemePreference,
      toggleTheme,
      setAccentTheme,
      toggleAccentTheme,
      setDensity,
    }),
    [
      clusters,
      cluster,
      clusterLabel,
      namespace,
      namespaceOptions,
      refreshToken,
      themePreference,
      resolvedTheme,
      accentTheme,
      density,
      setCluster,
      setNamespace,
      refresh,
      setThemePreference,
      toggleTheme,
      setAccentTheme,
      toggleAccentTheme,
      setDensity,
    ],
  )

  return <AppContext.Provider value={value}>{children}</AppContext.Provider>
}

// eslint-disable-next-line react-refresh/only-export-components
export function useApp(): AppState {
  const ctx = useContext(AppContext)
  if (!ctx) throw new Error('useApp must be used within AppProvider')
  return ctx
}

// eslint-disable-next-line react-refresh/only-export-components
export function useOptionalApp(): AppState | null {
  return useContext(AppContext)
}

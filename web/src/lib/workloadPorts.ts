// 工作负载容器端口与 hostPort 联动/校验纯函数库（对齐 Kubernetes validateHostNetworkPorts 与 accumulateUniqueHostPorts）

/* eslint-disable @typescript-eslint/no-explicit-any */
export interface PortRow {
  name: string
  port: string
  hostPort: string
  hostPortEnabled: boolean
  protocol: string
  raw?: any
}

export interface ContainerPortFormLike {
  name: string
  isInit?: boolean
  restartPolicy?: string
  ports: PortRow[]
}

/** 判断字符串是否为合法的 TCP/UDP/SCTP 端口号（1..65535 整数） */
export function parseValidPortNumber(raw: string): number | null {
  const t = raw.trim()
  if (!/^\d+$/.test(t)) return null
  const n = Number(t)
  if (!Number.isSafeInteger(n) || n < 1 || n > 65535) return null
  return n
}

/** 从 K8s ContainerPort 对象解析表单行（保留未触碰的存量 hostPort） */
export function parseContainerPortRow(p: any): PortRow {
  const hpNum = p?.hostPort != null ? Number(p.hostPort) : 0
  const hasHp = Number.isInteger(hpNum) && hpNum > 0
  return {
    name: p?.name ?? '',
    port: p?.containerPort != null ? String(p.containerPort) : '',
    hostPort: hasHp ? String(hpNum) : '',
    hostPortEnabled: hasHp,
    protocol: p?.protocol ?? 'TCP',
    raw: p,
  }
}

/** 创建空白端口行 */
export function createEmptyPortRow(): PortRow {
  return {
    name: '',
    port: '',
    hostPort: '',
    hostPortEnabled: false,
    protocol: 'TCP',
  }
}

/** 修改容器端口输入值：当开启了 hostPort 且处于 hostNetwork 模式时自动同步 hostPort = containerPort（退格清空期间保留开关开启态） */
export function updatePortContainerPort(row: PortRow, nextPort: string, hostNetwork: boolean): PortRow {
  const trimmed = nextPort.trim()
  if (row.hostPortEnabled && hostNetwork) {
    return {
      ...row,
      port: nextPort,
      hostPort: trimmed,
    }
  }
  return {
    ...row,
    port: nextPort,
  }
}

/** 切换单行 hostPort 开关：开启时写入与 containerPort 一致的 hostPort；关闭时清空 hostPort */
export function togglePortHostPort(row: PortRow, enabled: boolean): PortRow {
  if (!enabled) {
    return {
      ...row,
      hostPortEnabled: false,
      hostPort: '',
    }
  }
  return {
    ...row,
    hostPortEnabled: true,
    hostPort: row.port.trim(),
  }
}

/** 主动关闭 hostNetwork 时，清除所有容器端口上的 hostPort */
export function clearPortsHostPort<T extends { ports: PortRow[] }>(containers: T[]): T[] {
  return containers.map((c) => ({
    ...c,
    ports: c.ports.map((p) =>
      p.hostPortEnabled || p.hostPort
        ? { ...p, hostPortEnabled: false, hostPort: '' }
        : p,
    ),
  }))
}

/** 主动开启 hostNetwork 时，将已启用 hostPort 的端口行同步对齐为 containerPort（满足 K8s hostNetwork 强约束） */
export function syncPortsOnEnableHostNetwork<T extends { ports: PortRow[] }>(containers: T[]): T[] {
  return containers.map((c) => ({
    ...c,
    ports: c.ports.map((p) =>
      p.hostPortEnabled
        ? { ...p, hostPort: p.port.trim() }
        : p,
    ),
  }))
}

/** 将表单端口行序列化回 K8s ContainerPort 数组（空端口行自动忽略，关闭原 hostPort 时同步清理附属 hostIP） */
export function serializeContainerPortRows(rows: PortRow[]): any[] {
  return rows
    .filter((p) => p.port.trim() !== '')
    .map((p) => {
      const base = p.raw ? structuredClone(p.raw) : {}
      if (p.name.trim()) base.name = p.name.trim()
      else delete base.name

      const cp = parseValidPortNumber(p.port)
      base.containerPort = cp ?? (Number(p.port) || p.port.trim())
      base.protocol = p.protocol || 'TCP'

      const hp = p.hostPortEnabled ? parseValidPortNumber(p.hostPort) : null
      if (hp != null) {
        base.hostPort = hp
      } else {
        if (p.raw?.hostPort != null) {
          delete base.hostIP
        }
        delete base.hostPort
      }
      return base
    })
}

export interface PortValidationError {
  message: string
  containerIndex: number
}

interface ValidatedHostPortItem {
  proto: string
  hostIP: string
  hp: number
}

/**
 * 保存/预览 YAML Diff 前校验所有容器端口（对齐 K8s validateHostNetworkPorts + validateInitContainers + accumulateUniqueHostPorts）：
 * 1. 已启用 hostPort 的行必须填写有效容器端口（1..65535 整数）；
 * 2. 所有非空 containerPort / hostPort 必须为 1..65535 整数；
 * 3. hostNetwork=true 时，任何启用的 hostPort 必须严格等于 containerPort；
 * 4. 按 (protocol, hostIP, hostPort) 判重：普通 Init 容器仅校验自身内部与已启动的常驻 Sidecar Init（restartPolicy=Always）；
 *    Sidecar Init 容器与所有主容器（containers）全程并发运行，彼此间均不得冲突。
 */
export function validateWorkloadPorts(
  containers: ContainerPortFormLike[],
  hostNetwork: boolean,
): PortValidationError | null {
  const parsedByContainer: {
    c: ContainerPortFormLike
    cIdx: number
    cLabel: string
    hostPorts: ValidatedHostPortItem[]
  }[] = []

  // 第一趟：按表单容器页签顺序做单行语法与 hostNetwork 规则校验
  for (let cIdx = 0; cIdx < containers.length; cIdx++) {
    const c = containers[cIdx]
    const cLabel = c.name || `容器 #${cIdx + 1}`
    const hostPorts: ValidatedHostPortItem[] = []

    for (let pIdx = 0; pIdx < c.ports.length; pIdx++) {
      const row = c.ports[pIdx]
      const portTrim = row.port.trim()
      const proto = (row.protocol || 'TCP').toUpperCase()

      if (!portTrim) {
        if (row.hostPortEnabled) {
          return {
            containerIndex: cIdx,
            message: `容器「${cLabel}」第 ${pIdx + 1} 个端口已开启 hostPort，请填写有效的容器端口 (1-65535)`,
          }
        }
        continue
      }

      const cp = parseValidPortNumber(portTrim)
      if (cp == null) {
        return {
          containerIndex: cIdx,
          message: `容器「${cLabel}」第 ${pIdx + 1} 个容器端口「${portTrim}」非法，请输入 1-65535 之间的整数`,
        }
      }

      if (!row.hostPortEnabled) continue

      const hp = parseValidPortNumber(row.hostPort)
      if (hp == null) {
        return {
          containerIndex: cIdx,
          message: `容器「${cLabel}」端口 ${cp}/${proto} 的宿主机端口 (hostPort) 非法，请输入 1-65535 之间的整数`,
        }
      }

      if (hostNetwork && hp !== cp) {
        return {
          containerIndex: cIdx,
          message: `开启主机网络 (hostNetwork) 时，容器「${cLabel}」的宿主机端口 (${hp}) 必须与容器端口 (${cp}) 一致`,
        }
      }

      const hostIP = typeof row.raw?.hostIP === 'string' ? row.raw.hostIP.trim() : ''
      hostPorts.push({ proto, hostIP, hp })
    }

    parsedByContainer.push({ c, cIdx, cLabel, hostPorts })
  }

  // 第二趟：按 Pod 真实生命周期顺序（initContainers 顺序启动 -> 主 containers 并发运行）校验 (protocol, hostIP, hostPort) 唯一性
  const longRunningHostPorts = new Map<string, string>()
  const initEntries = parsedByContainer.filter((e) => Boolean(e.c.isInit))
  const appEntries = parsedByContainer.filter((e) => !e.c.isInit)

  for (const { c, cIdx, cLabel, hostPorts } of initEntries) {
    const isSidecar = c.restartPolicy === 'Always'
    const localInitPorts = new Set<string>()
    for (const { proto, hostIP, hp } of hostPorts) {
      const key = `${proto}/${hostIP}/${hp}`
      const displayPort = hostIP ? `${hostIP}:${hp}/${proto}` : `${hp}/${proto}`
      if (localInitPorts.has(key)) {
        return {
          containerIndex: cIdx,
          message: `Init 容器「${cLabel}」存在重复的宿主机端口映射 ${displayPort}`,
        }
      }
      const prevOwner = longRunningHostPorts.get(key)
      if (prevOwner) {
        return {
          containerIndex: cIdx,
          message: `Init 容器「${cLabel}」与常驻容器「${prevOwner}」存在冲突的宿主机端口映射 ${displayPort}`,
        }
      }
      localInitPorts.add(key)
      if (isSidecar) {
        longRunningHostPorts.set(key, cLabel)
      }
    }
  }

  for (const { cIdx, cLabel, hostPorts } of appEntries) {
    for (const { proto, hostIP, hp } of hostPorts) {
      const key = `${proto}/${hostIP}/${hp}`
      const displayPort = hostIP ? `${hostIP}:${hp}/${proto}` : `${hp}/${proto}`
      const prevOwner = longRunningHostPorts.get(key)
      if (prevOwner) {
        return {
          containerIndex: cIdx,
          message:
            prevOwner === cLabel
              ? `容器「${cLabel}」存在重复的宿主机端口映射 ${displayPort}`
              : `容器「${cLabel}」与「${prevOwner}」存在冲突的宿主机端口映射 ${displayPort}`,
        }
      }
      longRunningHostPorts.set(key, cLabel)
    }
  }

  return null
}
/* eslint-enable @typescript-eslint/no-explicit-any */

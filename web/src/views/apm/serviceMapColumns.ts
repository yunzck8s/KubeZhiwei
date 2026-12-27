import type { CorootMapEdge, CorootMapNode, ServiceTierHint } from '../../api/coroot.ts'
import { matchesNodeEndpoint, statusSeverityRank } from './apmModel.ts'

export interface ServiceMapColumn {
  index: number
  title: string
  nodes: CorootMapNode[]
}

export interface TopologicalColumnsResult {
  columns: ServiceMapColumn[]
  isolatedNodes: CorootMapNode[]
  backEdgeIds: Set<string>
  nodePosition: Map<string, { col: number; row: number }>
}

const TIER_START_ORDER: Record<ServiceTierHint, number> = {
  ingress: 0,
  application: 1,
  messaging: 2,
  datastore: 3,
  infra: 4,
  external: 5,
}

function fastStrCmp(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0
}

/**
 * 确定性 DFS 环路检测（O(V + E)）：返回所有构成回边（Cycle Back-Edge）的 edge.id 集合。
 * 优先从入度为 0 或 ingress 节点出发，确保正向业务流（Gateway -> App -> DB）被保留为主干边。
 */
export function detectBackEdges(
  nodes: readonly CorootMapNode[],
  edges: readonly CorootMapEdge[],
): Set<string> {
  const nLen = nodes.length
  const backEdges = new Set<string>()
  if (nLen === 0 || edges.length === 0) return backEdges

  const idToIdx = new Map<string, number>()
  for (let i = 0; i < nLen; i++) {
    idToIdx.set(nodes[i].id, i)
  }

  const inDegree = new Int32Array(nLen)
  const adj: Array<Array<{ targetIdx: number; targetId: string; id: string; weight: number }>> =
    Array.from({ length: nLen }, () => [])

  for (let i = 0; i < edges.length; i++) {
    const e = edges[i]
    if (e.source === e.target) {
      backEdges.add(e.id)
      continue
    }
    const sIdx = idToIdx.get(e.source)
    const tIdx = idToIdx.get(e.target)
    if (sIdx === undefined || tIdx === undefined) continue
    adj[sIdx].push({ targetIdx: tIdx, targetId: e.target, id: e.id, weight: e.weight })
    inDegree[tIdx]++
  }

  // 对邻接表按边权重降序 + 目标 ID 排序，保证每次遍历结果 100% 确定
  for (let i = 0; i < nLen; i++) {
    const list = adj[i]
    if (list.length > 1) {
      list.sort((a, b) => b.weight - a.weight || fastStrCmp(a.targetId, b.targetId))
    }
  }

  const startIndices = Array.from({ length: nLen }, (_, i) => i)
  startIndices.sort((ia, ib) => {
    const inA = inDegree[ia] === 0 ? 0 : 1
    const inB = inDegree[ib] === 0 ? 0 : 1
    if (inA !== inB) return inA - inB
    const tierA = TIER_START_ORDER[nodes[ia].tierHint] ?? 1
    const tierB = TIER_START_ORDER[nodes[ib].tierHint] ?? 1
    if (tierA !== tierB) return tierA - tierB
    return fastStrCmp(nodes[ia].id, nodes[ib].id)
  })

  // 0 = unvisited, 1 = visiting (on stack), 2 = visited
  const state = new Uint8Array(nLen)
  const stackNode = new Int32Array(nLen)
  const stackEdge = new Int32Array(nLen)

  // 显式定长类型化数组迭代栈，零对象分配且避免超深图递归爆栈
  for (let s = 0; s < nLen; s++) {
    const rootIdx = startIndices[s]
    if (state[rootIdx] !== 0) continue

    let sp = 0
    stackNode[0] = rootIdx
    stackEdge[0] = 0
    state[rootIdx] = 1

    while (sp >= 0) {
      const u = stackNode[sp]
      const outEdges = adj[u]
      const eIdx = stackEdge[sp]
      if (eIdx >= outEdges.length) {
        state[u] = 2
        sp--
        continue
      }

      stackEdge[sp] = eIdx + 1
      const edge = outEdges[eIdx]
      const v = edge.targetIdx
      const targetState = state[v]
      if (targetState === 1) {
        backEdges.add(edge.id)
      } else if (targetState === 0) {
        state[v] = 1
        sp++
        stackNode[sp] = v
        stackEdge[sp] = 0
      }
    }
  }

  return backEdges
}

function defaultColumnTitle(colIdx: number, totalCols: number, colNodes: readonly CorootMapNode[]): string {
  if (colNodes.length > 0 && colNodes.every((n) => n.external || n.tierHint === 'external')) {
    return '外部依赖 / 第三方端点'
  }
  if (
    colIdx > 0 &&
    colNodes.length > 0 &&
    colNodes.every((n) => n.tierHint === 'datastore' || n.tierHint === 'messaging')
  ) {
    return '数据库 / 中间件'
  }
  if (colIdx === 0) {
    const hasIngress = colNodes.some((n) => n.tierHint === 'ingress')
    return hasIngress ? '流量入口 / 调用发起方' : '上游入口服务'
  }
  if (colIdx === totalCols - 1 && totalCols >= 3) {
    return '终端依赖服务'
  }
  return `业务调用层 L${colIdx}`
}

/**
 * O(V + E) 确定性拓扑分层布局算法（对标 Coroot ServiceMap 思想 + Barycenter 降交叉排序）：
 * 1. 剥离回边形成严格有向无环图（DAG）；
 * 2. Kahn 拓扑序计算最长调用深度 `level(v) = max(level(u) + 1)`；
 * 3. 终端存储/外部域名向右对齐，孤立无边节点单独归组不污染主链路；
 * 4. 双趟重心启发式（Barycenter）排序每列内部节点，最小化连线交叉。
 */
export function computeTopologicalColumns(
  nodes: readonly CorootMapNode[],
  edges: readonly CorootMapEdge[],
): TopologicalColumnsResult {
  const nLen = nodes.length
  if (nLen === 0) {
    return {
      columns: [],
      isolatedNodes: [],
      backEdgeIds: new Set(),
      nodePosition: new Map(),
    }
  }

  const idToIdx = new Map<string, number>()
  for (let i = 0; i < nLen; i++) {
    idToIdx.set(nodes[i].id, i)
  }

  const validEdges: CorootMapEdge[] = []
  for (let i = 0; i < edges.length; i++) {
    const e = edges[i]
    if (e.source !== e.target && idToIdx.has(e.source) && idToIdx.has(e.target)) {
      validEdges.push(e)
    }
  }
  const backEdgeIds = detectBackEdges(nodes, validEdges)

  const totalDegree = new Int32Array(nLen)
  const dagInDeg = new Int32Array(nLen)
  const dagOut: number[][] = Array.from({ length: nLen }, () => [])
  const dagIn: number[][] = Array.from({ length: nLen }, () => [])
  const fullIn: number[][] = Array.from({ length: nLen }, () => [])
  const fullOut: number[][] = Array.from({ length: nLen }, () => [])

  for (let i = 0; i < validEdges.length; i++) {
    const e = validEdges[i]
    const sIdx = idToIdx.get(e.source)!
    const tIdx = idToIdx.get(e.target)!
    totalDegree[sIdx]++
    totalDegree[tIdx]++
    fullOut[sIdx].push(tIdx)
    fullIn[tIdx].push(sIdx)

    if (!backEdgeIds.has(e.id)) {
      dagOut[sIdx].push(tIdx)
      dagIn[tIdx].push(sIdx)
      dagInDeg[tIdx]++
    }
  }

  const connectedIndices: number[] = []
  const isolatedNodes: CorootMapNode[] = []
  for (let i = 0; i < nLen; i++) {
    if (totalDegree[i] === 0) {
      isolatedNodes.push(nodes[i])
    } else {
      connectedIndices.push(i)
    }
  }

  isolatedNodes.sort((a, b) => {
    const sDiff = statusSeverityRank(a.status) - statusSeverityRank(b.status)
    if (sDiff !== 0) return sDiff
    return fastStrCmp(a.name, b.name)
  })

  if (connectedIndices.length === 0) {
    return {
      columns: [],
      isolatedNodes,
      backEdgeIds,
      nodePosition: new Map(),
    }
  }

  // Kahn 最长路径分层（上限 11 列，避免长微服务调用链被截断堆挤在最后一列）
  const MAX_COL_INDEX = 10
  const level = new Int32Array(nLen)
  const queue = new Int32Array(connectedIndices.length)
  let head = 0
  let tail = 0

  for (let i = 0; i < connectedIndices.length; i++) {
    const idx = connectedIndices[i]
    if (dagInDeg[idx] === 0) {
      queue[tail++] = idx
    }
  }

  while (head < tail) {
    const u = queue[head++]
    const uLv = level[u]
    const outs = dagOut[u]
    for (let i = 0; i < outs.length; i++) {
      const v = outs[i]
      const nextLv = uLv + 1 > MAX_COL_INDEX ? MAX_COL_INDEX : uLv + 1
      if (nextLv > level[v]) {
        level[v] = nextLv
      }
      const rem = dagInDeg[v] - 1
      dagInDeg[v] = rem
      if (rem === 0) {
        queue[tail++] = v
      }
    }
  }

  let maxInternalLv = 0
  for (let i = 0; i < connectedIndices.length; i++) {
    const idx = connectedIndices[i]
    const n = nodes[idx]
    if (!n.external && n.tierHint !== 'external') {
      if (level[idx] > maxInternalLv) maxInternalLv = level[idx]
    }
  }

  // 仅外部依赖与纯存储汇点做末端对齐；普通无下游业务微服务保持在 callerMax + 1，消除右墙堆积
  for (let i = 0; i < connectedIndices.length; i++) {
    const idx = connectedIndices[i]
    const n = nodes[idx]
    if (dagOut[idx].length !== 0) continue

    if (n.external || n.tierHint === 'external') {
      let callerMax = 0
      const ins = dagIn[idx].length > 0 ? dagIn[idx] : fullIn[idx]
      for (let j = 0; j < ins.length; j++) {
        if (level[ins[j]] > callerMax) callerMax = level[ins[j]]
      }
      level[idx] = Math.min(MAX_COL_INDEX, Math.max(callerMax + 1, maxInternalLv + 1))
    } else if (n.tierHint === 'datastore') {
      const ins = dagIn[idx].length > 0 ? dagIn[idx] : fullIn[idx]
      if (ins.length > 0) {
        let callerMax = 0
        for (let j = 0; j < ins.length; j++) {
          if (level[ins[j]] > callerMax) callerMax = level[ins[j]]
        }
        level[idx] = Math.min(MAX_COL_INDEX, Math.max(level[idx], callerMax + 1))
      }
    }
  }

  // 压缩空列索引（0..K-1 连续无断层，MAX_COL_INDEX = 10）
  const levelUsed = new Uint8Array(MAX_COL_INDEX + 1)
  for (let i = 0; i < connectedIndices.length; i++) {
    levelUsed[level[connectedIndices[i]]] = 1
  }
  const levelRemap = new Int32Array(MAX_COL_INDEX + 1)
  let colCount = 0
  for (let lv = 0; lv <= MAX_COL_INDEX; lv++) {
    if (levelUsed[lv]) {
      levelRemap[lv] = colCount++
    }
  }

  const bucketed: number[][] = Array.from({ length: colCount }, () => [])
  for (let i = 0; i < connectedIndices.length; i++) {
    const idx = connectedIndices[i]
    bucketed[levelRemap[level[idx]]].push(idx)
  }

  const sevRank = new Int8Array(nLen)
  const tierRank = new Int8Array(nLen)
  for (let i = 0; i < nLen; i++) {
    sevRank[i] = statusSeverityRank(nodes[i].status)
    tierRank[i] = TIER_START_ORDER[nodes[i].tierHint] ?? 1
  }

  const baseIdxCompare = (ia: number, ib: number): number => {
    const sDiff = sevRank[ia] - sevRank[ib]
    if (sDiff !== 0) return sDiff
    const tDiff = tierRank[ia] - tierRank[ib]
    if (tDiff !== 0) return tDiff
    return fastStrCmp(nodes[ia].name, nodes[ib].name)
  }

  for (let c = 0; c < colCount; c++) {
    bucketed[c].sort(baseIdxCompare)
  }

  const rowIdx = new Int32Array(nLen)
  const syncColRowMap = (col: readonly number[]) => {
    for (let r = 0; r < col.length; r++) {
      rowIdx[col[r]] = r
    }
  }
  for (let c = 0; c < colCount; c++) {
    syncColRowMap(bucketed[c])
  }

  // 量化到 0.05 步长整数桶，严格保证 Array.sort 比较器满足传递性（Strict Weak Ordering）
  const baryQuantized = new Int32Array(nLen)
  const baryIdxCompare = (ia: number, ib: number): number => {
    const diff = baryQuantized[ia] - baryQuantized[ib]
    if (diff !== 0) return diff
    return baseIdxCompare(ia, ib)
  }

  // 双趟 Barycenter（正向按上游平均行号 + 反向按下游平均行号）降低连线交叉
  for (let pass = 0; pass < 2; pass++) {
    for (let c = 1; c < colCount; c++) {
      const col = bucketed[c]
      for (let i = 0; i < col.length; i++) {
        const u = col[i]
        const callers = fullIn[u]
        if (callers.length === 0) {
          baryQuantized[u] = i * 20
        } else {
          let sum = 0
          for (let j = 0; j < callers.length; j++) sum += rowIdx[callers[j]]
          baryQuantized[u] = Math.round((sum * 20) / callers.length)
        }
      }
      col.sort(baryIdxCompare)
      syncColRowMap(col)
    }

    for (let c = colCount - 2; c >= 0; c--) {
      const col = bucketed[c]
      for (let i = 0; i < col.length; i++) {
        const u = col[i]
        const callees = fullOut[u]
        if (callees.length === 0) {
          baryQuantized[u] = i * 20
        } else {
          let sum = 0
          for (let j = 0; j < callees.length; j++) sum += rowIdx[callees[j]]
          baryQuantized[u] = Math.round((sum * 20) / callees.length)
        }
      }
      col.sort(baryIdxCompare)
      syncColRowMap(col)
    }
  }

  const nodePosition = new Map<string, { col: number; row: number }>()
  const columns: ServiceMapColumn[] = bucketed.map((colIndices, idx) => {
    const colNodes = new Array<CorootMapNode>(colIndices.length)
    for (let rIdx = 0; rIdx < colIndices.length; rIdx++) {
      const n = nodes[colIndices[rIdx]]
      colNodes[rIdx] = n
      nodePosition.set(n.id, { col: idx, row: rIdx })
    }
    return {
      index: idx,
      title: defaultColumnTitle(idx, colCount, colNodes),
      nodes: colNodes,
    }
  })

  return {
    columns,
    isolatedNodes,
    backEdgeIds,
    nodePosition,
  }
}

export interface ServiceMapFocusOptions {
  scope: 'business' | 'all'
  namespaceFilter: string
  onlyIssues: boolean
  hideExternal: boolean
  search: string
  focusNodeId?: string
}

function isBusinessEligiblePeer(peer: CorootMapNode | undefined): boolean {
  if (!peer) return false
  return (
    peer.category === 'application' ||
    peer.external ||
    peer.tierHint === 'ingress' ||
    peer.tierHint === 'datastore' ||
    peer.tierHint === 'messaging'
  )
}

/**
 * 聚焦过滤子图：
 * - `business` 模式默认展示业务应用（含中间件/数据库）及其 1-hop 直接业务上下游依赖（如 Ingress 网关、外部 API），
 *   阻断 `monitoring`/`control-plane`（如 vmagent/coroot-node-agent）通过抓取边穿透污染默认业务拓扑；
 * - 搜索（含 IP/端口）、开启异常过滤或通过 URL `?focus=<appId>` 深链定位时，保留命中节点及相连的 1-hop 上下文以保证调用链不断裂。
 */
export function computeFocusSubgraph(
  nodes: readonly CorootMapNode[],
  edges: readonly CorootMapEdge[],
  options: ServiceMapFocusOptions,
): { nodes: CorootMapNode[]; edges: CorootMapEdge[] } {
  const ns = options.namespaceFilter.trim()
  const kw = options.search.trim().toLowerCase()
  const focusId = (options.focusNodeId ?? '').trim()

  const nodeById = new Map<string, CorootMapNode>()
  const allowedIds = new Set<string>()
  const seedIds = new Set<string>()

  for (const n of nodes) {
    nodeById.set(n.id, n)
    if (n.id === focusId) {
      allowedIds.add(n.id)
      seedIds.add(n.id)
      continue
    }
    if (options.hideExternal && n.external) continue
    allowedIds.add(n.id)

    if (ns && n.namespace !== ns) continue
    if (options.scope === 'business' && n.category !== 'application' && !n.external) {
      // 入口网关若有业务调用边，将在下方 1-hop 邻域按 isBusinessEligiblePeer 自动拉入
      if (!kw) continue
    }
    if (options.onlyIssues && n.status !== 'critical' && n.status !== 'warning') continue
    if (
      kw &&
      !n.name.toLowerCase().includes(kw) &&
      !n.namespace.toLowerCase().includes(kw) &&
      !n.kind.toLowerCase().includes(kw) &&
      !n.icon.toLowerCase().includes(kw) &&
      !(n.tech_name ?? '').toLowerCase().includes(kw) &&
      !(n.runtime_kind ?? '').toLowerCase().includes(kw) &&
      !matchesNodeEndpoint(n, kw)
    ) {
      continue
    }
    seedIds.add(n.id)
  }

  const canExpandEdgeInScope = (srcId: string, dstId: string): boolean => {
    if (options.scope !== 'business') {
      return true
    }
    const srcBiz = isBusinessEligiblePeer(nodeById.get(srcId))
    const dstBiz = isBusinessEligiblePeer(nodeById.get(dstId))
    if (srcBiz && dstBiz) {
      return true
    }
    if (seedIds.has(srcId) && seedIds.has(dstId)) {
      return true
    }
    // 仅当种子节点自身是监控/控制面组件（如显式搜索 vmagent 或 ?focus= 深链指向基础设施节点）时才展开其邻域；
    // 点击或按 IP 搜索业务/存储节点时绝不反向拉入监控爬虫节点。
    if (seedIds.has(srcId) && !srcBiz) {
      return true
    }
    if (seedIds.has(dstId) && !dstBiz) {
      return true
    }
    return false
  }

  const finalIds = new Set<string>(seedIds)
  for (const e of edges) {
    if (!allowedIds.has(e.source) || !allowedIds.has(e.target)) continue
    if (!canExpandEdgeInScope(e.source, e.target)) {
      continue
    }
    const edgeHasIssue = options.onlyIssues && (e.status === 'critical' || e.status === 'warning')
    if (edgeHasIssue && (seedIds.size === 0 || seedIds.has(e.source) || seedIds.has(e.target) || !ns)) {
      if (!ns || seedIds.has(e.source) || seedIds.has(e.target)) {
        finalIds.add(e.source)
        finalIds.add(e.target)
      }
    } else if (seedIds.has(e.source) || seedIds.has(e.target)) {
      finalIds.add(e.source)
      finalIds.add(e.target)
    }
  }

  // 若业务聚焦下当前集群尚无 application 分类负载（如纯基础设施集群），自动回退展示全部可用节点避免白屏
  if (finalIds.size === 0 && !kw && !ns && !options.onlyIssues && options.scope === 'business') {
    for (const id of allowedIds) finalIds.add(id)
  }

  const outNodes = nodes.filter((n) => finalIds.has(n.id))
  const outEdges = edges.filter((e) => finalIds.has(e.source) && finalIds.has(e.target))
  return { nodes: outNodes, edges: outEdges }
}

export interface EdgeFlowSpec {
  flowing: boolean
  speedPxPerSec: number
  particleCount: 0 | 1 | 2
}

const DATASTORE_GOSSIP_TCP_THRESHOLD_BPS = 16 * 1024 // 16 KiB/s，滤除 Redis Cluster ~1.4 KB/s Gossip 心跳
const CROSS_TIER_TCP_THRESHOLD_BPS = 2 * 1024 // 2 KiB/s，滤除空闲 TCP 保活探针

/**
 * 判定拓扑调用边当前是否存在真实业务流量在跑（供分层列视图与 2D 全景画布统一渲染流动粒子）：
 * - 任意 L7 请求率 `rps > 0`（排除 datastore <-> datastore 纯 TCP 低频重连保活）一律视为活跃；
 * - 无 L7 请求计数器的纯 TCP 连接，跨层吞吐 >= 2 KiB/s 或同层存储主从复制 >= 16 KiB/s 视为活跃；
 * - 空闲连接池与 Redis 分片 Gossip 心跳保持静默不闪烁。
 */
export function evaluateEdgeFlow(
  edge: CorootMapEdge,
  srcNode?: CorootMapNode,
  dstNode?: CorootMapNode,
): EdgeFlowSpec {
  const rps = edge.rps ?? 0
  const bytesPerSec = (edge.txBytesPerSec ?? 0) + (edge.rxBytesPerSec ?? 0)
  const protos = edge.protocols ?? []
  const isPureTcpProto = protos.length > 0 && protos.every((p) => p.toLowerCase() === 'tcp')
  const isPeerDatastore = srcNode?.tierHint === 'datastore' && dstNode?.tierHint === 'datastore'

  let flowing: boolean
  if (rps > 0) {
    if (isPeerDatastore && isPureTcpProto && rps < 0.5 && bytesPerSec < DATASTORE_GOSSIP_TCP_THRESHOLD_BPS) {
      flowing = false
    } else {
      flowing = true
    }
  } else {
    const minBytes = isPeerDatastore ? DATASTORE_GOSSIP_TCP_THRESHOLD_BPS : CROSS_TIER_TCP_THRESHOLD_BPS
    flowing = bytesPerSec >= minBytes
  }

  if (!flowing) {
    return { flowing: false, speedPxPerSec: 0, particleCount: 0 }
  }

  const intensity =
    rps > 0
      ? Math.min(1, Math.log10(1 + rps) / 2.2)
      : Math.min(1, Math.log10(1 + bytesPerSec / 1024) / 3)
  const speedPxPerSec = Math.round(48 + intensity * 76)
  const particleCount: 1 | 2 = rps >= 15 || bytesPerSec >= 128 * 1024 ? 2 : 1

  return {
    flowing: true,
    speedPxPerSec,
    particleCount,
  }
}

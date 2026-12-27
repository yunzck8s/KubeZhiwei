import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { consumeOneShotNoCache, type ManualRefreshTracker } from '../src/lib/manualRefresh.ts'
import { canAccess, type AuthMeResponse } from '../src/lib/rbac.ts'

const __dirname = dirname(fileURLToPath(import.meta.url))
const WEB_ROOT = resolve(__dirname, '..')

function readWebFile(relPath: string): string {
  return readFileSync(resolve(WEB_ROOT, relPath), 'utf8')
}

describe('APM QueryCache one-shot manual refresh & standards contracts', () => {
  it('sends refresh=true ONLY for the manual refresh call and false on subsequent preset/cluster/periodic refreshes', () => {
    const trackerBox: { current: ManualRefreshTracker | null } = { current: null }

    // 1. 初始挂载（seq = 0）：走缓存
    assert.equal(consumeOneShotNoCache(trackerBox, 'applications', 0), false)

    // 2. 用户点击手动刷新（seq = 1）：仅此次请求发送 ?refresh=1
    assert.equal(consumeOneShotNoCache(trackerBox, 'applications', 1), true)

    // 3. 随后切换时间预设 / 切换集群 / refreshToken 轮询（seq 仍为 1）：全部恢复走缓存
    assert.equal(consumeOneShotNoCache(trackerBox, 'applications', 1), false)
    assert.equal(consumeOneShotNoCache(trackerBox, 'applications', 1), false)
    assert.equal(consumeOneShotNoCache(trackerBox, 'applications', 1), false)

    // 4. 用户再次点击手动刷新（seq = 2）：再次一次性发送 ?refresh=1，之后恢复走缓存
    assert.equal(consumeOneShotNoCache(trackerBox, 'applications', 2), true)
    assert.equal(consumeOneShotNoCache(trackerBox, 'applications', 2), false)
  })

  it('APM views use consumeOneShotNoCache without sticky forceRefreshSeq/refreshRevision > 0', () => {
    // 列表状态与 useApi 调用已拆到 useApmApplicationsModel（R4-APM-ML 拆分），两个文件都要查
    const appsSrc = readWebFile('src/views/ApmApplications.tsx') + readWebFile('src/views/apm/useApmApplicationsModel.ts')
    assert.ok(!appsSrc.includes('forceRefreshSeq > 0'), 'ApmApplications.tsx must not use sticky forceRefreshSeq > 0')
    assert.match(appsSrc, /consumeOneShotNoCache\(manualRefreshRef,\s*'applications',\s*forceRefreshSeq\)/)

    // 页面状态与 useApi 调用已拆到 useServiceMapModel（R4-APM-ML2 拆分），两个文件都要查
    const mapSrc = readWebFile('src/views/ServiceMap.tsx') + readWebFile('src/views/apm/useServiceMapModel.ts')
    assert.ok(!mapSrc.includes('forceRefreshSeq > 0'), 'ServiceMap.tsx must not use sticky forceRefreshSeq > 0')
    assert.match(mapSrc, /consumeOneShotNoCache\(manualRefreshRef,\s*'map',\s*forceRefreshSeq\)/)

    const detailSrc = readWebFile('src/views/ApmApplicationDetail.tsx')
    assert.ok(!detailSrc.includes('refreshRevision > 0'), 'ApmApplicationDetail.tsx must not use sticky refreshRevision > 0')
    assert.match(detailSrc, /consumeOneShotNoCache\(manualRefreshRef,\s*'detail',\s*refreshRevision\)/)
  })

  it('ApmApplications.tsx profiling RowAction enforces RBAC parity with cluster/namespace context', () => {
    // 行菜单（含 profiling 的 perm）已随列定义拆到 appTableColumns.tsx（R4-APM-ML）
    const appsSrc = readWebFile('src/views/apm/appTableColumns.tsx')
    assert.match(
      appsSrc,
      /key:\s*'profiling'[\s\S]*?perm:\s*\['monitor\.observability\.read',\s*'workload\.read'\]/,
    )
    assert.match(appsSrc, /<RowActions\s+items=\{actions\}\s+cluster=\{cluster\}\s+namespace=\{app\.namespace\}\s*\/>/)

    const clusterViewer: AuthMeResponse = {
      user: { id: '2', username: 'obs-viewer', display_name: 'Obs Viewer', status: 'active' },
      is_super_admin: false,
      platform_permissions: [],
      cluster_grants: {
        'TST-1': {
          cluster_permissions: ['monitor.observability.read'],
          all_namespaces: false,
          all_namespace_permissions: [],
          namespace_permissions: {},
        },
      },
      roles: [],
      breakglass: false,
    }
    const nsViewerDev: AuthMeResponse = {
      user: { id: '3', username: 'dev-viewer', display_name: 'Dev Viewer', status: 'active' },
      is_super_admin: false,
      platform_permissions: [],
      cluster_grants: {
        'TST-1': {
          cluster_permissions: [],
          all_namespaces: false,
          all_namespace_permissions: [],
          namespace_permissions: { dev: ['workload.read'] },
        },
      },
      roles: [],
      breakglass: false,
    }

    assert.equal(canAccess(clusterViewer, ['monitor.observability.read', 'workload.read'], { cluster: 'TST-1', namespace: 'prod' }), true)
    assert.equal(canAccess(nsViewerDev, ['monitor.observability.read', 'workload.read'], { cluster: 'TST-1', namespace: 'dev' }), true)
    assert.equal(canAccess(nsViewerDev, ['monitor.observability.read', 'workload.read'], { cluster: 'TST-1', namespace: 'prod' }), false)
  })

  it('PodRightDrawers.tsx uses --cds-interact-text instead of --cds-info for clickable links', () => {
    const src = readWebFile('src/views/workloads/PodRightDrawers.tsx')
    assert.ok(!src.includes('var(--cds-info)'), 'PodRightDrawers.tsx must use var(--cds-interact-text) for links')
  })
})

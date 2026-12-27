import test, { afterEach, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { MemoryRouter } from 'react-router-dom'
import { act, cleanupDom, flush, mount, qa } from './harness.tsx'
import { MarketCatalogView } from '../../src/views/market/MarketCatalogView.tsx'
import { MarketInstancesView } from '../../src/views/market/MarketInstancesView.tsx'

// R11 FIX-OPS1B：市场三处原先靠折行撑高的格子改单行（DESIGN 行高清单只登记固定数值）。
// jsdom 量不了行高，这里只守结构：名称 / id / 命名空间走中间省略（单行），分类标签尾部截断，链接聚焦时提示里有全名、id 与形态 / 分类。

const realFetch = globalThis.fetch
beforeEach(() => {
  localStorage.clear()
  localStorage.setItem('kubea-token', 'not-a-real-token')
  localStorage.setItem('kubea_market_view_mode', 'list')
  globalThis.fetch = (async () =>
    new Response(JSON.stringify({ msg: 'ok', data: {} }), { status: 200, headers: { 'Content-Type': 'application/json' } })) as typeof fetch
})
afterEach(() => {
  cleanupDom()
  localStorage.clear()
  globalThis.fetch = realFetch
})

const noop = () => {}
const LONG_ID = 'kubea-observability-suite-with-a-very-long-application-identifier-for-ellipsis'
const LONG_CATEGORY = 'a-very-long-custom-category-name'
const LONG_NS = 'a-very-long-namespace-for-testing'

test('目录列表：名称与 id 单行省略，分类标签尾部截断，聚焦链接时提示里有全名 / id / 分类', async () => {
  await mount(
    <MemoryRouter>
      <MarketCatalogView
        cluster="c1"
        canMarketRead
        canHelmRead
        status={null}
        storageOverview={null}
        apps={[{ id: LONG_ID, display_name: '全链路可观测性 Stack 套装', category: LONG_CATEGORY, app_type: 'helm', runtime_type: 'k8s', stack_instance_count: 1 } as never]}
        appsLoading={false}
        appsError={null}
        stackInstances={[]}
        stacksLoading={false}
        stacksError={null}
        releases={[]}
        adoptable={[]}
        releasesLoading={false}
        releasesError={null}
        activeTab="catalog"
        onTabChange={noop}
        keyword=""
        onKeywordChange={noop}
        category=""
        onCategoryChange={noop}
        onRefresh={noop}
        onOpenUpload={noop}
        onOpenRegistry={noop}
        onOpenStorage={noop}
        onDeployApp={noop}
        onUpgradeRelease={noop}
        onInspectStack={noop}
        onUpgradeStack={noop}
      />
    </MemoryRouter>,
  )
  await flush(40)
  const row = qa('tbody tr').find((r) => r.textContent?.includes('可观测性'))
  assert.ok(row, '列表里有这条应用')
  const nameCell = row.querySelectorAll('td')[0]
  assert.equal(nameCell.querySelectorAll('.cds-middle-ellipsis').length, 2, '名称与 id 各一个中间省略块（单行，不折行）')
  assert.ok(nameCell.textContent?.includes(LONG_ID), 'id 全文仍在 DOM 里')

  const kindCell = row.querySelectorAll('td')[1]
  assert.match(kindCell.innerHTML, /flex-nowrap/, '形态 / 分类容器不换行')
  assert.doesNotMatch(kindCell.innerHTML, /flex-wrap/)
  assert.ok(kindCell.querySelector('.truncate'), '分类标签文字尾部截断')
  const catBadge = kindCell.querySelector('[data-slot="badge"]:last-of-type') as HTMLElement | null
  assert.ok(catBadge, '分类标签存在')
  assert.equal(catBadge.getAttribute('role'), null, '分类标签不是假按钮（无 role="button"）')
  assert.equal(catBadge.getAttribute('tabindex'), null, '分类标签不占 tab 焦距')

  const link = nameCell.querySelector('a') as HTMLAnchorElement
  await act(async () => {
    link.focus()
    link.dispatchEvent(new FocusEvent('focusin', { bubbles: true }))
  })
  await flush(300)
  const tip = qa('[data-slot=tooltip-content]').find((t) => t.textContent?.includes(LONG_ID))
  assert.ok(tip, '键盘聚焦名称链接时，提示里有 id')
  assert.ok(tip.textContent?.includes('全链路可观测性 Stack 套装'), '提示里有全名')
  assert.ok(tip.textContent?.includes(LONG_CATEGORY), '提示里有分类全文')
})

test('已部署实例：三张表的命名空间格走中间省略（单行）', async () => {
  await mount(
    <MemoryRouter>
      <MarketInstancesView
        cluster="c1"
        canMarketRead
        canHelmRead
        apps={[]}
        stackInstances={[{ id: 's1', cluster: 'c1', namespace: LONG_NS, instance_name: 'obs', app_id: 'x', chart_version: '1', status: 'deployed', steps: [] } as never]}
        stacksLoading={false}
        stacksError={null}
        releases={[{ cluster: 'c1', namespace: LONG_NS, release_name: 'redis', app_id: 'x', chart_version: '1', app_version: '1' } as never]}
        adoptable={[{ cluster: 'c1', namespace: LONG_NS, release_name: 'old', chart: 'c', chart_version: '1', revision: 1, status: 'deployed' } as never]}
        releasesLoading={false}
        releasesError={null}
        onRefresh={noop}
        onUpgradeRelease={noop}
        onInspectStack={noop}
        onUpgradeStack={noop}
      />
    </MemoryRouter>,
  )
  await flush(40)
  const nsCells = qa('tbody td').filter((td) => td.textContent?.includes('a-very-long-namespace'))
  assert.equal(nsCells.length, 3, '三张表各一个命名空间格')
  for (const td of nsCells) assert.ok(td.querySelector('.cds-middle-ellipsis'), '命名空间格是中间省略块')
})

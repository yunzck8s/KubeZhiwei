import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  NGINX_EMPTY_DOMAIN_SENTINEL,
  buildActiveFilterChips,
  buildGrafanaToNginxAnalyticsHref,
  buildNginxAnalyticsSearchParams,
  formatBps,
  formatBytes,
  formatCompactCount,
  formatLatencySec,
  formatPct,
  formatQps,
  isClickHouseNginxDashboard,
  isClickHouseNginxPanel,
  isDrillableDimensionValue,
  isValidStatusFilter,
  normalizeEpochMs,
  parseNginxAnalyticsUrlState,
  resolveStatusSemanticColor,
  toDomainDisplayLabel,
  toLogDomainBadge,
} from '../src/views/nginx-analytics/nginxAnalyticsModel.ts'

describe('nginxAnalyticsModel URL 状态解析与构建', () => {
  it('空查询串解析为安全默认值', () => {
    const state = parseNginxAnalyticsUrlState(new URLSearchParams())
    assert.equal(state.section, 'overview')
    assert.equal(state.rangePreset, '1h')
    assert.equal(state.customRangeMs, null)
    assert.equal(state.step, 0)
    assert.equal(state.serverIp, '')
    assert.equal(state.domain, '')
    assert.equal(state.status, '')
    assert.equal(state.path, '')
    assert.equal(state.uriMode, 'path')
    assert.equal(state.clientIp, '')
    assert.equal(state.groupBy, 'path')
    assert.equal(state.sortBy, 'pv')

    const built = buildNginxAnalyticsSearchParams(state)
    assert.equal(built.toString(), '')
  })

  it('完整支持 7d 预设、空域名哨兵 __EMPTY__、top_path 下钻与排序参数往返同步', () => {
    const raw = new URLSearchParams({
      tab: 'uris',
      range: '7d',
      step: '300',
      server_ip: '10.44.3.11',
      domain: NGINX_EMPTY_DOMAIN_SENTINEL,
      status: '5xx',
      path: '/api/v1/orders',
      uri_mode: 'top_path',
      client_ip: '192.168.10.8',
      group_by: 'top_path',
      sort_by: 'p95',
    })
    const parsed = parseNginxAnalyticsUrlState(raw)
    assert.equal(parsed.section, 'uris')
    assert.equal(parsed.rangePreset, '7d')
    assert.equal(parsed.step, 300)
    assert.equal(parsed.serverIp, '10.44.3.11')
    assert.equal(parsed.domain, '__EMPTY__')
    assert.equal(parsed.status, '5xx')
    assert.equal(parsed.path, '/api/v1/orders')
    assert.equal(parsed.uriMode, 'top_path')
    assert.equal(parsed.clientIp, '192.168.10.8')
    assert.equal(parsed.groupBy, 'top_path')
    assert.equal(parsed.sortBy, 'p95')

    const roundTrip = parseNginxAnalyticsUrlState(buildNginxAnalyticsSearchParams(parsed))
    assert.deepEqual(roundTrip, parsed)
  })

  it('支持受控自定义时间区间 from/to 毫秒解析与非法状态码清洗', () => {
    const raw = new URLSearchParams({
      range: 'custom',
      from: '1700000000000',
      to: '1700003600000',
      status: 'DROP TABLE',
      step: '999',
    })
    const parsed = parseNginxAnalyticsUrlState(raw)
    assert.equal(parsed.rangePreset, 'custom')
    assert.deepEqual(parsed.customRangeMs, [1700000000000, 1700003600000])
    assert.equal(parsed.status, '')
    assert.equal(parsed.step, 0)

    assert.equal(isValidStatusFilter('499'), true)
    assert.equal(isValidStatusFilter('non2xx'), true)
    assert.equal(isValidStatusFilter('999'), false)
  })
})

describe('nginxAnalyticsModel 空域名哨兵与筛选胶囊', () => {
  it('严格区分跨全站空串与宿主机空域名哨兵 __EMPTY__', () => {
    assert.equal(toDomainDisplayLabel(''), '全部域名（含空域名）')
    assert.equal(toDomainDisplayLabel('__EMPTY__'), '宿主机空域名 (domain="")')
    assert.equal(toDomainDisplayLabel('gw.example.com'), 'gw.example.com')

    const emptyBadge = toLogDomainBadge('')
    assert.equal(emptyBadge.isEmpty, true)
    assert.equal(emptyBadge.filterValue, '__EMPTY__')

    const namedBadge = toLogDomainBadge('api.kubea.local')
    assert.equal(namedBadge.isEmpty, false)
    assert.equal(namedBadge.filterValue, 'api.kubea.local')

    const chips = buildActiveFilterChips({
      serverIp: '10.0.0.1',
      domain: '__EMPTY__',
      status: '499',
      path: '/mainApi/orders',
      uriMode: 'top_path',
      clientIp: '10.9.8.7',
    })
    assert.equal(chips.length, 5)
    assert.equal(chips[1].valueText, '宿主机空域名 (domain="")')
    assert.equal(chips[3].label, '聚合接口 (top_path)')
  })
})

describe('nginxAnalyticsModel Grafana 互跳与 ClickHouse 识别', () => {
  it('根据 Grafana 当前时间范围生成 /nginx-analytics 深链', () => {
    assert.equal(buildGrafanaToNginxAnalyticsHref('1h', null), '/nginx-analytics')
    assert.equal(buildGrafanaToNginxAnalyticsHref('6h', null), '/nginx-analytics?range=6h')
    assert.equal(
      buildGrafanaToNginxAnalyticsHref('custom', [1700000000000, 1700007200000]),
      '/nginx-analytics?range=custom&from=1700000000000&to=1700007200000',
    )
  })

  it('精准识别 nginx-starsl 大盘与 ClickHouse nginxlogs 降级面板', () => {
    assert.equal(isClickHouseNginxDashboard({ uid: 'nginx-starsl' }), true)
    assert.equal(isClickHouseNginxDashboard({ uid: 'k8s_views_global' }), false)

    assert.equal(
      isClickHouseNginxPanel(
        {
          unsupportedReason: '暂不支持 grafana-clickhouse-datasource 面板原生渲染',
          targetsSummary: [
            {
              refId: 'A',
              datasourceType: 'grafana-clickhouse-datasource',
              expr: 'SELECT count() FROM nginxlogs.nginx_access',
            },
          ],
        },
        '',
      ),
      true,
    )

    assert.equal(
      isClickHouseNginxPanel(
        {
          unsupportedReason: '暂不支持 flamegraph 面板',
          targetsSummary: [{ refId: 'A', datasourceType: 'prometheus', expr: 'up' }],
        },
        '',
      ),
      false,
    )

    // 反例：非 Nginx 的 ClickHouse 系统指标面板（如 ms Databases 目录 system.metrics）绝不误报
    const chSystemPanel = {
      id: 1,
      title: 'ClickHouse Metrics',
      type: 'unsupported' as const,
      rawType: 'timeseries',
      gridPos: { x: 0, y: 0, w: 12, h: 8 },
      unsupportedReason:
        '该面板依赖 ClickHouse 原生 SQL 查询插件（grafana-clickhouse-datasource），需走插件协议查询',
      targetsSummary: [
        {
          refId: 'A',
          datasourceType: 'grafana-clickhouse-datasource',
          expr: 'SELECT * FROM system.metrics',
        },
      ],
    }
    assert.equal(isClickHouseNginxPanel(chSystemPanel, chSystemPanel.unsupportedReason), false)
    assert.equal(
      isClickHouseNginxDashboard({
        uid: 'clickhouse-overview',
        sections: [{ panels: [chSystemPanel] }],
      }),
      false,
    )
  })

  it('过滤空值归一占位符，避免点击 (未知网关) / (未知) 触发无效下钻', () => {
    assert.equal(isDrillableDimensionValue('10.244.0.71'), true)
    assert.equal(isDrillableDimensionValue('10.44.2.247'), true)
    assert.equal(isDrillableDimensionValue(''), false)
    assert.equal(isDrillableDimensionValue('(未知网关)'), false)
    assert.equal(isDrillableDimensionValue('(未知)'), false)
    assert.equal(isDrillableDimensionValue('(本地直响)'), false)
  })
})

describe('nginxAnalyticsModel 数值与语义色格式化', () => {
  it('格式化延迟、字节带宽、QPS 与秒/毫秒时间戳', () => {
    assert.equal(formatLatencySec(0), '0 ms')
    assert.equal(formatLatencySec(0.0045), '4.50 ms')
    assert.equal(formatLatencySec(0.128), '128 ms')
    assert.equal(formatLatencySec(1.456), '1.46 s')

    assert.equal(formatBytes(512), '512 B')
    assert.equal(formatBytes(2048), '2.00 KB')
    assert.equal(formatBps(1048576), '1.00 MB/s')

    assert.equal(formatQps(0), '0')
    assert.equal(formatQps(12.345), '12.35')
    assert.equal(formatQps(1520), '1.52k')
    assert.equal(formatCompactCount(92445), '9.24 万')
    assert.equal(formatPct(99.916, 2), '99.92%')

    assert.equal(normalizeEpochMs(1700000000), 1700000000000)
    assert.equal(normalizeEpochMs(1700000000123), 1700000000123)

    assert.equal(resolveStatusSemanticColor(200), 'var(--cds-success)')
    assert.equal(resolveStatusSemanticColor(304), 'var(--cds-info)')
    assert.equal(resolveStatusSemanticColor(499), 'var(--cds-warning)')
    assert.equal(resolveStatusSemanticColor(502), 'var(--cds-error)')
  })
})

import { useMemo } from 'react'
import type { EChartsOption } from 'echarts'
import type { VmNodeRangePoint } from '../../api/types'
import { EChart } from '../../components/EChart'
import { BentoGrid, BentoInset, BentoTile } from '../../components/motion/BentoGrid'
import { Card, CardTitle, EmptyState, Loading, Mono, ProgressBar, SegmentedControl } from '../../components/ui'
import { pct } from '../../lib/format'
import { LegendItem } from './OverviewMotion'
import { fmtNsCpu, fmtNsMem, gaugeSeries, hm, ringColor, TREND_WINDOWS } from './overviewMetrics'
import type { TrendWindow } from './overviewMetrics'

export interface ResourceCapacityMatrixProps {
  isLight: boolean
  trendWin: TrendWindow
  onTrendWinChange: (v: TrendWindow) => void
  points: readonly VmNodeRangePoint[]
  vmInitialLoading: boolean
  vmUnavailable: boolean
  nodeUsageLoading: boolean
  nodesLoading: boolean
  nodeTotal: number
  readyCount: number
  cpuAvgData: (number | null)[]
  cpuMaxData: (number | null)[]
  memAvgData: (number | null)[]
  memMaxData: (number | null)[]
  latestCpu?: number
  peakCpu?: number
  latestMem?: number
  peakMem?: number
  showCpuMaxLine: boolean
  showMemMaxLine: boolean
  trendMax: number
  gaugeUnavailable: boolean
  clusterCpuPct: number
  clusterMemPct: number
  readyPct: number
  usedCoresStr: string
  usedGiBStr: string
  clusterQuota: {
    reqCpuMilli: number
    limCpuMilli: number
    reqMemBytes: number
    limMemBytes: number
  }
  clusterCap: {
    allocCpuMilli: number
    allocMemBytes: number
    allocPods: number
  }
  runningOrActivePods: number
}

export function ResourceCapacityMatrix({
  isLight,
  trendWin,
  onTrendWinChange,
  points,
  vmInitialLoading,
  vmUnavailable,
  nodeUsageLoading,
  nodesLoading,
  nodeTotal,
  readyCount,
  cpuAvgData,
  cpuMaxData,
  memAvgData,
  memMaxData,
  latestCpu,
  peakCpu,
  latestMem,
  peakMem,
  showCpuMaxLine,
  showMemMaxLine,
  trendMax,
  gaugeUnavailable,
  clusterCpuPct,
  clusterMemPct,
  readyPct,
  usedCoresStr,
  usedGiBStr,
  clusterQuota,
  clusterCap,
  runningOrActivePods,
}: ResourceCapacityMatrixProps) {
  const cpuColor = isLight ? '#0d9488' : '#2dd4bf'
  const memColor = isLight ? '#2563eb' : '#60a5fa'
  const winCfg = TREND_WINDOWS[trendWin]
  const anyMaxLine = showCpuMaxLine || showMemMaxLine

  const cpuReqPct = pct(clusterQuota.reqCpuMilli, clusterCap.allocCpuMilli)
  const cpuLimPct = pct(clusterQuota.limCpuMilli, clusterCap.allocCpuMilli)
  const memReqPct = pct(clusterQuota.reqMemBytes, clusterCap.allocMemBytes)
  const memLimPct = pct(clusterQuota.limMemBytes, clusterCap.allocMemBytes)
  const podDensityPct = pct(runningOrActivePods, clusterCap.allocPods)

  const trendOption = useMemo<EChartsOption>(() => {
    const areaGrad = (rgb: string) => ({
      color: {
        type: 'linear' as const,
        x: 0,
        y: 0,
        x2: 0,
        y2: 1,
        colorStops: [
          { offset: 0, color: `rgba(${rgb},.16)` },
          { offset: 1, color: `rgba(${rgb},0)` },
        ],
      },
    })
    const warnClr = isLight ? '#b45309' : '#e39e36'
    const trendSeries: NonNullable<EChartsOption['series']> = [
      {
        name: 'CPU',
        type: 'line',
        data: cpuAvgData,
        connectNulls: false,
        showSymbol: false,
        color: cpuColor,
        lineStyle: { width: 2 },
        endLabel: {
          show: true,
          distance: 6,
          formatter: (p) => {
            const v = Number(p.value)
            return Number.isFinite(v) ? `CPU ${Math.round(v)}%` : ''
          },
          color: cpuColor,
          fontSize: 11,
          fontWeight: 500,
        },
        areaStyle: areaGrad(isLight ? '13,148,136' : '45,212,191'),
        markLine: {
          silent: true,
          symbol: 'none',
          label: { show: true, position: 'insideEndTop', formatter: '80%', fontSize: 11, color: warnClr },
          lineStyle: { color: warnClr, type: 'dashed' },
          data: trendMax >= 80 ? [{ yAxis: 80 }] : [],
        },
      },
      ...(showCpuMaxLine
        ? [
            {
              name: 'CPU 峰值',
              type: 'line' as const,
              data: cpuMaxData,
              connectNulls: false,
              showSymbol: false,
              color: cpuColor,
              lineStyle: { width: 1.5, type: 'dashed' as const },
            },
          ]
        : []),
      {
        name: '内存',
        type: 'line',
        data: memAvgData,
        connectNulls: false,
        showSymbol: false,
        color: memColor,
        lineStyle: { width: 2 },
        endLabel: {
          show: true,
          distance: 6,
          formatter: (p) => {
            const v = Number(p.value)
            return Number.isFinite(v) ? `内存 ${Math.round(v)}%` : ''
          },
          color: memColor,
          fontSize: 11,
          fontWeight: 500,
        },
        areaStyle: areaGrad(isLight ? '37,99,235' : '96,165,250'),
      },
      ...(showMemMaxLine
        ? [
            {
              name: '内存 峰值',
              type: 'line' as const,
              data: memMaxData,
              connectNulls: false,
              showSymbol: false,
              color: memColor,
              lineStyle: { width: 1.5, type: 'dashed' as const },
            },
          ]
        : []),
    ]

    return {
      grid: { left: 8, right: 64, top: 16, bottom: 8, containLabel: true },
      tooltip: {
        trigger: 'axis',
        valueFormatter: (v) => (v != null && Number.isFinite(Number(v)) ? `${Math.round(Number(v))}%` : '—'),
      },
      xAxis: { type: 'category', boundaryGap: false, data: points.map((p) => hm(p.t)) },
      yAxis: { type: 'value', min: 0, max: trendMax, axisLabel: { formatter: '{value}%' } },
      series: trendSeries,
    }
  }, [cpuAvgData, cpuColor, cpuMaxData, isLight, memAvgData, memColor, memMaxData, points, showCpuMaxLine, showMemMaxLine, trendMax])

  const usageOption = useMemo<EChartsOption>(
    () =>
      gaugeUnavailable
        ? {
            series: [
              gaugeSeries(
                ['50%', '50%'],
                '88%',
                readyPct,
                'Ready',
                isLight,
                readyPct === 100 ? (isLight ? '#15803d' : '#3fb950') : isLight ? '#b45309' : '#e39e36',
              ),
            ],
          }
        : {
            series: [
              gaugeSeries(['26%', '50%'], '84%', clusterCpuPct, 'CPU', isLight, ringColor(clusterCpuPct, cpuColor, isLight)),
              gaugeSeries(['74%', '50%'], '84%', clusterMemPct, '内存', isLight, ringColor(clusterMemPct, memColor, isLight)),
            ],
          },
    [clusterCpuPct, clusterMemPct, cpuColor, gaugeUnavailable, isLight, memColor, readyPct],
  )

  return (
    <BentoGrid>
      <BentoTile colSpan={8}>
        <Card className="flex h-full flex-col justify-between rounded-bento">
          <CardTitle
            extra={
              <div className="inline-flex flex-wrap items-center gap-3">
                {points.length > 0 && (
                  <span className="inline-flex items-center gap-3 text-footnote font-normal text-[var(--cds-text-secondary)] tabular-nums">
                    {showCpuMaxLine ? (
                      <>
                        <LegendItem color={cpuColor} text={`CPU ${latestCpu ?? '—'}%`} />
                        <LegendItem color={cpuColor} dashed text={`峰值 ${peakCpu ?? '—'}%`} />
                      </>
                    ) : (
                      <LegendItem color={cpuColor} text={`CPU ${latestCpu ?? '—'}% · 峰值 ${peakCpu ?? '—'}%`} />
                    )}
                    {showMemMaxLine ? (
                      <>
                        <LegendItem color={memColor} text={`内存 ${latestMem ?? '—'}%`} />
                        <LegendItem color={memColor} dashed text={`峰值 ${peakMem ?? '—'}%`} />
                      </>
                    ) : (
                      <LegendItem color={memColor} text={`内存 ${latestMem ?? '—'}% · 峰值 ${peakMem ?? '—'}%`} />
                    )}
                  </span>
                )}
                <SegmentedControl<TrendWindow>
                  size="sm"
                  value={trendWin}
                  onChange={onTrendWinChange}
                  options={[
                    { value: '1h', label: '1h' },
                    { value: '6h', label: '6h' },
                    { value: '12h', label: '12h' },
                  ]}
                />
              </div>
            }
          >
            集群资源水位趋势
          </CardTitle>
          {vmInitialLoading ? (
            <Loading />
          ) : vmUnavailable ? (
            <EmptyState
              title="集群资源水位趋势暂不可用"
              hint="趋势数据由 /api/k8s/vm/node_range（VictoriaMetrics）提供，VM 未接入或暂无数据时展示此占位。"
              pending
            />
          ) : (
            <div>
              <EChart option={trendOption} height={224} />
              <div className="mt-2 flex flex-wrap items-center justify-between gap-2 text-footnote font-normal text-[var(--cds-text-tertiary)]">
                <span>
                  数据来自 VictoriaMetrics（node-exporter） · {winCfg.desc}
                  {anyMaxLine ? ' · 实线为集群均值，虚线为单节点最高' : nodeTotal === 1 ? ' · 单节点集群' : ''}
                </span>
                <span className="tabular-nums">
                  当前窗口最高：CPU {peakCpu ?? '—'}% · 内存 {peakMem ?? '—'}%
                </span>
              </div>
            </div>
          )}
        </Card>
      </BentoTile>

      <BentoTile colSpan={4}>
        <Card className="flex h-full flex-col justify-between rounded-bento">
          <CardTitle
            extra={
              <span className="text-footnote font-normal text-[var(--cds-text-tertiary)] tabular-nums">
                按 Allocatable 计
              </span>
            }
          >
            集群容量与配额水位
          </CardTitle>
          {nodeUsageLoading || nodesLoading ? (
            <Loading />
          ) : (
            <div className="flex flex-1 flex-col justify-between gap-2.5">
              <div>
                <EChart option={usageOption} height={116} />
                {gaugeUnavailable ? (
                  <div className="mt-0.5 text-center text-footnote text-[var(--cds-text-tertiary)]">
                    {readyCount} / {nodeTotal} 节点 Ready · 实时指标待提供
                  </div>
                ) : (
                  <div className="-mt-0.5 grid grid-cols-2 text-center">
                    <Mono className="text-footnote font-medium text-[var(--cds-text-secondary)]">
                      {usedCoresStr}
                    </Mono>
                    <Mono className="text-footnote font-medium text-[var(--cds-text-secondary)]">
                      {usedGiBStr}
                    </Mono>
                  </div>
                )}
              </div>

              <BentoInset className="flex flex-col gap-2.5 px-3 py-2.5">
                <div
                  title={`Requests: ${fmtNsCpu(clusterQuota.reqCpuMilli)} / Allocatable: ${fmtNsCpu(clusterCap.allocCpuMilli)} · Limits: ${fmtNsCpu(clusterQuota.limCpuMilli)} (${cpuLimPct}%)`}
                >
                  <div className="mb-1 flex items-center justify-between">
                    <span className="text-footnote font-medium text-[var(--cds-text-secondary)]">
                      CPU Requests 分配率
                    </span>
                    <Mono className="text-caption text-[var(--cds-text-tertiary)]">
                      <span className="font-semibold text-[var(--cds-text-primary)]">{cpuReqPct}%</span>
                      {' · '}Limits {cpuLimPct}%
                    </Mono>
                  </div>
                  <ProgressBar pct={cpuReqPct} color={ringColor(cpuReqPct, cpuColor, isLight)} height={6} />
                </div>

                <div
                  title={`Requests: ${fmtNsMem(clusterQuota.reqMemBytes)} / Allocatable: ${fmtNsMem(clusterCap.allocMemBytes)} · Limits: ${fmtNsMem(clusterQuota.limMemBytes)} (${memLimPct}%)`}
                >
                  <div className="mb-1 flex items-center justify-between">
                    <span className="text-footnote font-medium text-[var(--cds-text-secondary)]">
                      内存 Requests 分配率
                    </span>
                    <Mono className="text-caption text-[var(--cds-text-tertiary)]">
                      <span className="font-semibold text-[var(--cds-text-primary)]">{memReqPct}%</span>
                      {' · '}Limits {memLimPct}%
                    </Mono>
                  </div>
                  <ProgressBar pct={memReqPct} color={ringColor(memReqPct, memColor, isLight)} height={6} />
                </div>

                <div title={`运行或活跃 Pod ${runningOrActivePods} / 可分配上限 ${clusterCap.allocPods || '—'}`}>
                  <div className="mb-1 flex items-center justify-between">
                    <span className="text-footnote font-medium text-[var(--cds-text-secondary)]">
                      Pod 容量密度
                    </span>
                    <Mono className="text-caption text-[var(--cds-text-tertiary)]">
                      <span className="font-semibold text-[var(--cds-text-primary)]">
                        {runningOrActivePods}/{clusterCap.allocPods || '—'}
                      </span>
                      {' · '}
                      {podDensityPct}%
                    </Mono>
                  </div>
                  <ProgressBar
                    pct={podDensityPct}
                    color={ringColor(podDensityPct, isLight ? '#15803d' : '#3fb950', isLight)}
                    height={6}
                  />
                </div>
              </BentoInset>
            </div>
          )}
        </Card>
      </BentoTile>
    </BentoGrid>
  )
}

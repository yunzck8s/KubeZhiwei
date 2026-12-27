import { describe, it } from 'node:test'
import assert from 'node:assert/strict'
import {
  comparePodMetric,
  fmtCpu,
  fmtHostPct,
  fmtMemBytes,
  parseCpuMilli,
  parseMemBytes,
  pctOf,
  podResources,
} from '../src/lib/metrics.ts'
import { extractContainerDiag } from '../src/lib/pod.ts'
import {
  clearPortsHostPort,
  createEmptyPortRow,
  parseContainerPortRow,
  serializeContainerPortRows,
  syncPortsOnEnableHostNetwork,
  togglePortHostPort,
  updatePortContainerPort,
  validateWorkloadPorts,
} from '../src/lib/workloadPorts.ts'

describe('Pod resource quantity parsing, host share formatting, and metric sorting', () => {
  it('parses CPU quantities across n/u/m/cores/k and rejects invalid strings', () => {
    assert.equal(parseCpuMilli('250m'), 250)
    assert.equal(parseCpuMilli('1.5'), 1500)
    assert.equal(parseCpuMilli('.5'), 500)
    assert.equal(parseCpuMilli('1e-3'), 1)
    assert.equal(parseCpuMilli('64'), 64000)
    assert.equal(parseCpuMilli('5000000n'), 5)
    assert.equal(parseCpuMilli('2000u'), 2)
    assert.equal(parseCpuMilli('1k'), 1_000_000)
    assert.equal(parseCpuMilli(''), undefined)
    assert.equal(parseCpuMilli(undefined), undefined)
    assert.equal(parseCpuMilli('abc'), undefined)
    assert.equal(parseCpuMilli('100abc_m'), undefined)
    assert.equal(parseCpuMilli('500xyz_n'), undefined)
    assert.equal(parseCpuMilli('-500m'), undefined)
    assert.equal(parseCpuMilli('-1'), undefined)
  })

  it('parses memory quantities across binary, decimal, and DecimalExponent suffixes while rejecting malformed strings', () => {
    assert.equal(parseMemBytes('512Mi'), 512 * 1024 ** 2)
    assert.equal(parseMemBytes('2Gi'), 2 * 1024 ** 3)
    assert.equal(parseMemBytes('.5Gi'), 0.5 * 1024 ** 3)
    assert.equal(parseMemBytes('128Ki'), 128 * 1024)
    assert.equal(parseMemBytes('100M'), 100_000_000)
    assert.equal(parseMemBytes('129e6'), 129_000_000)
    assert.equal(parseMemBytes('1.5E+9'), 1_500_000_000)
    assert.equal(parseMemBytes('1E'), 1e18)
    assert.equal(parseMemBytes('4096'), 4096)
    assert.equal(parseMemBytes(''), undefined)
    assert.equal(parseMemBytes('badMi'), undefined)
    assert.equal(parseMemBytes('-512Mi'), undefined)
    assert.equal(parseMemBytes('512MiB'), undefined)
  })

  it('formats CPU, memory, pod quota percentage, and host share percentage with <0.1% and NaN guards', () => {
    assert.equal(fmtCpu(85), '85m')
    assert.equal(fmtCpu(1250), '1.25c')
    assert.equal(fmtMemBytes(256 * 1024 ** 2), '256 MiB')
    assert.equal(fmtMemBytes(2.5 * 1024 ** 3), '2.5 GiB')

    assert.equal(pctOf(250, 500, 1000), 25)
    assert.equal(pctOf(250, 500, undefined), 50)
    assert.equal(pctOf(250, undefined, undefined), undefined)
    assert.equal(pctOf(Number.NaN, 500, 1000), undefined)

    // 0 用量与小占用在 64 核主机 (64000m) 下的精度边界
    assert.equal(fmtHostPct(0, 64000), '0.0%')
    assert.equal(fmtHostPct(5, 64000), '<0.1%') // 0.0078% -> 绝不能四舍五入为 0.0%
    assert.equal(fmtHostPct(31, 64000), '<0.1%') // 0.0484% -> rounded 0.0 -> <0.1%
    assert.equal(fmtHostPct(32, 64000), '0.1%') // 0.05% -> 0.1%
    assert.equal(fmtHostPct(1600, 64000), '2.5%')
    assert.equal(fmtHostPct(100, 0), undefined)
    assert.equal(fmtHostPct(undefined, 64000), undefined)
    assert.equal(fmtHostPct(Number.NaN, 64000), undefined)
    assert.equal(fmtHostPct(100, Number.NaN), undefined)
  })

  it('sums multi-container pod requests and limits accurately', () => {
    const res = podResources({
      spec: {
        containers: [
          { resources: { requests: { cpu: '100m', memory: '128Mi' }, limits: { cpu: '500m' } } },
          { resources: { requests: { cpu: '200m' }, limits: { cpu: '1' } } },
        ],
      },
    })
    assert.equal(res.reqCpu, 300)
    assert.equal(res.limCpu, 1500)
    assert.equal(res.reqMem, 128 * 1024 ** 2)
    assert.equal(res.limMem, undefined)
  })

  it('sorts pods by real usage while pinning missing-metric pods at bottom in BOTH ascend and descend', () => {
    const pods = [
      { metadata: { namespace: 'ns1', name: 'completed-old', creationTimestamp: '2026-11-04T01:00:00Z' } },
      { metadata: { namespace: 'ns1', name: 'idle-zero', creationTimestamp: '2026-11-04T02:00:00Z' } },
      { metadata: { namespace: 'ns1', name: 'busy-high', creationTimestamp: '2026-11-04T03:00:00Z' } },
      { metadata: { namespace: 'ns1', name: 'pending-new', creationTimestamp: '2026-11-04T04:00:00Z' } },
      { metadata: { namespace: 'ns1', name: 'mid', creationTimestamp: '2026-11-04T05:00:00Z' } },
    ]
    const metricMap = new Map([
      ['ns1/idle-zero', { namespace: 'ns1', name: 'idle-zero', cpuUsageMilli: 0, memUsageBytes: 32 * 1024 ** 2 }],
      ['ns1/mid', { namespace: 'ns1', name: 'mid', cpuUsageMilli: 300, memUsageBytes: 512 * 1024 ** 2 }],
      ['ns1/busy-high', { namespace: 'ns1', name: 'busy-high', cpuUsageMilli: 900, memUsageBytes: 128 * 1024 ** 2 }],
    ])

    const descCpu = pods
      .toSorted((a, b) => comparePodMetric(a, b, metricMap, 'cpu', 'descend'))
      .map((p) => p.metadata.name)
    assert.deepEqual(descCpu, ['busy-high', 'mid', 'idle-zero', 'pending-new', 'completed-old'])

    const ascCpu = pods
      .toSorted((a, b) => comparePodMetric(a, b, metricMap, 'cpu', 'ascend'))
      .map((p) => p.metadata.name)
    assert.deepEqual(ascCpu, ['idle-zero', 'mid', 'busy-high', 'pending-new', 'completed-old'])

    const descMem = pods
      .toSorted((a, b) => comparePodMetric(a, b, metricMap, 'memory', 'descend'))
      .map((p) => p.metadata.name)
    assert.deepEqual(descMem, ['mid', 'busy-high', 'idle-zero', 'pending-new', 'completed-old'])
  })
})

describe('Workload hostPort parsing, synchronization, serialization, and validation', () => {
  it('extracts hostPort in ContainerDiag only when positive integer', () => {
    const diag = extractContainerDiag({
      name: 'web',
      image: 'nginx:1.25',
      ports: [
        { name: 'http', containerPort: 8080, hostPort: 8080, protocol: 'TCP' },
        { name: 'metrics', containerPort: 9090, hostPort: 0, protocol: 'TCP' },
      ],
    })
    assert.equal(diag.ports[0].hostPort, 8080)
    assert.equal(diag.ports[1].hostPort, undefined)
  })

  it('syncs hostPort = containerPort during typing (including temporary empty string) and clears hostPort + hostIP on hostNetwork off', () => {
    let row = parseContainerPortRow({ containerPort: 8080, hostPort: 8080, hostIP: '0.0.0.0', protocol: 'TCP' })
    assert.equal(row.hostPortEnabled, true)
    assert.equal(row.hostPort, '8080')

    // 退格清空再输入新端口时，开关状态不丢失且自动同步新端口
    row = updatePortContainerPort(row, '', true)
    assert.equal(row.hostPortEnabled, true)
    assert.equal(row.hostPort, '')
    row = updatePortContainerPort(row, '9090', true)
    assert.equal(row.hostPortEnabled, true)
    assert.equal(row.hostPort, '9090')

    const serialized = serializeContainerPortRows([row])
    assert.deepEqual(serialized, [{ containerPort: 9090, hostPort: 9090, hostIP: '0.0.0.0', protocol: 'TCP' }])

    // 关闭 hostNetwork 自动清除所有容器端口的 hostPort 与附属 hostIP
    const cleared = clearPortsHostPort([{ name: 'web', ports: [row] }])
    assert.equal(cleared[0].ports[0].hostPortEnabled, false)
    assert.equal(cleared[0].ports[0].hostPort, '')
    assert.deepEqual(serializeContainerPortRows(cleared[0].ports), [{ containerPort: 9090, protocol: 'TCP' }])

    // 新建空行切换开关
    let fresh = createEmptyPortRow()
    fresh = updatePortContainerPort(fresh, '8080', true)
    fresh = togglePortHostPort(fresh, true)
    assert.deepEqual(serializeContainerPortRows([fresh]), [{ containerPort: 8080, hostPort: 8080, protocol: 'TCP' }])
  })

  it('preserves untouched legacy hostPort when hostNetwork=false and syncs on enabling hostNetwork', () => {
    const legacyRow = parseContainerPortRow({ name: 'http', containerPort: 8080, hostPort: 18080, protocol: 'TCP' })
    assert.equal(legacyRow.hostPortEnabled, true)
    assert.equal(legacyRow.hostPort, '18080')
    assert.equal(validateWorkloadPorts([{ name: 'app', ports: [legacyRow] }], false), null)
    assert.deepEqual(serializeContainerPortRows([legacyRow]), [
      { name: 'http', containerPort: 8080, hostPort: 18080, protocol: 'TCP' },
    ])

    // 主动开启 hostNetwork 后自动对齐 hostPort = containerPort
    const synced = syncPortsOnEnableHostNetwork([{ name: 'app', ports: [legacyRow] }])
    assert.equal(synced[0].ports[0].hostPort, '8080')
    assert.equal(validateWorkloadPorts(synced, true), null)
  })

  it('rejects invalid port numbers, hostNetwork mismatch, and duplicate (protocol, hostIP, hostPort) including K8s 1.28+ native sidecar initContainers', () => {
    // 1. 非法端口范围
    const outOfRange = parseContainerPortRow({ containerPort: 70000, protocol: 'TCP' })
    assert.match(validateWorkloadPorts([{ name: 'app', ports: [outOfRange] }], true)?.message ?? '', /1-65535/)

    // 2. hostNetwork=true 时 hostPort !== containerPort
    const mismatch = parseContainerPortRow({ containerPort: 8080, hostPort: 18080, protocol: 'TCP' })
    assert.match(validateWorkloadPorts([{ name: 'app', ports: [mismatch] }], true)?.message ?? '', /必须与容器端口/)

    // 3. 跨主容器相同协议相同 hostPort 冲突
    const pA = parseContainerPortRow({ containerPort: 8080, hostPort: 8080, protocol: 'TCP' })
    const pB = parseContainerPortRow({ containerPort: 8080, hostPort: 8080, protocol: 'TCP' })
    const dupErr = validateWorkloadPorts(
      [
        { name: 'web', ports: [pA] },
        { name: 'sidecar', ports: [pB] },
      ],
      true,
    )
    assert.ok(dupErr)
    assert.equal(dupErr.containerIndex, 1)
    assert.match(dupErr.message, /冲突的宿主机端口映射 8080\/TCP/)

    // 4. 相同端口不同协议（TCP vs UDP）或普通串行 Init 容器之间/与主容器之间不冲突
    const pUdp = parseContainerPortRow({ containerPort: 8080, hostPort: 8080, protocol: 'UDP' })
    assert.equal(
      validateWorkloadPorts(
        [
          { name: 'web', isInit: false, ports: [pA, pUdp] },
          { name: 'init-1', isInit: true, ports: [pA] },
          { name: 'init-2', isInit: true, ports: [pB] },
        ],
        true,
      ),
      null,
    )

    // 5. K8s 1.28+ 原生常驻 Sidecar Init 容器 (restartPolicy: 'Always') 与主容器（表单中主容器排前、Init 容器排后）冲突拦截
    const sidecarVsAppErr = validateWorkloadPorts(
      [
        { name: 'web', isInit: false, ports: [pA] },
        { name: 'otel-sidecar', isInit: true, restartPolicy: 'Always', ports: [pB] },
      ],
      true,
    )
    assert.ok(sidecarVsAppErr)
    assert.equal(sidecarVsAppErr.containerIndex, 0)
    assert.match(sidecarVsAppErr.message, /otel-sidecar/)

    // 6. 常驻 Sidecar Init 容器与后续普通 Init 容器冲突拦截（在 Sidecar 之前的普通 Init 容器则允许复用端口）
    assert.equal(
      validateWorkloadPorts(
        [
          { name: 'init-before-sidecar', isInit: true, ports: [pA] },
          { name: 'mesh-sidecar', isInit: true, restartPolicy: 'Always', ports: [pB] },
        ],
        true,
      ),
      null,
    )
    const afterSidecarErr = validateWorkloadPorts(
      [
        { name: 'mesh-sidecar', isInit: true, restartPolicy: 'Always', ports: [pA] },
        { name: 'init-after-sidecar', isInit: true, ports: [pB] },
      ],
      true,
    )
    assert.ok(afterSidecarErr)
    assert.equal(afterSidecarErr.containerIndex, 1)
    assert.match(afterSidecarErr.message, /mesh-sidecar/)

    // 7. 存量不同 hostIP 绑定同一 hostPort 允许通过；相同 hostIP 则拦截
    const pIp1 = parseContainerPortRow({ containerPort: 8080, hostPort: 8080, hostIP: '192.168.1.10', protocol: 'TCP' })
    const pIp2 = parseContainerPortRow({ containerPort: 8080, hostPort: 8080, hostIP: '192.168.1.11', protocol: 'TCP' })
    const pIp1Dup = parseContainerPortRow({ containerPort: 8080, hostPort: 8080, hostIP: '192.168.1.10', protocol: 'TCP' })
    assert.equal(
      validateWorkloadPorts(
        [
          { name: 'c1', ports: [pIp1] },
          { name: 'c2', ports: [pIp2] },
        ],
        false,
      ),
      null,
    )
    const sameIpErr = validateWorkloadPorts(
      [
        { name: 'c1', ports: [pIp1] },
        { name: 'c2', ports: [pIp1Dup] },
      ],
      false,
    )
    assert.ok(sameIpErr)
    assert.match(sameIpErr.message, /192\.168\.1\.10:8080\/TCP/)
  })

  it('includes K8s 1.28+ native sidecar (restartPolicy: Always) in podResources steady-state sum while ignoring one-shot initContainers', () => {
    const res = podResources({
      spec: {
        initContainers: [
          {
            restartPolicy: 'Always',
            resources: {
              requests: { cpu: '100m', memory: '128Mi' },
              limits: { cpu: '500m', memory: '256Mi' },
            },
          },
          {
            // One-shot init container exits before steady state; excluded from steady-state Pod metric denominator
            resources: {
              requests: { cpu: '2', memory: '2Gi' },
              limits: { cpu: '4', memory: '4Gi' },
            },
          },
        ],
        containers: [
          {
            resources: {
              requests: { cpu: '400m', memory: '384Mi' },
              limits: { cpu: '1500m', memory: '768Mi' },
            },
          },
        ],
      },
    })
    assert.equal(res.reqCpu, 500)
    assert.equal(res.limCpu, 2000)
    assert.equal(res.reqMem, (128 + 384) * 1024 * 1024)
    assert.equal(res.limMem, (256 + 768) * 1024 * 1024)
  })
})

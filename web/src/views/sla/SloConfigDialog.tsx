// SLO 目标配置弹窗（持久化至 ConfigMap/kubea-runtime-state）。来自 Sla.tsx 原 SloConfigModal（原 319-453 行）。
// antd InputNumber / AutoComplete / Button / App.useApp 换 NumberInput / SlaDomainInput / CdsButton / useMessage。
// 这个弹窗没有校验文案：范围由 NumberInput 的 min / max 在失焦时夹取，保存时过滤空域名与越界值（与迁移前一致），所以不用 useZodForm。
import { useEffect, useState } from 'react'
import { Plus, Trash2 } from 'lucide-react'
import { getMonitorSLOConfig, updateMonitorSLOConfig } from '../../api/monitor'
import { CdsButton, ConfirmationDialog, Loading, Mono } from '../../components/ui'
import { NumberInput } from '../../components/ui/number-input'
import { useMessage } from '../../components/ui/use-message'
import { SlaDomainInput } from './SlaDomainInput'

const PCT_PROPS = { min: 90, max: 99.999, step: 0.05, precision: 3, suffix: '%' } as const

export function SloConfigDialog({
  availableDomains,
  onClose,
  onSaved,
}: {
  availableDomains: string[]
  onClose: () => void
  onSaved: () => void
}) {
  const message = useMessage()
  const [loading, setLoading] = useState(true)
  // 配置读成功才允许保存：加载中或加载失败时提交体取自初始 state（99.9 与空 rows），会把全部域名 SLO 覆盖成默认值。
  const [loaded, setLoaded] = useState(false)
  const [saving, setSaving] = useState(false)
  const [defaultPct, setDefaultPct] = useState<number>(99.9)
  const [rows, setRows] = useState<{ domain: string; pct: number }[]>([])

  useEffect(() => {
    getMonitorSLOConfig()
      .then((cfg) => {
        const def = cfg.default_slo > 0 && cfg.default_slo <= 1 ? Number((cfg.default_slo * 100).toFixed(4)) : 99.9
        setDefaultPct(def)
        const list = Object.entries(cfg.domain_slos ?? {}).map(([dom, v]) => ({
          domain: dom,
          pct: v > 0 && v <= 1 ? Number((v * 100).toFixed(4)) : 99.9,
        }))
        setRows(list)
        setLoaded(true)
      })
      .catch((e: Error) => message.error(e.message))
      .finally(() => setLoading(false))
  }, [message])

  const submit = async () => {
    setSaving(true)
    try {
      const domainSlos: Record<string, number> = {}
      for (const r of rows) {
        const d = r.domain.trim()
        if (d && r.pct > 0 && r.pct <= 100) {
          domainSlos[d] = Number((r.pct / 100).toFixed(6))
        }
      }
      await updateMonitorSLOConfig({
        default_slo: Number((defaultPct / 100).toFixed(6)),
        domain_slos: domainSlos,
      })
      message.success('SLO 目标配置已保存并同步至集群 ConfigMap')
      onSaved()
      onClose()
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setSaving(false)
    }
  }

  return (
    <ConfirmationDialog
      open
      title="SLO 请求成功率目标设置"
      size="md"
      onClose={onClose}
      onConfirm={submit}
      confirmLabel="保存配置"
      cancelLabel="取消"
      confirmLoading={saving}
      confirmDisabled={loading || !loaded}
    >
      {loading ? (
        <Loading />
      ) : (
        <div>
          <div style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', marginBottom: 14, lineHeight: 1.6 }}>
            设置全局默认 SLO 与各域名专属请求成功率目标（<Mono>2xx</Mono> 与标准 <Mono>3xx</Mono> 视为成功）。30 天错误预算账本将按此目标实时计算，并持久化至{' '}
            <Mono>ConfigMap/kubea-runtime-state</Mono>。
          </div>

          <div style={{ marginBottom: 16 }}>
            <div id="slo-default-label" style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)', marginBottom: 6 }}>
              全局默认 SLO 目标 (%)
            </div>
            <NumberInput
              aria-labelledby="slo-default-label"
              className="w-[180px]"
              {...PCT_PROPS}
              value={defaultPct}
              onChange={(v) => setDefaultPct(v ?? 99.9)}
            />
          </div>

          <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)', marginBottom: 8 }}>
            按域名覆盖 SLO 目标
          </div>
          <div style={{ display: 'flex', flexDirection: 'column', gap: 8, marginBottom: 10 }}>
            {rows.map((r, idx) => (
              <div key={idx} style={{ display: 'flex', gap: 8, alignItems: 'center' }}>
                <div style={{ flex: 1, minWidth: 0 }}>
                  <SlaDomainInput
                    aria-label={`域名 ${idx + 1}`}
                    placeholder="选择或输入域名"
                    value={r.domain}
                    options={availableDomains}
                    onChange={(dom) => setRows(rows.map((item, j) => (j === idx ? { ...item, domain: dom } : item)))}
                  />
                </div>
                <NumberInput
                  aria-label={`域名 ${idx + 1} 的 SLO 目标 (%)`}
                  className="w-[145px] shrink-0"
                  {...PCT_PROPS}
                  value={r.pct}
                  onChange={(v) => setRows(rows.map((item, j) => (j === idx ? { ...item, pct: v ?? 99.9 } : item)))}
                />
                <CdsButton size="icon" aria-label="移除该域名" icon={<Trash2 size="1em" />} onClick={() => setRows(rows.filter((_, j) => j !== idx))} />
              </div>
            ))}
          </div>
          <CdsButton
            variant="link"
            size="xs"
            icon={<Plus size="1em" />}
            onClick={() => {
              const unused = availableDomains.find((d) => !rows.some((r) => r.domain === d)) ?? ''
              setRows([...rows, { domain: unused, pct: 99.95 }])
            }}
          >
            添加域名专属 SLO
          </CdsButton>
        </div>
      )}
    </ConfirmationDialog>
  )
}

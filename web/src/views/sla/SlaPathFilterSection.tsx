import { useState, type CSSProperties } from 'react'
import { Plus, X } from 'lucide-react'
import { CdsButton, Mono } from '../../components/ui'
import { Badge } from '../../components/ui/badge'
import { FieldError } from '../../components/ui/field'
import { Input } from '../../components/ui/input'
import { Switch } from '../../components/ui/switch'
import { appendSlaPathPattern } from '../../lib/slaAlertPresentation'

type PathList = 'websocketPaths' | 'ignoredPaths' | 'latencyExemptPaths'

export interface SlaPathFilterSectionProps {
  sectionStyle: CSSProperties
  ignoreWebSocket: boolean
  websocketPaths: string[]
  ignoredPaths: string[]
  latencyExemptPaths: string[]
  defaultWsPaths: readonly string[]
  defaultLatencyExemptPaths: readonly string[]
  /** 保存时整表校验出的列表级错误（如列表里有仅含 * 的规则），显示在对应列表下面 */
  errors?: Partial<Record<PathList, string>>
  onToggleWebSocket: (checked: boolean) => void
  onChangeWebSocketPaths: (paths: string[]) => void
  onChangeIgnoredPaths: (paths: string[]) => void
  onChangeLatencyExemptPaths: (paths: string[]) => void
}

const monoInputStyle: CSSProperties = {
  fontFamily: 'var(--font-anthropic-mono)',
}

const monoTagStyle: CSSProperties = {
  fontFamily: 'var(--font-anthropic-mono)',
  fontSize: 12,
}

/** 可移除的路径规则标签；移除钮带规则名，读屏能分清是哪一条（ui/badge 自带的移除钮名称固定为「移除」） */
function PatternTag({ pattern, onRemove }: { pattern: string; onRemove: () => void }) {
  return (
    <Badge style={monoTagStyle}>
      {pattern}
      <button
        type="button"
        data-slot="badge-close"
        aria-label={`移除 ${pattern}`}
        onClick={onRemove}
        className="inline-flex size-[1em] items-center justify-center rounded-cds-xs opacity-70 transition-opacity hover:opacity-100"
      >
        <X className="size-[1em]" />
      </button>
    </Badge>
  )
}

export function SlaPathFilterSection({
  sectionStyle,
  ignoreWebSocket,
  websocketPaths,
  ignoredPaths,
  latencyExemptPaths,
  defaultWsPaths,
  defaultLatencyExemptPaths,
  errors,
  onToggleWebSocket,
  onChangeWebSocketPaths,
  onChangeIgnoredPaths,
  onChangeLatencyExemptPaths,
}: SlaPathFilterSectionProps) {
  const [newWsPattern, setNewWsPattern] = useState('')
  const [newIgnoredPattern, setNewIgnoredPattern] = useState('')
  const [newLatencyExemptPattern, setNewLatencyExemptPattern] = useState('')
  // 添加一条仅含 * 的规则时的即时错误（原来是 warning toast），显示在对应输入框下面
  const [addError, setAddError] = useState<{ list: PathList; text: string } | null>(null)

  const addPattern = (
    list: PathList,
    current: string[],
    raw: string,
    onChange: (paths: string[]) => void,
    clear: () => void,
  ) => {
    const res = appendSlaPathPattern(current, raw)
    if (res.error) {
      setAddError({ list, text: res.error })
      return
    }
    setAddError(null)
    if (res.next !== current) {
      onChange(res.next)
    }
    clear()
  }

  const typing = (list: PathList, set: (v: string) => void, v: string) => {
    set(v)
    if (addError?.list === list) setAddError(null)
  }

  const handleAddWs = () =>
    addPattern('websocketPaths', websocketPaths, newWsPattern, onChangeWebSocketPaths, () => setNewWsPattern(''))
  const handleAddIgnored = () =>
    addPattern('ignoredPaths', ignoredPaths, newIgnoredPattern, onChangeIgnoredPaths, () => setNewIgnoredPattern(''))
  const handleAddLatencyExempt = () =>
    addPattern('latencyExemptPaths', latencyExemptPaths, newLatencyExemptPattern, onChangeLatencyExemptPaths, () =>
      setNewLatencyExemptPattern(''),
    )

  const errorOf = (list: PathList) => (addError?.list === list ? addError.text : errors?.[list])

  return (
    <div style={sectionStyle}>
      <div style={{ fontSize: 13, fontWeight: 600, marginBottom: 10 }}>
        5. 全链路忽略路径（WebSocket 与自定义路径）
      </div>

      {/* 上半区：WebSocket 接口过滤 */}
      <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', marginBottom: 8 }}>
        <div>
          <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)' }}>
            忽略 WebSocket 接口
          </div>
          <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 2 }}>
            开启后统一过滤 <Mono>status = 101</Mono> 及命中下方通配符（<Mono>*</Mono>）的请求路径
          </div>
        </div>
        <Switch aria-label="忽略 WebSocket 接口" checked={ignoreWebSocket} onCheckedChange={onToggleWebSocket} />
      </div>

      <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6, marginBottom: 10 }}>
        {websocketPaths.map((pat) => (
          <PatternTag key={pat} pattern={pat} onRemove={() => onChangeWebSocketPaths(websocketPaths.filter((p) => p !== pat))} />
        ))}
      </div>

      <div style={{ display: 'flex', gap: 8 }}>
        <Input
          aria-label="新增 WebSocket 通配路径"
          placeholder="新增 WebSocket 通配路径，如 */realtime/* 或 /stomp/*"
          value={newWsPattern}
          onChange={(e) => typing('websocketPaths', setNewWsPattern, e.target.value)}
          onPressEnter={handleAddWs}
          status={errorOf('websocketPaths') ? 'error' : undefined}
          className="flex-1"
          style={monoInputStyle}
        />
        <CdsButton icon={<Plus size="1em" />} onClick={handleAddWs}>
          添加
        </CdsButton>
        <CdsButton onClick={() => onChangeWebSocketPaths([...defaultWsPaths])}>恢复默认</CdsButton>
      </div>
      <FieldError className="mt-1">{errorOf('websocketPaths')}</FieldError>

      {/* 下半区：自定义业务忽略路径 */}
      <div
        style={{
          marginTop: 14,
          paddingTop: 12,
          borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
        }}
      >
        <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)' }}>
          自定义全链路忽略路径
        </div>
        <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 2, marginBottom: 10 }}>
          独立于 WebSocket 开关，对 SLA 总览、Top 排行、告警与定时巡检全链路生效（静态资源已在 Top 排行与巡检中自动过滤）
        </div>

        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6, marginBottom: 10 }}>
          {ignoredPaths.length === 0 ? (
            <span style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>
              暂未配置自定义忽略路径（可添加如 /ossProxy/*）
            </span>
          ) : (
            ignoredPaths.map((pat) => (
              <PatternTag key={pat} pattern={pat} onRemove={() => onChangeIgnoredPaths(ignoredPaths.filter((p) => p !== pat))} />
            ))
          )}
        </div>

        <div style={{ display: 'flex', gap: 8 }}>
          <Input
            aria-label="新增忽略路径"
            placeholder="新增忽略路径，如 /ossProxy/* 或 */healthz"
            value={newIgnoredPattern}
            onChange={(e) => typing('ignoredPaths', setNewIgnoredPattern, e.target.value)}
            onPressEnter={handleAddIgnored}
            status={errorOf('ignoredPaths') ? 'error' : undefined}
            className="flex-1"
            style={monoInputStyle}
          />
          <CdsButton icon={<Plus size="1em" />} onClick={handleAddIgnored}>
            添加
          </CdsButton>
        </div>
        <FieldError className="mt-1">{errorOf('ignoredPaths')}</FieldError>
      </div>

      {/* 第三区：延迟劣化告警豁免路径 */}
      <div
        style={{
          marginTop: 14,
          paddingTop: 12,
          borderTop: 'var(--cds-ring-hairline) solid var(--cds-border-subtle)',
        }}
      >
        <div style={{ fontSize: 12, fontWeight: 600, color: 'var(--cds-text-secondary)' }}>
          延迟劣化告警豁免路径
        </div>
        <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', marginTop: 2, marginBottom: 10 }}>
          命中以下通配符的接口仅豁免 P95 延迟劣化告警（如文件上传、下载、导出、OSS 代理），仍正常参与 5xx / 499 / 4xx 错误率评估
        </div>

        <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6, marginBottom: 10 }}>
          {latencyExemptPaths.length === 0 ? (
            <span style={{ fontSize: 11, color: 'var(--cds-text-muted)' }}>
              暂未配置延迟豁免路径（可恢复默认 *oss* / *upload* / *download* / *export*）
            </span>
          ) : (
            latencyExemptPaths.map((pat) => (
              <PatternTag key={pat} pattern={pat} onRemove={() => onChangeLatencyExemptPaths(latencyExemptPaths.filter((p) => p !== pat))} />
            ))
          )}
        </div>

        <div style={{ display: 'flex', gap: 8 }}>
          <Input
            aria-label="新增延迟豁免路径"
            placeholder="新增延迟豁免路径，如 *upload* 或 /api/export/*"
            value={newLatencyExemptPattern}
            onChange={(e) => typing('latencyExemptPaths', setNewLatencyExemptPattern, e.target.value)}
            onPressEnter={handleAddLatencyExempt}
            status={errorOf('latencyExemptPaths') ? 'error' : undefined}
            className="flex-1"
            style={monoInputStyle}
          />
          <CdsButton icon={<Plus size="1em" />} onClick={handleAddLatencyExempt}>
            添加
          </CdsButton>
          <CdsButton onClick={() => onChangeLatencyExemptPaths([...defaultLatencyExemptPaths])}>恢复默认</CdsButton>
        </div>
        <FieldError className="mt-1">{errorOf('latencyExemptPaths')}</FieldError>
      </div>
    </div>
  )
}

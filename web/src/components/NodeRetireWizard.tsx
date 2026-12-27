import { useState } from 'react'
import type { ReactNode } from 'react'
import { retireNodeExecute, retireNodePreview } from '../api/k8s'
import type {
  RetireExecuteResult,
  RetirePinnedAction,
  RetirePlan,
  RetirePodItem,
} from '../api/k8s'
import { CdsButton, ConfirmationDialog, Mono } from './ui'
import { WizardExpandable } from './motion/WizardExpandable'
import { SlideCommit } from './motion/SlideCommit'
import { MultiStepLoader } from './motion/MultiStepLoader'
import { notify } from '../lib/notify'
import { Alert } from './ui/alert'
import { Badge } from './ui/badge'
import { DataTable } from './ui/data-table'
import type { DataColumn } from './ui/data-table-model'
import { RadioGroup, RadioGroupItem } from './ui/radio-group'
import { Select } from './ui/select'
import { Switch } from './ui/switch'
import { useMessage } from './ui/use-message'

// 节点退役向导：模式选择 → 计划预览（可调整钉死负载动作）→ 执行结果。
// 退役 = 永久 NoSchedule 污点（kubea.io/retired=true）+ 命令式按名单驱逐；节点本体绝不被删除。

type Step = 'mode' | 'preview' | 'result'

const ACTION_LABEL: Record<RetirePinnedAction, string> = {
  add_toleration: '补容忍（滚动重启一次，留在本节点）',
  evict: '驱逐（重建将 Pending，需自行迁移数据）',
  skip: '本次跳过',
}

export function NodeRetireWizard({
  nodeName,
  cluster,
  open,
  onClose,
  onDone,
}: {
  nodeName: string
  cluster?: string
  open: boolean
  onClose: () => void
  onDone: () => void
}) {
  const message = useMessage()
  const [step, setStep] = useState<Step>('mode')
  const [evict, setEvict] = useState(false)
  const [force, setForce] = useState(false)
  const [plan, setPlan] = useState<RetirePlan | null>(null)
  const [overrides, setOverrides] = useState<Record<string, RetirePinnedAction>>({})
  const [result, setResult] = useState<RetireExecuteResult | null>(null)
  const [busy, setBusy] = useState(false)

  function reset() {
    setStep('mode')
    setEvict(false)
    setForce(false)
    setPlan(null)
    setOverrides({})
    setResult(null)
  }

  async function preview() {
    setBusy(true)
    try {
      const p = await retireNodePreview(nodeName, cluster)
      setPlan(p)
      const ov: Record<string, RetirePinnedAction> = {}
      for (const it of p.pinned ?? []) ov[key(it)] = it.default_action ?? 'add_toleration'
      setOverrides(ov)
      setStep('preview')
    } catch (e) {
      message.error((e as Error).message)
    } finally {
      setBusy(false)
    }
  }

  async function execute() {
    if (!plan) return
    setBusy(true)
    try {
      const ov = (plan.pinned ?? [])
        .filter((it) => (overrides[key(it)] ?? 'add_toleration') !== (it.default_action ?? 'add_toleration'))
        .map((it) => ({ namespace: it.namespace, pod: it.name, action: overrides[key(it)] }))
      const promise = retireNodeExecute(nodeName, { evict, force, pinned_overrides: ov }, cluster)
        .then((result) => ({
          ...result,
          // Go 的空切片可能编码成 null，通知和结果面板都需要可迭代的数组。
          tolerations_added: result.tolerations_added ?? [],
          evicted: result.evicted ?? [],
          failed: result.failed ?? [],
          skipped: result.skipped ?? [],
        }))
      notify.k8sMutation(promise, {
        action: 'retire',
        cluster,
        name: nodeName,
        loading: `正在执行节点退役 ${nodeName}…`,
        success: (r) => ({
          message: r.failed.length > 0 ? `退役完成（${r.failed.length} 项失败）` : `节点 ${nodeName} 退役完成`,
          description: `已驱逐 ${r.evicted.length} 个 Pod · 补容忍 ${r.tolerations_added.length} 项`,
        }),
      })
      const r = await promise
      setResult(r)
      setStep('result')
      onDone()
    } catch {
      /* notify.k8sMutation 已呈现错误 */
    } finally {
      setBusy(false)
    }
  }

  const wizardStepIdx = step === 'mode' ? 0 : step === 'preview' ? 1 : 2

  return (
    <ConfirmationDialog
      open={open}
      title={`节点退役 · ${nodeName}`}
      size="xl"
      onClose={close}
      footer={
        step === 'mode' ? (
          <>
            <CdsButton onClick={close}>取消</CdsButton>
            <CdsButton variant="primary" loading={busy} onClick={preview}>
              生成计划预览
            </CdsButton>
          </>
        ) : step === 'preview' ? (
          <>
            <CdsButton onClick={() => setStep('mode')}>上一步</CdsButton>
            <div className="min-w-[220px]">
              <SlideCommit
                variant="danger"
                label="滑动确认执行退役"
                loading={busy}
                onConfirm={execute}
              />
            </div>
          </>
        ) : (
          <CdsButton variant="primary" onClick={close}>
            完成
          </CdsButton>
        )
      }
    >
      <div className="mb-3">
        <WizardExpandable
          compact
          activeStep={wizardStepIdx}
          allowJumpBack={false}
          steps={[
            { id: 'mode', title: '退役模式' },
            { id: 'preview', title: '计划预览' },
            { id: 'result', title: '执行结果' },
          ]}
        />
      </div>
      {busy && step === 'preview' && (
        <div className="mb-3">
          <MultiStepLoader
            inline
            loading
            title={`正在退役节点 ${nodeName}`}
            currentStep={1}
            steps={[
              '写入 kubea.io/retired=true:NoSchedule 污点',
              '处理钉死负载容忍与驱逐名单',
              '汇总执行结果',
            ]}
          />
        </div>
      )}
      {step === 'mode' && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 16 }}>
          <Alert
            tone="warning"
            showIcon
            title="退役是永久操作：节点将被打上 kubea.io/retired=true:NoSchedule 污点且不提供解除入口。节点本体不会被删除，集群组件与监控组件保留在节点上。"
          />
          <RadioGroup
            aria-label="退役方式"
            value={evict ? 'evict' : 'later'}
            onValueChange={(v) => setEvict(v === 'evict')}
            className="gap-3"
          >
            <ModeOption
              value="evict"
              title="立即驱逐"
              desc="打污点后立即按名单驱逐业务 Pod（尊重 PDB），钉死负载默认补容忍留在本节点"
            />
            <ModeOption
              value="later"
              title="重启后再离开"
              desc="只打污点和补容忍，存量业务 Pod 不动，等其自然重建时调度到其他节点"
            />
          </RadioGroup>
          {evict && (
            <label className="flex items-center gap-2.5" style={{ cursor: 'pointer' }}>
              <Switch checked={force} onCheckedChange={setForce} size="sm" />
              <span style={{ fontSize: 13, fontWeight: 600 }}>
                强制模式：PDB 阻塞时退化为直接删除 Pod（默认关闭，建议保持）
              </span>
            </label>
          )}
        </div>
      )}

      {step === 'preview' && plan && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 14, maxHeight: '60vh', overflowY: 'auto' }}>
          {plan.taint_present && (
            <Alert tone="info" showIcon title="该节点已带退役污点，本次执行将按当前集群状态增量处理（幂等）。" />
          )}
          {(plan.warnings ?? []).map((w, i) => (
            <Alert key={i} tone="warning" showIcon title={w} />
          ))}
          <GroupTable
            title={`钉死负载（${(plan.pinned ?? []).length}）— 因存储/亲和无法离开本节点`}
            items={plan.pinned ?? []}
            columns={[
              podColumn,
              { key: 'reason', title: '钉住原因', render: (_, it) => <ReasonText text={it.reason} /> },
              {
                key: 'owner',
                title: 'Owner',
                render: (_, it) => (
                  <Mono style={{ fontSize: 12 }}>
                    {it.owner_kind}/{it.owner_name}
                  </Mono>
                ),
              },
              {
                key: 'toleration',
                title: '容忍状态',
                width: 90,
                render: (_, it) =>
                  it.toleration_present ? <Badge tone="success">已有容忍</Badge> : <Badge>将注入</Badge>,
              },
              {
                key: 'action',
                title: '动作',
                width: 240,
                render: (_, it) => (
                  <Select<RetirePinnedAction>
                    size="sm"
                    aria-label={`${it.name} 的处理动作`}
                    value={overrides[key(it)] ?? 'add_toleration'}
                    onValueChange={(v) => {
                      if (v) setOverrides({ ...overrides, [key(it)]: v })
                    }}
                    options={(Object.keys(ACTION_LABEL) as RetirePinnedAction[]).map((a) => ({ value: a, label: ACTION_LABEL[a] }))}
                  />
                ),
              },
            ]}
          />
          <GroupTable
            title={evict ? `将立即驱逐（${(plan.evict ?? []).length}）` : `业务 Pod（${(plan.evict ?? []).length}）— 重启后再离开`}
            items={plan.evict ?? []}
            columns={[podColumn, { key: 'warnings', title: '预警', render: (_, it) => <WarningsCell warnings={it.warnings} /> }]}
          />
          <GroupTable
            title={`将保留（${(plan.keep ?? []).length}）`}
            items={plan.keep ?? []}
            columns={[podColumn, { key: 'reason', title: '保留原因', render: (_, it) => <ReasonText text={it.reason} /> }]}
          />
          {(plan.manual ?? []).length > 0 && (
            <GroupTable
              title={`需人工处理（${(plan.manual ?? []).length}）`}
              items={plan.manual ?? []}
              columns={[podColumn, { key: 'reason', title: '原因', render: (_, it) => <ReasonText text={it.reason} /> }]}
            />
          )}
        </div>
      )}

      {step === 'result' && result && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 14 }}>
          <Alert
            tone={result.failed.length > 0 ? 'warning' : 'success'}
            showIcon
            title={
              result.failed.length > 0
                ? `退役已执行，但有 ${result.failed.length} 项失败，请检查失败清单`
                : '退役执行完成'
            }
          />
          <ResultList title="污点" items={result.taint_ensured ? ['kubea.io/retired=true:NoSchedule 已就位'] : []} />
          <ResultList title={`已补容忍（触发滚动重启）（${result.tolerations_added.length}）`} items={result.tolerations_added} />
          <ResultList title={`已驱逐（${result.evicted.length}）`} items={result.evicted} />
          {result.failed.length > 0 && (
            <div>
              <ResultTitle>失败（{result.failed.length}）</ResultTitle>
              <div style={{ display: 'flex', flexDirection: 'column', gap: 6 }}>
                {result.failed.map((f) => (
                  <div key={f.pod} style={{ fontSize: 12 }}>
                    <Mono style={{ fontWeight: 600 }}>{f.pod}</Mono>
                    <span style={{ color: 'var(--cds-error)', marginLeft: 8 }}>{f.reason}</span>
                  </div>
                ))}
              </div>
            </div>
          )}
          <ResultList title={`跳过（${result.skipped.length}）`} items={result.skipped} />
        </div>
      )}
    </ConfirmationDialog>
  )

  function close() {
    reset()
    onClose()
  }
}

function key(it: RetirePodItem) {
  return `${it.namespace}/${it.name}`
}

/** 单选项：整块可点（label 包裹），标题 + 说明 */
function ModeOption({ value, title, desc }: { value: string; title: string; desc: string }) {
  return (
    <label className="flex items-start gap-2.5" style={{ cursor: 'pointer' }}>
      <RadioGroupItem value={value} className="mt-0.5" />
      <span>
        <b>{title}</b>
        <span style={{ display: 'block', fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 500, marginTop: 2 }}>
          {desc}
        </span>
      </span>
    </label>
  )
}

const podColumn: DataColumn<RetirePodItem> = {
  key: 'pod',
  title: 'Pod',
  render: (_, it) => (
    <div>
      <Mono style={{ fontSize: 13, fontWeight: 600 }}>{it.name}</Mono>
      <div style={{ fontSize: 11, color: 'var(--cds-text-tertiary)', fontWeight: 500 }}>{it.namespace}</div>
    </div>
  ),
}

function ReasonText({ text }: { text?: string }) {
  return <span style={{ fontSize: 12, color: 'var(--cds-text-tertiary)', fontWeight: 500 }}>{text ?? '—'}</span>
}

function WarningsCell({ warnings }: { warnings?: string[] }) {
  if (!warnings || warnings.length === 0) return <span style={{ color: 'var(--cds-text-secondary)' }}>—</span>
  return (
    <div style={{ display: 'flex', flexDirection: 'column', gap: 3 }}>
      {warnings.map((w, i) => (
        <span key={i} style={{ fontSize: 12, color: 'var(--cds-warning)', fontWeight: 500 }}>
          {w}
        </span>
      ))}
    </div>
  )
}

function GroupTable({
  title,
  items,
  columns,
}: {
  title: string
  items: RetirePodItem[]
  columns: DataColumn<RetirePodItem>[]
}) {
  return (
    <div>
      <ResultTitle>{title}</ResultTitle>
      {items.length === 0 ? (
        <div style={{ fontSize: 12, color: 'var(--cds-text-secondary)', fontWeight: 500, padding: '6px 0' }}>无</div>
      ) : (
        <DataTable<RetirePodItem>
          size="small"
          columns={columns}
          data={items}
          rowKey={(it) => key(it)}
          pagination={false}
        />
      )}
    </div>
  )
}

function ResultTitle({ children }: { children: ReactNode }) {
  return <div style={{ fontSize: 13, fontWeight: 600, marginBottom: 8 }}>{children}</div>
}

function ResultList({ title, items }: { title: string; items: string[] }) {
  return (
    <div>
      <ResultTitle>{title}</ResultTitle>
      {items.length === 0 ? (
        <div style={{ fontSize: 12, color: 'var(--cds-text-secondary)', fontWeight: 500 }}>无</div>
      ) : (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
          {items.map((it) => (
            <Mono key={it} style={{ fontSize: 12 }}>
              {it}
            </Mono>
          ))}
        </div>
      )}
    </div>
  )
}

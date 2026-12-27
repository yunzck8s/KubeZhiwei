import type { MarketImageArtifact, MarketUploadResult as UploadResult } from '../../api/market'
import { CdsMetaGrid, Mono } from '../../components/ui'
import { Alert } from '../../components/ui/alert'
import { Badge as Tag } from '../../components/ui/badge'
import { DataTable } from '../../components/ui/data-table'
import type { DataColumn } from '../../components/ui/data-table-model'
import { formatBytes } from '../../lib/format'
import {
  getPackageFormatLabel,
  getRuntimeTypeMeta,
  getVariantLabel,
  parseDeployDefaultsHint,
} from '../../lib/marketModel'
import { tagColorToTone } from './marketTagTone'

const CHANGE_TYPE_META: Record<string, { label: string; color: string }> = {
  new_app: { label: '新应用入库', color: 'blue' },
  chart_upgrade: { label: 'Chart 版本升级', color: 'cyan' },
  image_only: { label: '仅镜像热更新', color: 'orange' },
  rehydrate: { label: '归档补传恢复', color: 'green' },
  rehydrated: { label: '归档补传恢复', color: 'green' },
  duplicate: { label: '幂等重复包 (未变更)', color: 'default' },
}

const imageColumns: DataColumn<MarketImageArtifact>[] = [
  {
    key: 'image',
    title: '镜像',
    minWidth: 200,
    render: (_, r) => <Mono style={{ fontSize: 12 }}>{r.image_name}:{r.image_tag}</Mono>,
  },
  {
    key: 'arch',
    title: '架构',
    width: 110,
    render: (_, r) => <Tag>{r.os || 'linux'}/{r.arch || 'amd64'}</Tag>,
  },
  {
    key: 'digest',
    title: 'Digest',
    width: 160,
    render: (_, r) => <Mono style={{ fontSize: 11, color: 'var(--cds-text-tertiary)' }}>{r.digest ? r.digest.slice(0, 19) : '—'}</Mono>,
  },
  {
    key: 'size',
    title: '体积',
    width: 90,
    align: 'right',
    render: (_, r) => <Mono style={{ fontSize: 12 }}>{formatBytes(r.size ?? r.tar_size)}</Mono>,
  },
]

export interface MarketUploadResultProps {
  result: UploadResult
  resultWasDryRun: boolean
}

export function MarketUploadResult({ result, resultWasDryRun }: MarketUploadResultProps) {
  const deployDefaults = parseDeployDefaultsHint(result.deploy_defaults)
  const changeMeta = CHANGE_TYPE_META[result.change_type] ?? { label: result.change_type, color: 'blue' }
  const resultRuntimeMeta = getRuntimeTypeMeta(result.runtime_type)
  const stackSpec = result.stack_spec ?? null
  const isStackResult = Boolean(result.package_kind === 'stack' || stackSpec)

  return (
    <div className="flex flex-col gap-2.5">
      {(result.outcome === 'rehydrated' || (result.rehydrated_count ?? 0) > 0) && (
        <Alert
          tone="success"
          showIcon
          title={`已补传恢复 ${result.rehydrated_count ?? ''} 个镜像的 S3 归档并重置留存期`}
        />
      )}
      <Alert
        tone={result.already_exists ? 'info' : 'success'}
        showIcon
        title={
          <div className="flex flex-wrap items-center gap-2">
            <span>{resultWasDryRun ? '预检解析通过' : '入库完成'}</span>
            <Tag tone={tagColorToTone(changeMeta.color)}>{changeMeta.label}</Tag>
            <Tag tone={tagColorToTone(resultRuntimeMeta.tagColor)}>{resultRuntimeMeta.label}</Tag>
            {(result.package_kind || result.package_format) && (
              <Tag tone={tagColorToTone(isStackResult ? 'geekblue' : 'default')}>
                {getPackageFormatLabel(result.package_kind || result.package_format)}
              </Tag>
            )}
            {result.already_exists && <Tag>已存在相同包 (幂等返回)</Tag>}
          </div>
        }
      />
      <CdsMetaGrid
        size="sm"
        columns={3}
        items={[
          { key: 'app_id', label: '应用 ID', value: result.app_id, mono: true, copyText: result.app_id },
          { key: 'chart_ver', label: 'Chart / 套装版本', value: result.chart_version || '—', mono: true },
          { key: 'app_ver', label: 'App 版本', value: result.app_version || '—', mono: true },
          { key: 'bundle_id', label: '归档 Bundle ID', value: result.bundle_id, mono: true },
          isStackResult && stackSpec
            ? { key: 'stack_steps', label: 'Stack 编排步骤', value: `${stackSpec.steps?.length ?? 0} 步`, mono: true }
            : { key: 'def_ns', label: 'deploy.json 默认命名空间', value: deployDefaults.namespace || '—', mono: true },
          isStackResult && stackSpec
            ? { key: 'stack_params', label: '声明可配参数', value: `${stackSpec.parameters?.length ?? 0} 项`, mono: true }
            : { key: 'def_rel', label: 'deploy.json 默认 Release', value: deployDefaults.releaseName || '—', mono: true },
        ]}
      />
      {isStackResult && stackSpec && (stackSpec.steps?.length ?? 0) > 0 && (
        <div className="px-3 py-2.5" style={{ borderRadius: 'var(--cds-radius)', background: 'var(--cds-surface-3)' }}>
          <div className="mb-1.5 flex flex-wrap items-center justify-between gap-2">
            <span className="text-footnote font-semibold text-[var(--cds-text-primary)]">
              Stack 多组件编排摘要（<Mono>{stackSpec.steps.length}</Mono> 步 · <Mono>{stackSpec.parameters?.length ?? 0}</Mono> 个参数）
            </span>
            {stackSpec.metadata?.default_namespace && (
              <Tag tone={tagColorToTone('blue')}>默认命名空间: {stackSpec.metadata.default_namespace}</Tag>
            )}
          </div>
          <div className="flex flex-wrap gap-1.5">
            {stackSpec.steps.map((st, idx) => (
              <Tag key={st.id} tone={tagColorToTone(st.type === 'helm' ? 'blue' : 'purple')}>
                <Mono>{idx + 1}. {st.id}</Mono> ({st.type})
              </Tag>
            ))}
          </div>
        </div>
      )}
      {((result.variants?.length ?? 0) > 0 || result.hooks_detected || result.binary_spec) && (
        <div className="flex flex-wrap items-center gap-1.5">
          {(result.variants ?? []).map((v) => (
            <Tag key={`${v.variant}-${v.chart_version}`} tone={tagColorToTone('blue')}>
              变体: {getVariantLabel(v.variant, v.variant_label)} · v{v.chart_version}
            </Tag>
          ))}
          {result.hooks_detected?.flyway?.enabled && (
            <Tag tone={tagColorToTone('geekblue')}>
              Flyway SQL: <Mono>{result.hooks_detected.flyway.sql_count}</Mono> 条
              {result.hooks_detected.flyway.default_database ? ` (${result.hooks_detected.flyway.default_database})` : ''}
            </Tag>
          )}
          {result.hooks_detected?.nacos?.enabled && (
            <Tag tone={tagColorToTone('cyan')}>
              Nacos 配置: <Mono>{result.hooks_detected.nacos.config_files.length}</Mono> 个
            </Tag>
          )}
          {result.binary_spec && (
            <Tag tone={tagColorToTone('purple')}>
              二进制中间件: {result.binary_spec.middleware_type}
              {result.binary_spec.service_ports?.length ? ` (端口 ${result.binary_spec.service_ports.join(',')})` : ''}
            </Tag>
          )}
        </div>
      )}
      {result.warnings?.length > 0 && (
        <Alert tone="warning" showIcon title="非阻断提示" description={result.warnings.join('；')} />
      )}
      {result.images?.length > 0 && (
        <DataTable<MarketImageArtifact>
          size="small"
          tableLayout="fixed"
          rowKey={(r) => r.id || `${r.image_name}:${r.image_tag}:${r.arch}`}
          columns={imageColumns}
          data={result.images}
          scroll={{ x: 200 + 110 + 160 + 90 }}
          pagination={false}
        />
      )}
    </div>
  )
}

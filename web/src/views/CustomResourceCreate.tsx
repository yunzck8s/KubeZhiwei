import { Suspense, lazy, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import * as yaml from 'js-yaml'
import { BookOpen, RotateCw, Rocket } from 'lucide-react'
import { useApp } from '../context/AppContext'
import { useApi } from '../hooks/useApi'
import { createCrItem, getCrdDetail } from '../api/k8s'
import type { CrdDetail } from '../api/types'
import { buildCrDetailPath } from '../lib/crdBrand'
import { CrdBrandLogo } from '../components/CrdBrandLogo'
import { CrdSchemaExplorer } from '../components/CrdSchemaExplorer'
import { Card, CardTitle, CdsButton, ErrorState, Loading, PageHeader, SkeletonBlock } from '../components/ui'
import { Alert } from '../components/ui/alert'
import { Badge } from '../components/ui/badge'
import { useMessage } from '../components/ui/use-message'

const YamlEditor = lazy(() => import('../components/YamlEditor'))

function buildInitialYaml(detail: CrdDetail, currentNamespace: string): string {
  const raw = detail.sample_yaml || ''
  if (detail.scope !== 'Namespaced' || !currentNamespace || !raw) return raw
  try {
    const doc = yaml.load(raw)
    if (doc && typeof doc === 'object' && !Array.isArray(doc)) {
      const obj = doc as Record<string, unknown>
      const meta =
        obj.metadata && typeof obj.metadata === 'object' && !Array.isArray(obj.metadata)
          ? { ...(obj.metadata as Record<string, unknown>) }
          : {}
      meta.namespace = currentNamespace
      obj.metadata = meta
      return yaml.dump(obj, { lineWidth: 120, noRefs: true })
    }
  } catch {
    // 若后端骨架解析异常则回退原始样板文本
  }
  return raw
}

export function CustomResourceCreate() {
  const { crd: rawCrd = '' } = useParams()
  const crdName = decodeURIComponent(rawCrd)
  const navigate = useNavigate()
  const message = useMessage()
  const { cluster, namespace } = useApp()

  const detailState = useApi(
    () => getCrdDetail(crdName, cluster),
    [crdName, cluster],
    { enabled: Boolean(crdName), resetKey: `${cluster}/${crdName}` },
  )

  const [yamlText, setYamlText] = useState('')
  const [showSchema, setShowSchema] = useState(true)
  const [submitting, setSubmitting] = useState(false)
  const [submitErr, setSubmitErr] = useState<string | null>(null)

  const [prevLoaded, setPrevLoaded] = useState<CrdDetail | null>(null)
  if (detailState.data && detailState.data !== prevLoaded) {
    setPrevLoaded(detailState.data)
    setYamlText(buildInitialYaml(detailState.data, namespace))
    setSubmitErr(null)
  }

  const detail = detailState.data
  const crdSchema = detail
    ? {
        crdName: detail.name,
        schema: detail.open_api_v3_schema,
        group: detail.group,
        version: detail.storage_version,
        kind: detail.kind,
      }
    : undefined

  async function handleSubmit() {
    if (!detail) return
    setSubmitErr(null)
    try {
      const parsed = yaml.load(yamlText)
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) {
        setSubmitErr('YAML 内容必须为单个有效的 Kubernetes 对象文档')
        return
      }
    } catch (e) {
      setSubmitErr(`YAML 语法错误：${(e as Error).message}`)
      return
    }

    setSubmitting(true)
    try {
      const created = await createCrItem({
        crd: crdName,
        namespace: detail.scope === 'Cluster' ? '' : namespace,
        yaml: yamlText,
        cluster,
      })
      message.success(`已创建 ${created.kind} ${created.name}`)
      navigate(buildCrDetailPath(crdName, created.namespace, created.name))
    } catch (e) {
      const msg = (e as Error).message || '创建失败'
      setSubmitErr(msg)
      message.error(msg)
    } finally {
      setSubmitting(false)
    }
  }

  const crumbLink = 'cds-link [--cds-link-color:var(--cds-interact-text)] [--cds-link-hover-color:var(--cds-interact-hover)]'

  return (
    <div className="cds-page-enter">
      <div className="mb-2.5 flex items-center gap-2 font-semibold text-[var(--cds-text-tertiary)]" style={{ fontSize: 13 }}>
        <Link to="/crds" className={crumbLink}>
          自定义资源
        </Link>
        <span>/</span>
        <Link to={`/crds/${encodeURIComponent(crdName)}`} className={crumbLink}>
          {detail?.kind || crdName}
        </Link>
        <span>/</span>
        <span>新建实例</span>
      </div>

      <PageHeader
        title={`新建 ${detail?.kind || crdName}`}
        badge={
          detail && (
            <div className="flex items-center gap-2">
              <CrdBrandLogo
                group={detail.group}
                kind={detail.kind}
                categories={detail.categories}
                brandKey={detail.brand_key}
                ecosystem={detail.ecosystem}
                size={24}
              />
              <Badge>{detail.storage_version}</Badge>
              <Badge tone={detail.scope === 'Cluster' ? 'interact' : 'neutral'}>
                {detail.scope === 'Cluster' ? 'Cluster 全局' : 'Namespaced'}
              </Badge>
            </div>
          )
        }
        right={
          <div className="flex flex-wrap items-center gap-2">
            <CdsButton variant="secondary" icon={<BookOpen size={14} aria-hidden="true" />} onClick={() => setShowSchema((v) => !v)}>
              {showSchema ? '收起 Schema 字典' : '展开 Schema 字典'}
            </CdsButton>
            {detail && (
              <CdsButton
                variant="secondary"
                icon={<RotateCw size={14} aria-hidden="true" />}
                onClick={() => setYamlText(buildInitialYaml(detail, namespace))}
              >
                重置为 Schema 模板
              </CdsButton>
            )}
            <CdsButton variant="secondary" onClick={() => navigate(`/crds/${encodeURIComponent(crdName)}`)}>取消</CdsButton>
            <CdsButton
              variant="primary"
              icon={<Rocket size={14} aria-hidden="true" />}
              loading={submitting}
              disabled={!detail || submitting}
              onClick={() => void handleSubmit()}
            >
              提交创建
            </CdsButton>
          </div>
        }
      />

      {detailState.error && !detailState.data ? (
        <ErrorState message={detailState.error} retry={detailState.retry} />
      ) : detailState.loading && !detail ? (
        <Card>
          <SkeletonBlock rows={8} />
        </Card>
      ) : (
        <>
          {submitErr && (
            <Alert tone="error" showIcon title="提交自定义资源失败" description={submitErr} className="mb-3" />
          )}

          <div
            className="grid items-start gap-3.5"
            style={{ gridTemplateColumns: showSchema ? 'minmax(0, 1.35fr) minmax(300px, 0.9fr)' : '1fr' }}
          >
            <Card>
              <Suspense fallback={<Loading label="正在加载 YAML 编辑器与 CRD Schema…" rows={6} />}>
                <YamlEditor
                  value={yamlText}
                  filename={`${detail?.plural || 'custom-resource'}.yaml`}
                  crdSchema={crdSchema}
                  onChange={setYamlText}
                  height={560}
                />
              </Suspense>
            </Card>

            {showSchema && detail && (
              <Card>
                <div style={{ marginBottom: 12 }}>
                  <CardTitle>Schema 字段速查</CardTitle>
                </div>
                <CrdSchemaExplorer schema={detail.open_api_v3_schema} compact />
              </Card>
            )}
          </div>
        </>
      )}
    </div>
  )
}
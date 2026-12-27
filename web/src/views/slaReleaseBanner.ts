import type { ReleaseCheckResult, ReleaseRecord } from '../api/monitor.ts'

export interface ReleaseBannerState {
  borderColor: string
  tagColor: 'warning' | 'success' | 'error' | undefined
  tagLabel: string
  bodyText: string
}

/**
 * 解析 SLA 服务详情抽屉「近 N 小时发布变更核查」横幅的五态视觉表现：
 * 1. loading && !rel（首屏加载中，后台静默刷新保持旧态不闪烁）
 * 2. has_release（近期有发布变更）
 * 3. checked && !has_release（已完成核查且近期无发布变更）
 * 4. source === 'error'（核查异常，绝不伪装成无发布）
 * 5. unconfigured（未关联 K8s Deployment）
 */
export function resolveReleaseBannerState(
  rel: ReleaseCheckResult | null | undefined,
  loading: boolean,
): ReleaseBannerState {
  if (loading && !rel) {
    return {
      borderColor: 'var(--cds-text-muted)',
      tagColor: undefined,
      tagLabel: '核查中…',
      bodyText: '正在查询近 24 小时 K8s Deployment 发布变更…',
    }
  }
  if (rel?.has_release) {
    return {
      borderColor: 'var(--cds-warning)',
      tagColor: 'warning',
      tagLabel: '近期有发布变更',
      bodyText: rel.summary,
    }
  }
  if (rel?.checked) {
    return {
      borderColor: 'var(--cds-success)',
      tagColor: 'success',
      tagLabel: '近期无发布变更',
      bodyText: rel.summary,
    }
  }
  if (rel?.source === 'error') {
    return {
      borderColor: 'var(--cds-error)',
      tagColor: 'error',
      tagLabel: '核查异常',
      bodyText: rel.summary || rel.error || '发布变更记录查询异常',
    }
  }
  return {
    borderColor: 'var(--cds-text-muted)',
    tagColor: undefined,
    tagLabel: '未关联 Deployment',
    bodyText: rel?.summary || '暂无核查信息',
  }
}

/** 格式化单条近期发布变更明细行，省略空字段。 */
export function formatReleaseRecordLine(rec: ReleaseRecord): string {
  return [rec.title, rec.version, rec.ticket_id, rec.released_at]
    .map((v) => v?.trim() ?? '')
    .filter(Boolean)
    .join(' · ')
}

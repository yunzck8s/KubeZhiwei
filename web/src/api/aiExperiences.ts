import { rawGet, rawSend } from './client'

export type ExperienceStatus = 'draft' | 'published' | 'deprecated' | 'quarantined'

interface TroubleshootingExperienceContent {
  title: string
  category: string
  symptoms: string
  root_cause: string
  resolution: string
  verification_steps?: string
  applicability?: string
  namespace_scope?: string
  cluster_scope: string
  tags: string[]
}

export interface TroubleshootingExperience extends TroubleshootingExperienceContent {
  id: string
  status: ExperienceStatus
  author_user_id?: string
  author_name?: string
  source_session_id?: string
  hit_count: number
  irrelevant_count?: number
  created_at?: string
  updated_at?: string
  revision?: number
  verified_at?: string
  quarantined_at?: string
  quarantine_reason?: string
  last_referenced_at?: string
  expires_at?: string
  confidence?: number
  source_kind?: string
}

const basePath = '/api/agent/experiences'
const experiencePath = (id: string) => `${basePath}/${encodeURIComponent(id)}`

export const listTroubleshootingExperiences = (params?: { status?: ExperienceStatus; category?: string; q?: string }) =>
  rawGet<TroubleshootingExperience[]>(basePath, params)

export const createTroubleshootingExperience = (body: TroubleshootingExperienceContent) =>
  rawSend<TroubleshootingExperience>('POST', basePath, body)

export const updateTroubleshootingExperience = (id: string, body: Partial<TroubleshootingExperienceContent> & { expected_revision: number }) =>
  rawSend<TroubleshootingExperience>('PUT', experiencePath(id), body)

export const publishTroubleshootingExperience = (id: string, expectedRevision: number) =>
  rawSend<TroubleshootingExperience>('POST', `${experiencePath(id)}/publish`, { expected_revision: expectedRevision })

export const deprecateTroubleshootingExperience = (id: string, expectedRevision: number) =>
  rawSend<TroubleshootingExperience>('POST', `${experiencePath(id)}/deprecate`, { expected_revision: expectedRevision })

export const deleteTroubleshootingExperience = (id: string, expectedRevision: number) =>
  rawSend<unknown>('DELETE', experiencePath(id), undefined, { expected_revision: expectedRevision })

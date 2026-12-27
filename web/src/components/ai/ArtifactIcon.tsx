import { FileArchive, FileCode2, FileSpreadsheet, FileText, GitBranch, Globe, Image } from 'lucide-react'
import type { ArtifactSemanticKind } from './artifactModel'

const icons = {
  html: Globe,
  markdown: FileText,
  pdf: FileText,
  mermaid: GitBranch,
  image: Image,
  office: FileSpreadsheet,
  code: FileCode2,
  other: FileCode2,
  archive: FileArchive,
}

export function ArtifactIcon({
  kind,
  size,
}: {
  kind: ArtifactSemanticKind | 'archive' | 'other'
  size: number
}) {
  const Icon = icons[kind]
  return <Icon size={size} aria-hidden="true" />
}

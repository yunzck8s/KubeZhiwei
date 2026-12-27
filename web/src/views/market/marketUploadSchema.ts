import { z } from 'zod'
import { classifyPackageFileKind } from '../../lib/marketModel'

// 上传弹窗的校验（原 handleStartUpload 开头的 message.warning 链，文案一字不改）。
// 原来逐条 return 只弹第一条，现在每条落到对应字段下面：文件类 → archiveFile / chartFile / imageFiles，应用 ID 类 → appId。
// shortcut: 全部规则放一个 superRefine，issue 顺序固定且与旧链一致；原链的 return 顺序靠 issue 顺序保持，不靠 zod 短路。

export type UploadMode = 'archive' | 'split'

export const uploadFormSchema = z
  .object({
    mode: z.enum(['archive', 'split']),
    archiveFile: z.custom<File>().nullable(),
    chartFile: z.custom<File>().nullable(),
    imageFiles: z.array(z.custom<File>()),
    appId: z.string(),
    displayName: z.string(),
    category: z.string(),
    appType: z.string(),
    runtimeType: z.string(),
    variant: z.string(),
    chartPath: z.string(),
    changelog: z.string(),
    dryRun: z.boolean(),
  })
  .superRefine((v, ctx) => {
    const isToolImageMode = v.appType === 'tool_image' || v.runtimeType === 'tool_image'
    const add = (path: string, message: string) => ctx.addIssue({ code: 'custom', path: [path], message })
    if (v.mode === 'archive') {
      const f = v.archiveFile
      if (!f) {
        add('archiveFile', '请先选择离线应用包 (.tar.gz)、Chart (.tgz) 或镜像包 (.tar)')
        return
      }
      if (f.size <= 0) {
        add('archiveFile', '所选离线包为空文件，无法上传')
        return
      }
      const kind = classifyPackageFileKind(f.name)
      if (kind === 'unknown') {
        add('archiveFile', '仅支持 .tar.gz、.tar.xz、.txz、.tgz 或 .tar 格式的文件')
        return
      }
      if (kind === 'image_tar' && !isToolImageMode && !v.appId.trim()) {
        add('appId', '上传已有应用镜像热更新 (.tar) 时请填写目标应用 ID，或将包类型选为「独立工具镜像」')
      }
      return
    }
    if (!v.chartFile && v.imageFiles.length === 0) {
      add('chartFile', '请至少选择 Chart (.tgz) 或一个镜像 (.tar) 文件')
      return
    }
    if (v.chartFile && (v.chartFile.size <= 0 || !['bundle_tar_gz', 'chart_tgz'].includes(classifyPackageFileKind(v.chartFile.name)))) {
      add('chartFile', 'Chart 文件必须为非空 .tgz 或 .tar.gz')
      return
    }
    for (const img of v.imageFiles) {
      if (img.size <= 0 || !['image_tar', 'bundle_tar_gz', 'chart_tgz'].includes(classifyPackageFileKind(img.name))) {
        add('imageFiles', `镜像文件 ${img.name} 必须为非空 .tar、.tar.gz、.tgz、.tar.xz 或 .txz`)
        return
      }
    }
    if (!v.chartFile && v.imageFiles.length > 0 && !isToolImageMode && !v.appId.trim()) {
      add('appId', '仅上传镜像文件时请填写目标应用 ID，或将包类型选为「独立工具镜像」')
    }
  })

export type UploadFormValues = z.input<typeof uploadFormSchema>

export const UPLOAD_FORM_DEFAULTS: UploadFormValues = {
  mode: 'archive',
  archiveFile: null,
  chartFile: null,
  imageFiles: [],
  appId: '',
  displayName: '',
  category: 'middleware',
  appType: 'bundle',
  runtimeType: '',
  variant: '',
  chartPath: '',
  changelog: '',
  dryRun: false,
}

// 选文件那一刻的两条即时校验（原 selectArchiveFile 的 message.warning）：不通过则不接收这个文件
export function checkArchiveFileOnSelect(f: File): string | null {
  if (f.size <= 0) return '所选文件为空（0 字节），请重新选择'
  if (classifyPackageFileKind(f.name) === 'unknown') return '仅支持 .tar.gz、.tar.xz、.txz、.tgz 或 .tar 格式的离线包/镜像包'
  return null
}

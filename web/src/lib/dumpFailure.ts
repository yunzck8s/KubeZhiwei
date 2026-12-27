import type { DumpRecord } from '../api/types'

const stages = new Map([
  ['client', '连接集群'], ['isolation', '隔离 Pod'], ['pid', '获取 Java 进程 ID'],
  ['attach', '连接 JVM'], ['jmap', 'jmap 生成堆文件'], ['native', 'JVM 原生写盘'],
  ['write', '等待文件写入'], ['validation', '校验 HPROF'], ['copy', '复制堆文件'],
  ['upload', '上传到对象存储'], ['owner', '执行副本心跳检测'], ['execution', '执行任务'],
])

export function dumpFailure(record: Pick<DumpRecord, 'error_message' | 'failure_code' | 'failure_stage'>) {
  const msg = record.error_message || ''
  const stage = stages.get(record.failure_stage ?? '') ?? '未知阶段'
  if (record.failure_code && msg) return { stage, reason: msg }

  // 滚动升级期间旧接口可能附带完整命令和 stderr，只展示能识别的固定文案。
  if (msg.startsWith('执行jmap失败')) {
    if (/command terminated with exit code 137\b/.test(msg)) return { stage: 'jmap 生成堆文件', reason: '进程被强制终止（137）' }
    if (msg.includes('Unable to open socket file') && msg.includes('target process not responding')) {
      return { stage: '连接 JVM', reason: 'JVM 未响应 Attach 请求' }
    }
    return { stage: 'jmap 生成堆文件', reason: 'jmap 生成堆文件失败' }
  }
  return { stage, reason: '原因未知，请按任务 ID 查询日志' }
}

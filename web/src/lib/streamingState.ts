// AI 流式输出状态推导纯函数。
import { getPendingConfirmStatusCopy } from './askUserQuestionModel.ts'

export interface StreamingStateToolBrief {
  id: string
  name: string
  status: 'running' | 'done' | 'error' | 'denied'
  parentId?: string | null
  startedAt?: number
}

export interface StreamingStateConfirmBrief {
  tool_use_id: string
  name: string
  status: 'pending' | 'running' | 'done' | 'error' | 'denied' | 'timeout'
  startedAt?: number
  execStartedAt?: number
}

export interface AssistantStreamingInput {
  tools: readonly StreamingStateToolBrief[]
  confirms?: readonly StreamingStateConfirmBrief[]
  bodyText?: string
  thinking?: string
  isThinkingLive?: boolean
  turnStartedAt?: number
  thinkingSince?: number
  writingSince?: number
}

export interface AssistantStreamingState {
  key: string
  label: string
  since?: number
}

/**
 * 推导助手流式输出加载指示器的阶段文案与计时锚点。
 * 与顶部 TurnProcessTimeline（仅承载工具调用明细）职责解耦，避免同一视口内重复打印具体工具名。
 */
export function resolveAssistantStreamingState(input: AssistantStreamingInput): AssistantStreamingState {
  const {
    tools,
    confirms = [],
    bodyText,
    thinking,
    isThinkingLive = false,
    turnStartedAt,
    thinkingSince,
    writingSince,
  } = input

  const totalCallCount = tools.length + confirms.length
  const pendingConfirm = confirms.find((c) => c.status === 'pending')
  if (pendingConfirm) {
    return {
      key: `confirm-wait:${pendingConfirm.tool_use_id}`,
      label: getPendingConfirmStatusCopy(pendingConfirm.name).streamingLabel,
      since: pendingConfirm.startedAt ?? turnStartedAt,
    }
  }

  const activeMain = tools.filter((t) => t.status === 'running' && !t.parentId)
  if (activeMain.length && activeMain.every((t) => t.name === 'Agent' || t.name === 'Task') &&
      !confirms.some((c) => c.status === 'running')) {
    return {
      key: `delegated:${activeMain[0].id}`,
      label: '主代理正在等待子代理结果…',
      since: activeMain[0].startedAt ?? turnStartedAt,
    }
  }

  const runningTool = tools.findLast((t) => t.status === 'running')
  if (runningTool) {
    return {
      key: runningTool.parentId ? `sub:${runningTool.id}` : `tool:${runningTool.id}`,
      label: runningTool.parentId ? '子代理协同排查中…' : '正在采集集群诊断证据…',
      since: runningTool.startedAt ?? turnStartedAt,
    }
  }

  const runningConfirm = confirms.findLast((c) => c.status === 'running')
  if (runningConfirm) {
    return {
      key: `cf-run:${runningConfirm.tool_use_id}`,
      label: '正在执行已授权操作…',
      since: runningConfirm.execStartedAt ?? runningConfirm.startedAt ?? turnStartedAt,
    }
  }

  if (isThinkingLive) {
    return {
      key: 'thinking',
      label: '深度思考分析中…',
      since: thinkingSince ?? turnStartedAt,
    }
  }

  if (bodyText?.trim()) {
    return {
      key: 'writing',
      label: totalCallCount > 0 ? '正在整理分析…' : '正在生成回复…',
      since: writingSince ?? turnStartedAt,
    }
  }

  if (totalCallCount > 0) {
    return {
      key: `post-tools:${totalCallCount}`,
      label: '正在汇总证据并推理…',
      since: turnStartedAt,
    }
  }

  if (thinking?.trim()) {
    return {
      key: 'post-thinking',
      label: '思考完毕，正在组织回复…',
      since: turnStartedAt,
    }
  }

  return {
    key: 'connecting',
    label: '正在准备诊断环境…',
    since: turnStartedAt,
  }
}

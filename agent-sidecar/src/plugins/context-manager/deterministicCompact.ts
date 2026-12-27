import type { AgentMessage } from '@earendil-works/pi-agent-core';
import { sanitizeArchiveContent } from '../../extensions/storage.ts';
import {
  isKubeaK8sWriteTool,
  isKubeaNotifyTool,
} from '../../remediationPermissions.ts';
import { SECRET_OOB_TOOL_NAME } from '../../interactiveTools.ts';
import { stripThinkTags } from '../../thinking.ts';

const COORD_PATTERNS: ReadonlyArray<{ label: string; re: RegExp }> = [
  { label: 'cluster', re: /\b(?:cluster|集群)[:=\s]+([a-zA-Z0-9._-]{2,64})/gi },
  { label: 'namespace', re: /\b(?:namespace|ns|命名空间)[:=\s]+([a-zA-Z0-9._-]{2,64})/gi },
  { label: 'pod', re: /\b(?:pod)[:=\s]+([a-zA-Z0-9._-]{2,80})/gi },
  { label: 'deployment', re: /\b(?:deployment|deploy|service|svc)[:=\s]+([a-zA-Z0-9._-]{2,80})/gi },
  { label: 'node', re: /\b(?:node|host)[:=\s]+([a-zA-Z0-9._-]{2,80})/gi },
];

const ERROR_CODE_RE = /\b(?:OOMKilled|CrashLoopBackOff|ImagePullBackOff|ErrImagePull|CreateContainerConfigError|Evicted|Pending|50[0-9]|429|404|403|401|499|EXIT_CODE=[1-9]\d*|exit code:\s*[1-9]\d*)\b/gi;
const REF_ID_RE = /\bref_id=([a-zA-Z0-9_-]{4,64})\b/g;
const TICKET_ID_RE = /\bticket_id["':=\s]+([a-zA-Z0-9_-]{4,64})\b/gi;
const EVIDENCE_META_RE = /(?:generated_at|window|is_complete|shown|total|omitted|source_truncated)[^\n,;]{0,48}/gi;

function extractTextFromMessage(msg: AgentMessage): string {
  const m = msg as { content?: unknown };
  if (typeof m.content === 'string') return stripThinkTags(m.content);
  if (!Array.isArray(m.content)) return '';
  const parts: string[] = [];
  for (const b of m.content as Array<{ type?: string; text?: string; name?: string; arguments?: unknown }>) {
    if (!b) continue;
    if (b.type === 'text' && typeof b.text === 'string') {
      parts.push(stripThinkTags(b.text));
    } else if (b.type === 'toolCall' && b.name) {
      parts.push(`CALL ${b.name}(${JSON.stringify(b.arguments ?? {}).slice(0, 200)})`);
    }
  }
  return parts.join('\n');
}

function isWriteLikeTool(toolName: string): boolean {
  return (
    toolName === 'Write' ||
    toolName === 'Edit' ||
    toolName === 'MultiEdit' ||
    toolName === 'Bash' ||
    toolName === 'mcp__kubea__host_exec' ||
    toolName === SECRET_OOB_TOOL_NAME ||
    isKubeaK8sWriteTool(toolName) ||
    isKubeaNotifyTool(toolName) ||
    toolName.startsWith('mcp__kubea__remediate_')
  );
}

/**
 * Deterministic zero-LLM structured extractor (final fallback in L2 `subModel -> mainModel -> deterministic` chain).
 * Strictly preserves coordinates, confirmed facts/evidence scope, executed write/OOB receipts, errors,
 * read files, todos, and archive ref_ids while scrubbing any sensitive credentials.
 */
export function buildDeterministicCompactSummary(messages: readonly AgentMessage[], maxChars = 4000): string {
  const coords = new Set<string>();
  const errors = new Set<string>();
  const writeReceipts: string[] = [];
  const toolFacts: string[] = [];
  const readFiles = new Set<string>();
  const refIds = new Set<string>();
  const tickets = new Set<string>();
  const evidenceMarkers = new Set<string>();
  const userGoals: string[] = [];
  let latestTodoSnapshot = '';

  for (const msg of messages) {
    const anyMsg = msg as { role?: string; toolName?: string; isError?: boolean; content?: unknown };
    if (anyMsg.role === 'system') continue;
    const text = sanitizeArchiveContent(extractTextFromMessage(msg));

    for (const p of COORD_PATTERNS) {
      p.re.lastIndex = 0;
      let m: RegExpExecArray | null;
      while ((m = p.re.exec(text)) !== null) {
        if (coords.size < 24) coords.add(`${p.label}=${m[1]}`);
      }
    }
    ERROR_CODE_RE.lastIndex = 0;
    let em: RegExpExecArray | null;
    while ((em = ERROR_CODE_RE.exec(text)) !== null) {
      if (errors.size < 20) errors.add(em[0]);
    }
    REF_ID_RE.lastIndex = 0;
    let rm: RegExpExecArray | null;
    while ((rm = REF_ID_RE.exec(text)) !== null) {
      if (refIds.size < 16) refIds.add(rm[1]);
    }
    TICKET_ID_RE.lastIndex = 0;
    let tm: RegExpExecArray | null;
    while ((tm = TICKET_ID_RE.exec(text)) !== null) {
      if (tickets.size < 8) tickets.add(tm[1]);
    }
    EVIDENCE_META_RE.lastIndex = 0;
    let evm: RegExpExecArray | null;
    while ((evm = EVIDENCE_META_RE.exec(text)) !== null) {
      if (evidenceMarkers.size < 12) evidenceMarkers.add(evm[0].trim());
    }

    if (anyMsg.role === 'user' && text.trim()) {
      if (userGoals.length < 4) userGoals.push(text.trim().slice(0, 240));
    } else if (anyMsg.role === 'assistant' && Array.isArray(anyMsg.content)) {
      for (const b of anyMsg.content as Array<{ type?: string; name?: string; arguments?: Record<string, unknown> }>) {
        if (b?.type !== 'toolCall' || !b.name) continue;
        if (b.name === 'Read' && typeof b.arguments?.file_path === 'string') {
          readFiles.add(b.arguments.file_path);
        } else if (b.name === 'TodoWrite' && Array.isArray(b.arguments?.todos)) {
          latestTodoSnapshot = (b.arguments.todos as Array<{ content?: string; status?: string }>)
            .map((t) => `[${t.status ?? 'pending'}] ${String(t.content ?? '').slice(0, 80)}`)
            .join('; ');
        }
      }
    } else if (anyMsg.role === 'toolResult') {
      const tName = anyMsg.toolName ?? 'unknown';
      const nonEmptyLines = text.split(/\r?\n/).map((l) => l.trim()).filter(Boolean);
      const criticalLine = nonEmptyLines.find((l) =>
        /\b(?:ERROR|FATAL|WARN|ALERT|SLO_BREACH|OOMKilled|CrashLoopBackOff|panic|HTTP_PROBE|OOM_DUMP|p99_ms|slowlog|blocked_clients|restart_delta|status=[45]\d\d)\b/i.test(l),
      );
      const representativeLine = (criticalLine ?? nonEmptyLines[0] ?? '').slice(0, 220);
      if (isWriteLikeTool(tName)) {
        if (writeReceipts.length < 16) {
          writeReceipts.push(`- ${tName} (${anyMsg.isError ? 'ERROR' : 'OK'}): ${representativeLine}`);
        }
      } else if (toolFacts.length < 20 && representativeLine) {
        toolFacts.push(`- [${tName}${anyMsg.isError ? ' ERROR' : ''}] ${representativeLine}`);
      }
    }
  }

  const sections: string[] = ['[确定性上下文提取摘要（零模型兜底）]'];
  if (userGoals.length > 0) {
    sections.push(`1. 用户目标:\n${userGoals.map((g) => `- ${g}`).join('\n')}`);
  }
  if (coords.size > 0) {
    sections.push(`2. 集群与目标坐标: ${[...coords].join(', ')}`);
  }
  if (errors.size > 0) {
    sections.push(`3. 关键错误与状态码: ${[...errors].join(', ')}`);
  }
  if (writeReceipts.length > 0 || tickets.size > 0) {
    const ticketLine = tickets.size > 0 ? `\n- OOB Secret ticket_id: ${[...tickets].join(', ')}` : '';
    sections.push(`4. 已执行操作回执:\n${writeReceipts.join('\n')}${ticketLine}`);
  }
  if (toolFacts.length > 0) {
    sections.push(`5. 工具证据摘要:\n${toolFacts.slice(-12).join('\n')}`);
  }
  if (evidenceMarkers.size > 0) {
    sections.push(`6. 采样与覆盖范围标记: ${[...evidenceMarkers].join(' | ')}`);
  }
  if (latestTodoSnapshot) {
    sections.push(`7. 最新待办快照: ${latestTodoSnapshot}`);
  }
  if (readFiles.size > 0) {
    sections.push(`8. 已读文件: ${[...readFiles].slice(0, 12).join(', ')}`);
  }
  if (refIds.size > 0) {
    sections.push(`9. 可回查归档引用: ${[...refIds].join(', ')}`);
  }

  const combined = sections.join('\n');
  return combined.length <= maxChars ? combined : `${combined.slice(0, maxChars - 24)}\n...(确定性摘要已截断)`;
}

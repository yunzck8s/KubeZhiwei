import type { AgentTool } from '@earendil-works/pi-agent-core';

/**
 * High-frequency Core tool preference list (~16-20 authorized tools).
 * NEVER treated as a permission grant: actual Core set is strictly the intersection with the
 * turn's already-authorized toolset!
 */
export const PREFERRED_CORE_TOOLS: ReadonlySet<string> = new Set([
  // Essential builtin & runtime tools
  'Read',
  'Glob',
  'Grep',
  'TodoWrite',
  'Skill',
  'Agent',
  'ToolSearch',
  'recall_archived_output',
  'AskUserQuestion',
  'ExitPlanMode',
  'EnterPlanMode',
  // High-frequency diagnostic KubeZhiwei MCP tools
  'mcp__kubea__list_active_alerts',
  'mcp__kubea__get_alert_context',
  'mcp__kubea__get_events',
  'mcp__kubea__get_pod_detail',
  'mcp__kubea__get_pod_logs_k8s',
  'mcp__kubea__query_logs',
  'mcp__kubea__query_metrics',
  'mcp__kubea__get_inspection_snapshot',
  'mcp__kubea__personal_memory_write',
]);

export interface DeferredToolEntry {
  readonly name: string;
  readonly shortName: string;
  readonly category: string;
  readonly tags: readonly string[];
  readonly summary: string;
}

const CATEGORY_TAGS: ReadonlyArray<{ test: RegExp; category: string; tags: readonly string[] }> = [
  { test: /oom/i, category: 'oom', tags: ['oom', 'heap', 'dump', 'memory', 'oomkilled', '内存', '溢出'] },
  { test: /slo|sla|error_detail/i, category: 'sla-gateway', tags: ['sla', 'slo', 'gateway', 'nginx', '4xx', '5xx', 'latency', 'slow', '慢接口', '网关'] },
  { test: /crd|custom_resource/i, category: 'crd', tags: ['crd', 'custom', 'operator', '资源定义'] },
  { test: /host|probe_host/i, category: 'host', tags: ['host', 'node', 'ssh', 'systemd', '宿主机', '节点', '远程'] },
  { test: /topology/i, category: 'topology', tags: ['topology', 'workload', 'deployment', 'service', 'ingress', '拓扑'] },
  { test: /pod_metrics|node_metrics/i, category: 'metrics', tags: ['cpu', 'memory', 'metrics', 'node', 'pod', 'restart', '指标', '重启'] },
  { test: /http_probe/i, category: 'probe', tags: ['http', 'probe', 'endpoint', 'status', '404', '502', '探测'] },
  { test: /secret/i, category: 'secret', tags: ['secret', 'credential', 'key', 'oob', '密钥'] },
  { test: /memory|experience/i, category: 'memory', tags: ['memory', 'experience', 'knowledge', '记忆', '经验'] },
  { test: /remediate/i, category: 'remediation', tags: ['remediate', 'restart', 'scale', 'rollback', 'delete', '自愈'] },
  { test: /k8s_(?:rollout|scale|rollback|delete|patch|apply)/i, category: 'k8s-write', tags: ['write', 'restart', 'scale', 'rollback', 'patch', 'apply', '变更'] },
  { test: /wecom|notify/i, category: 'notify', tags: ['wecom', 'notify', 'alert', '通知', '企微'] },
  { test: /^mcp__kubernetes__/i, category: 'k8s-mcp', tags: ['kubernetes', 'kubectl', 'pod', 'node', 'resource', '集群'] },
  { test: /^Bash$|^Write$|^Edit$|^MultiEdit$/i, category: 'workspace-shell', tags: ['bash', 'shell', 'write', 'edit', 'file', '脚本', '文件'] },
];

const CONTROL_CHARS_RE = /[\u0000-\u001f\u007f]+/g;
const INJECTION_PREFIX_RE = /(?:ignore\s+previous|system\s*:|assistant\s*:|<\s*\/?\s*system\s*>)/gi;

/**
 * Treat tool descriptions as untrusted metadata: strip control chars, neutralize prompt injection
 * markers, and clamp length before injecting into compact index or ToolSearch results.
 */
export function sanitizeToolSummary(raw: string, maxLen = 84): string {
  const cleaned = (raw ?? '')
    .replace(CONTROL_CHARS_RE, ' ')
    .replace(INJECTION_PREFIX_RE, '')
    .replace(/\s+/g, ' ')
    .trim();
  if (cleaned.length <= maxLen) return cleaned;
  return `${cleaned.slice(0, maxLen - 1)}…`;
}

function classifyTool(tool: AgentTool<any>): DeferredToolEntry {
  const shortName = tool.name
    .replace(/^mcp__kubea__/, '')
    .replace(/^mcp__kubernetes__/, 'k8s:');
  let category = 'general';
  const tags = new Set<string>(shortName.toLowerCase().split(/[_:\-\s]+/).filter(Boolean));
  for (const rule of CATEGORY_TAGS) {
    if (rule.test.test(tool.name)) {
      category = rule.category;
      for (const t of rule.tags) tags.add(t);
    }
  }
  return {
    name: tool.name,
    shortName,
    category,
    tags: [...tags],
    summary: sanitizeToolSummary(tool.description || shortName),
  };
}

export interface ToolCatalogSplit {
  readonly coreNames: readonly string[];
  readonly deferredEntries: readonly DeferredToolEntry[];
  readonly deferredByName: ReadonlyMap<string, DeferredToolEntry>;
}

/**
 * Partition the turn's already-authorized toolset into Core (~16-20 tools) and Deferred.
 * Never adds any tool that is not present in `authorizedTools`.
 */
export function partitionAuthorizedTools(authorizedTools: readonly AgentTool<any>[]): ToolCatalogSplit {
  const coreNames: string[] = [];
  const deferredEntries: DeferredToolEntry[] = [];
  const deferredByName = new Map<string, DeferredToolEntry>();

  for (const tool of authorizedTools) {
    if (PREFERRED_CORE_TOOLS.has(tool.name)) {
      coreNames.push(tool.name);
    } else {
      const entry = classifyTool(tool);
      deferredEntries.push(entry);
      deferredByName.set(entry.name, entry);
    }
  }

  return { coreNames, deferredEntries, deferredByName };
}

/**
 * Build a compact ~300-500 token index of authorized Deferred tools grouped by category.
 */
export function buildCompactDeferredIndex(entries: readonly DeferredToolEntry[], maxChars = 1800): string {
  if (entries.length === 0) return '';
  const byCat = new Map<string, string[]>();
  for (const e of entries) {
    const list = byCat.get(e.category) ?? [];
    list.push(e.shortName);
    byCat.set(e.category, list);
  }
  const lines: string[] = [
    `[按需工具目录] 以下 ${entries.length} 个已授权工具未预加载完整 Schema，需要时调用 \`ToolSearch({query})\` 立即解锁：`,
  ];
  for (const [cat, names] of [...byCat.entries()].sort((a, b) => a[0].localeCompare(b[0]))) {
    lines.push(`- ${cat}: ${names.join(', ')}`);
  }
  const full = lines.join('\n');
  if (full.length <= maxChars) return full;
  return `${full.slice(0, maxChars - 24)}\n...(其余按关键字用 ToolSearch 检索)`;
}

function tokenizeQuery(query: string): string[] {
  const q = query.trim().toLowerCase();
  if (!q) return [];
  const rawTokens = q.split(/[\s,，、/|;:]+/).filter(Boolean);
  const out = new Set<string>();
  for (const t of rawTokens) {
    out.add(t);
    for (const part of t.split(/[_-]+/).filter((p) => p.length >= 2)) {
      out.add(part);
    }
  }
  return [...out];
}

export interface ToolSearchMatch {
  readonly entry: DeferredToolEntry;
  readonly score: number;
}

/**
 * Deterministic keyword/tag/name search over ONLY the turn's authorized Deferred catalog.
 */
export function searchDeferredCatalog(
  query: string,
  entries: readonly DeferredToolEntry[],
  limit = 6,
): ToolSearchMatch[] {
  const q = query.trim().toLowerCase();
  const cappedLimit = Math.max(1, Math.min(20, Math.floor(limit)));
  if (!q) {
    return entries.slice(0, cappedLimit).map((entry) => ({ entry, score: 1 }));
  }
  const tokens = tokenizeQuery(q);
  const scored: ToolSearchMatch[] = [];

  for (const entry of entries) {
    const nameLower = entry.name.toLowerCase();
    const shortLower = entry.shortName.toLowerCase();
    const summaryLower = entry.summary.toLowerCase();
    const catLower = entry.category.toLowerCase();
    let score = 0;

    if (nameLower === q || shortLower === q) score += 100;
    else if (nameLower.includes(q) || shortLower.includes(q)) score += 50;
    if (catLower === q || catLower.includes(q)) score += 30;

    for (const tok of tokens) {
      if (shortLower === tok || nameLower === tok) score += 40;
      else if (shortLower.includes(tok) || nameLower.includes(tok)) score += 20;
      if (entry.tags.some((t) => t === tok)) score += 25;
      else if (entry.tags.some((t) => t.includes(tok) || (tok.length >= 2 && tok.includes(t)))) score += 12;
      if (summaryLower.includes(tok)) score += 8;
    }

    if (score > 0) {
      scored.push({ entry, score });
    }
  }

  scored.sort((a, b) => b.score - a.score || a.entry.name.localeCompare(b.entry.name));
  return scored.slice(0, cappedLimit);
}

import { existsSync, readdirSync, readFileSync } from 'node:fs';
import { join, resolve } from 'node:path';
import {
  BUILTIN_WRITE_TOOLS,
  checkScopedToolDecision,
  isScopedRestricted,
  shouldEnableKubernetesMcp,
  withEvidenceRules,
  type ExecutionScope,
} from '../../chatScope.ts';
import { assertOutsideWorkspace } from '../../extensions/storage.ts';
import { isInteractiveUserTool } from '../../interactiveTools.ts';
import {
  K8S_MCP_READONLY_TOOLS,
  KUBEA_MCP_REMEDIATION_TOOLS,
  isKubeaK8sWriteTool,
  isKubeaMemoryWriteTool,
  isKubeaNotifyTool,
} from '../../remediationPermissions.ts';
import {
  HOST_EXPLORER_KUBEA_TOOLS,
  K8S_INSPECTOR_KUBEA_TOOLS,
  OBS_INVESTIGATOR_KUBEA_TOOLS,
  SUBAGENT_HARD_BANNED_TOOL_SET,
  type SubagentConfig,
} from '../../subagents.ts';
import { verifyConfinedDir, verifyConfinedRegularFile } from '../../userConfigDir.ts';

export const WORKSPACE_ANALYST_TOOLS = ['Read', 'Glob', 'Grep', 'recall_archived_output'] as const;
export const EVIDENCE_VERIFIER_TOOLS = [] as const;
export const MAX_EXPERT_TURNS = 30;

const ALLOWED_FRONTMATTER_KEYS: ReadonlySet<string> = new Set([
  'name',
  'description',
  'maxTurns',
  'tools',
  'prompt',
]);
const EXPERT_NAME_RE = /^[a-z][a-z0-9-]{1,48}$/;
const ALLOWED_BUILTIN_READONLY: ReadonlySet<string> = new Set(WORKSPACE_ANALYST_TOOLS);
const REMEDIATION_TOOL_SET: ReadonlySet<string> = new Set(KUBEA_MCP_REMEDIATION_TOOLS);

export interface ExpertSpec {
  name: string; description: string; systemPrompt: string;
  maxTurns: number; tools: string[]; source: 'builtin' | 'admin'; allowZeroTools?: boolean;
}
export interface ExpertLoadError { file: string; reason: string; }
export interface ParsedExpertDefinition { name: string; description: string; maxTurns: number; tools: string[]; prompt: string; }

/**
 * Intersect candidate specialist tools with:
 * 1. Physical removal of SUBAGENT_HARD_BANNED_TOOLS and all write/interactive/remediation/notify tools.
 * 2. Live ExecutionScope restrictions (fail-closed when scope is missing or restricted).
 * 3. Optional currently registered tool universe (so disabled builtin/plugin tools are never granted).
 */
export function intersectSpecialistTools(
  candidates: readonly string[],
  scope?: ExecutionScope,
  opts?: {
    k8sMcpEnabled?: boolean;
    availableToolNames?: ReadonlySet<string>;
  },
): string[] {
  if (!scope) return [];
  const restricted = isScopedRestricted(scope);
  const allowedMcp = restricted
    ? new Set((scope.allowed_mcp_tools ?? []).map((t) => t.trim()).filter(Boolean))
    : null;
  const k8sAllowed = Boolean(opts?.k8sMcpEnabled && shouldEnableKubernetesMcp(scope));
  const seen = new Set<string>();
  const out: string[] = [];

  for (const raw of candidates) {
    const tool = raw.trim();
    if (!tool || seen.has(tool)) continue;
    if (
      SUBAGENT_HARD_BANNED_TOOL_SET.has(tool) ||
      BUILTIN_WRITE_TOOLS.has(tool) ||
      isInteractiveUserTool(tool) ||
      isKubeaK8sWriteTool(tool) ||
      isKubeaMemoryWriteTool(tool) ||
      isKubeaNotifyTool(tool) ||
      REMEDIATION_TOOL_SET.has(tool)
    ) {
      continue;
    }
    if (tool.startsWith('mcp__kubernetes__')) {
      if (!k8sAllowed || !K8S_MCP_READONLY_TOOLS.has(tool)) continue;
      if (opts?.availableToolNames && !opts.availableToolNames.has(tool)) continue;
    } else if (tool.startsWith('mcp__kubea__')) {
      if (restricted && !allowedMcp!.has(tool)) continue;
      if (checkScopedToolDecision(tool, scope).denyReason) continue;
      if (opts?.availableToolNames && !opts.availableToolNames.has(tool)) continue;
    } else if (ALLOWED_BUILTIN_READONLY.has(tool)) {
      if (opts?.availableToolNames && !opts.availableToolNames.has(tool)) continue;
    } else {
      // Fail-closed: unknown non-MCP/non-readonly-builtin tool names are never granted to specialists.
      continue;
    }
    seen.add(tool);
    out.push(tool);
  }
  return out;
}

/**
 * Resolve the admin-configured declarative experts directory.
 * Strictly refuses any path residing inside the user workspace (workspaceCwd).
 */
export function resolveAdminExpertsDir(opts: {
  configuredDir?: string;
  envDir?: string;
  claudeConfigDir?: string;
  workspaceCwd?: string;
}): string | null {
  const candidate =
    opts.configuredDir?.trim() ||
    opts.envDir?.trim() ||
    process.env.EXPERT_AGENTS_DIR?.trim() ||
    (opts.claudeConfigDir?.trim() ? resolve(opts.claudeConfigDir, '..', 'experts') : '');
  if (!candidate) return null;
  const resolvedDir = resolve(candidate);
  assertOutsideWorkspace(resolvedDir, opts.workspaceCwd);
  return resolvedDir;
}

function stripOptionalQuotes(raw: string): string {
  const s = raw.trim();
  if ((s.startsWith('"') && s.endsWith('"')) || (s.startsWith("'") && s.endsWith("'"))) {
    return s.slice(1, -1);
  }
  return s;
}

/**
 * Parse a declarative admin specialist Markdown file with strict frontmatter validation.
 * Allowed frontmatter keys ONLY: `name`, `description`, `maxTurns`, `tools`, `prompt`.
 * Rejects unknown keys, invalid names, `maxTurns > 30`, or missing required fields.
 */
export function parseDeclarativeExpertMarkdown(
  rawContent: string,
  sourceLabel = '<memory>',
): ParsedExpertDefinition {
  const norm = rawContent.replace(/\r\n/g, '\n');
  if (!norm.startsWith('---\n')) {
    throw new Error(`${sourceLabel}: missing YAML frontmatter header (---)`);
  }
  const endIdx = norm.indexOf('\n---', 4);
  if (endIdx < 0) {
    throw new Error(`${sourceLabel}: unterminated YAML frontmatter block`);
  }
  const fmBlock = norm.slice(4, endIdx);
  const body = norm.slice(endIdx + 4).replace(/^\s*\n/, '').trim();
  const lines = fmBlock.split('\n');

  const fields = new Map<string, unknown>();
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (!line.trim() || line.trimStart().startsWith('#')) {
      i++;
      continue;
    }
    const kv = /^([a-zA-Z0-9_-]+)\s*:(.*)$/.exec(line);
    if (!kv) {
      throw new Error(`${sourceLabel}: invalid frontmatter syntax at line ${i + 2}`);
    }
    const key = kv[1];
    const rest = kv[2].trim();
    if (!ALLOWED_FRONTMATTER_KEYS.has(key)) {
      throw new Error(`${sourceLabel}: unknown frontmatter field "${key}"`);
    }
    if (fields.has(key)) {
      throw new Error(`${sourceLabel}: duplicate frontmatter field "${key}"`);
    }

    if (rest === '|' || rest === '>') {
      const blockLines: string[] = [];
      i++;
      while (i < lines.length && (lines[i].startsWith('  ') || lines[i].startsWith('\t') || lines[i].trim() === '')) {
        blockLines.push(lines[i].replace(/^(?:  |\t)/, ''));
        i++;
      }
      fields.set(key, rest === '>' ? blockLines.join(' ').trim() : blockLines.join('\n').trim());
      continue;
    }

    if (rest === '') {
      const items: string[] = [];
      i++;
      while (i < lines.length && /^\s*-\s+/.test(lines[i])) {
        items.push(stripOptionalQuotes(lines[i].replace(/^\s*-\s+/, '')));
        i++;
      }
      fields.set(key, items);
      continue;
    }

    if (rest.startsWith('[') && rest.endsWith(']')) {
      const inner = rest.slice(1, -1).trim();
      const items = inner
        ? inner.split(',').map((part) => stripOptionalQuotes(part)).filter(Boolean)
        : [];
      fields.set(key, items);
      i++;
      continue;
    }

    fields.set(key, stripOptionalQuotes(rest));
    i++;
  }

  const name = typeof fields.get('name') === 'string' ? (fields.get('name') as string).trim() : '';
  if (!name || name === 'general-purpose' || !EXPERT_NAME_RE.test(name)) {
    throw new Error(`${sourceLabel}: invalid expert name "${name}"`);
  }
  const description = typeof fields.get('description') === 'string' ? (fields.get('description') as string).trim() : '';
  if (!description || description.length > 500) {
    throw new Error(`${sourceLabel}: description must be a non-empty string <= 500 chars`);
  }
  const rawMaxTurns = fields.get('maxTurns');
  let maxTurns = 15;
  if (rawMaxTurns !== undefined) {
    const num = typeof rawMaxTurns === 'number' ? rawMaxTurns : Number(rawMaxTurns);
    if (!Number.isInteger(num) || num < 1 || num > MAX_EXPERT_TURNS) {
      throw new Error(`${sourceLabel}: maxTurns must be an integer between 1 and ${MAX_EXPERT_TURNS}, got ${String(rawMaxTurns)}`);
    }
    maxTurns = num;
  }
  const rawTools = fields.get('tools');
  let tools: string[] = [];
  if (rawTools !== undefined) {
    if (!Array.isArray(rawTools) || !rawTools.every((t) => typeof t === 'string')) {
      throw new Error(`${sourceLabel}: tools must be a list of tool names`);
    }
    tools = rawTools.map((t) => t.trim()).filter(Boolean);
  }
  const fmPrompt = typeof fields.get('prompt') === 'string' ? (fields.get('prompt') as string).trim() : '';
  const prompt = fmPrompt && body ? `${fmPrompt}\n\n${body}` : (fmPrompt || body);
  if (!prompt) throw new Error(`${sourceLabel}: prompt must be provided in frontmatter or markdown body`);
  return { name, description, maxTurns, tools, prompt };
}

/**
 * Load declarative `.md` specialist files from an admin-owned directory strictly outside user workspace.
 */
export function loadAdminDeclarativeExperts(opts: {
  expertsDir: string;
  workspaceCwd?: string;
  existingNames?: ReadonlySet<string>;
}): { experts: ParsedExpertDefinition[]; errors: ExpertLoadError[] } {
  const dir = resolve(opts.expertsDir);
  assertOutsideWorkspace(dir, opts.workspaceCwd);
  if (!existsSync(dir)) return { experts: [], errors: [] };

  const dirCheck = verifyConfinedDir(dir, dir);
  if (!dirCheck.ok) {
    return { experts: [], errors: [{ file: dir, reason: dirCheck.error ?? 'experts directory rejected' }] };
  }

  const seenNames = new Set<string>(opts.existingNames ?? []);
  const experts: ParsedExpertDefinition[] = [];
  const errors: ExpertLoadError[] = [];

  const entries = readdirSync(dir)
    .filter((f) => f.toLowerCase().endsWith('.md'))
    .sort((a, b) => a.localeCompare(b));

  for (const fileName of entries) {
    const absPath = join(dir, fileName);
    const check = verifyConfinedRegularFile(dir, absPath);
    if (!check.ok) {
      errors.push({ file: fileName, reason: check.error ?? 'non-regular or symlink file rejected' });
      continue;
    }
    try {
      const content = readFileSync(check.realPath, 'utf8');
      const parsed = parseDeclarativeExpertMarkdown(content, fileName);
      if (seenNames.has(parsed.name)) {
        errors.push({ file: fileName, reason: `duplicate specialist name "${parsed.name}"` });
        continue;
      }
      seenNames.add(parsed.name);
      experts.push(parsed);
    } catch (err) {
      errors.push({ file: fileName, reason: err instanceof Error ? err.message : String(err) });
    }
  }

  return { experts, errors };
}

export interface BuildExpertSpecsOptions {
  scope?: ExecutionScope; k8sMcpEnabled?: boolean; subagentConfig?: SubagentConfig;
  includeExtendedBuiltins?: boolean; availableToolNames?: ReadonlySet<string>;
  expertsDir?: string; claudeConfigDir?: string; workspaceCwd?: string; loadAdminExperts?: boolean;
}

/**
 * Build authorized read-only specialist specs:
 * - Always retains the 3 core built-ins (`k8s-inspector`, `obs-investigator`, `host-explorer`).
 * - When `includeExtendedBuiltins` is true, adds read-only `workspace-analyst` and zero-write `evidence-verifier`.
 * - Optionally loads admin declarative `.md` experts (NEVER from `workspaceCwd`) and intersects all tools
 *   against `SUBAGENT_HARD_BANNED_TOOLS` and live `ExecutionScope`.
 */
export function buildExpertSpecs(opts: BuildExpertSpecsOptions): {
  specs: Record<string, ExpertSpec> | undefined;
  errors: ExpertLoadError[];
} {
  if (opts.subagentConfig?.enabled === false || !opts.scope) {
    return { specs: undefined, errors: [] };
  }

  const specs: Record<string, ExpertSpec> = {};
  const toolOpts = { k8sMcpEnabled: opts.k8sMcpEnabled, availableToolNames: opts.availableToolNames };

  const k8sCandidates: string[] = [...K8S_INSPECTOR_KUBEA_TOOLS];
  if (opts.k8sMcpEnabled && shouldEnableKubernetesMcp(opts.scope)) {
    k8sCandidates.push(...K8S_MCP_READONLY_TOOLS);
  }
  const k8sTools = intersectSpecialistTools(k8sCandidates, opts.scope, toolOpts);
  if (k8sTools.length > 0) {
    specs['k8s-inspector'] = {
      name: 'k8s-inspector',
      description: '集群资源探查员：只读探查 Kubernetes Pod/Deployment/Event/CRD/OOM/拓扑/容器日志与 Secret 元数据。',
      systemPrompt:
        '你是集群资源探查员（只读子代理）。仅使用已授权的只读 Kubernetes/KubeZhiwei MCP 工具收集客观事实，严禁尝试任何写操作或编造数据。' +
        '只查分配给你的证据，复用上游已提供的事实。优先按目标范围批量查询，一批通常 1–4 次调用，避免逐对象遍历。已有充分证据立即返回，不要换工具重复读取同一对象。' +
        '仅在缺项、冲突、过期或明确要求连续采样时补查。无法从当前状态还原的历史事实标为未知。返回简短的结构化事实摘要，列出对象、时间、证据和局限。',
      maxTurns: 15,
      tools: k8sTools,
      source: 'builtin',
    };
  }

  const obsTools = intersectSpecialistTools(OBS_INVESTIGATOR_KUBEA_TOOLS, opts.scope, toolOpts);
  if (obsTools.length > 0) {
    specs['obs-investigator'] = {
      name: 'obs-investigator',
      description: '日志指标分析员：只读分析活跃告警、告警上下文、日志、PromQL 指标、SLO/SLA 错误明细与巡检快照。',
      systemPrompt:
        '你是日志指标分析员（只读子代理）。仅使用已授权的只读可观测性 MCP 工具排查告警、日志异常、指标突刺与 SLA 错误分布，严禁执行任何写操作。返回精炼的定量证据摘要。',
      maxTurns: 15,
      tools: obsTools,
      source: 'builtin',
    };
  }

  const hostTools = intersectSpecialistTools(HOST_EXPLORER_KUBEA_TOOLS, opts.scope, toolOpts);
  if (hostTools.length > 0) {
    specs['host-explorer'] = {
      name: 'host-explorer',
      description: '宿主机探查员：只读查询纳管主机清单、实时探针指纹与远程只读文件（严格禁止 host_exec 与 Bash）。',
      systemPrompt:
        '你是宿主机探查员（只读子代理）。仅使用已授权的只读主机工具检查节点负载指纹与远程只读日志/配置，严禁尝试远程命令执行或任何写操作。',
      maxTurns: 12,
      tools: hostTools,
      source: 'builtin',
    };
  }

  if (opts.includeExtendedBuiltins) {
    const wsTools = intersectSpecialistTools(WORKSPACE_ANALYST_TOOLS, opts.scope, toolOpts);
    if (wsTools.length > 0) {
      specs['workspace-analyst'] = {
        name: 'workspace-analyst',
        description: '工作区与归档分析员：仅使用只读 Read/Glob/Grep/recall_archived_output 分析本地文件与受管归档证据。',
        systemPrompt:
          '你是工作区与归档分析员（只读子代理）。仅使用授权的 Read、Glob、Grep 和 recall_archived_output 检视工作区文件与受管归档片段，严禁写入、执行 Bash 或修改任何资源。',
        maxTurns: 12,
        tools: wsTools,
        source: 'builtin',
      };
    }

    specs['evidence-verifier'] = {
      name: 'evidence-verifier',
      description: '证据复核员：零写工具只读复核候选结论、采集时间戳、覆盖范围与样本局限，防止样本外推全量。',
      systemPrompt:
        '你是证据复核员（零写工具只读子代理）。请对照提供的候选结论与结构化证据引用，逐项核验 generated_at、采样时间、时间窗、shown/total/is_complete、报错遗漏与样本外推风险，严格区分已确认事实与未验证推断。先给复核结论，再列影响处置的关键依据和未知项，不重复转述全量材料。控制在 300 字内。',
      maxTurns: 4,
      tools: [...EVIDENCE_VERIFIER_TOOLS],
      source: 'builtin',
      allowZeroTools: true,
    };
  }

  const errors: ExpertLoadError[] = [];
  if (opts.loadAdminExperts) {
    try {
      const adminDir = resolveAdminExpertsDir({
        configuredDir: opts.expertsDir,
        claudeConfigDir: opts.claudeConfigDir,
        workspaceCwd: opts.workspaceCwd,
      });
      if (adminDir) {
        const loaded = loadAdminDeclarativeExperts({
          expertsDir: adminDir,
          workspaceCwd: opts.workspaceCwd,
          existingNames: new Set(Object.keys(specs)),
        });
        errors.push(...loaded.errors);
        for (const def of loaded.experts) {
          const allowed = intersectSpecialistTools(def.tools, opts.scope, toolOpts);
          if (def.tools.length > 0 && allowed.length === 0) {
            errors.push({ file: def.name, reason: 'all declared tools were stripped by hard bans or live scope' });
            continue;
          }
          specs[def.name] = {
            name: def.name,
            description: def.description,
            systemPrompt: def.prompt,
            maxTurns: def.maxTurns,
            tools: allowed,
            source: 'admin',
            allowZeroTools: def.tools.length === 0,
          };
        }
      }
    } catch (err) {
      errors.push({ file: opts.expertsDir ?? 'experts_dir', reason: err instanceof Error ? err.message : String(err) });
    }
  }

  for (const spec of Object.values(specs)) {
    spec.systemPrompt = withEvidenceRules(spec.systemPrompt);
  }
  return { specs: Object.keys(specs).length > 0 ? specs : undefined, errors };
}

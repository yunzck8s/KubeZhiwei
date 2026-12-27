import { createHash } from 'node:crypto';
import type { AgentMessage, StreamFn } from '@earendil-works/pi-agent-core';
import { normalizeContext, type Api, type Model } from '@earendil-works/pi-ai';
import { sanitizeArchiveContent } from '../../extensions/storage.ts';
import type { EvidenceReviewResult, EvidenceTargetKind, EvidenceVerdict } from '../../harness/types.ts';
import { isUtilityReasoningModel, resolveUtilityMaxTokens, stripThinkTags } from '../../thinking.ts';

export const DEFAULT_VERIFIER_TIMEOUT_MS = 15_000;
export const DEFAULT_REASONING_VERIFIER_TIMEOUT_MS = 23_000;
export const VERIFIER_BASE_VISIBLE_TOKENS = 1400;
export const MAX_VERIFIER_REVISIONS = 1;

const VERIFIER_SYSTEM_PROMPT = `你是 KubeZhiwei 平台的只读证据复核器（零写工具、干净上下文）。
请严格对照提供的候选结论与结构化证据摘要，检查：
1. generated_at、采样时间（timestamp / last_checked_at）与查询时间窗（window）是否区分清楚、无混淆或过期伪装现况。
2. 覆盖范围（shown / total / omitted / is_complete / selection / source_truncated）是否被准确引用；严禁把 is_complete=false、抽样、Top N、topk 或截断结果外推为全量结论（例如使用“全部/所有/均/唯一/从未/100%”）。
3. 工具报错（ERROR:）或空序列是否被错误表述为零或不存在。
4. 关键断言是否有对应的证据引用（ref_id 或工具输出）支撑。

严格只输出合法 JSON 对象，禁止输出任何额外说明或 Markdown：
{"verdict":"pass"|"revise"|"insufficient","findings":["..."],"evidence_refs":["..."]}`;

const UNIVERSAL_CLAIM_RE = /(?:全部|所有|均无|均为|均为正常|均已|唯一|仅此|从未|无任何|100%|\ball\b|\bnone\b|\bevery\b)/i;
const ZERO_ERROR_CLAIM_RE = /(?:0\s*个(?:异常|错误|告警|失败)|无异常|无错误|无告警|没有错误|全部正常|zero errors|no errors)/i;
const LIVE_STATE_CLAIM_RE = /(?:当前|最新|实时|目前|过去\s*\d+\s*(?:分钟|小时|天)|截至)/;
const TIME_CITATION_RE = /(?:\d{4}-\d{2}-\d{2}|\d{1,2}:\d{2}|generated_at|timestamp|window|窗口|采集时间|采样时间|最近\s*\d+)/i;
const REF_ID_EXTRACT_RE = /\bart_[a-zA-Z0-9_-]{4,60}\b/g;

export interface StructuredEvidenceDigest {
  evidenceRefs: string[];
  toolNames: string[];
  generatedAtValues: string[];
  windowValues: string[];
  timestamps: string[];
  incompleteSignals: string[];
  toolErrors: string[];
  digestText: string;
}

export function computeEvidenceContentSha256(content: string): string {
  return createHash('sha256').update(content.trim(), 'utf8').digest('hex');
}

export function classifyGatedTool(toolName: string, input?: Record<string, unknown>): EvidenceTargetKind | null {
  if (toolName === 'mcp__kubea__send_wecom_notification') {
    const mode = typeof input?.mode === 'string' ? input.mode.trim().toLowerCase() : '';
    return mode === 'html_report' ? 'report' : 'wecom_notification';
  }
  if (toolName === 'ExitPlanMode') return 'exit_plan';
  if (toolName.startsWith('mcp__kubea__remediate_')) return 'remediation';
  if (toolName === 'mcp__kubea__generate_inspection_report' || toolName === 'mcp__kubea__send_inspection_report') {
    return 'report';
  }
  return null;
}

function extractTextContent(content: unknown): string {
  if (typeof content === 'string') return content;
  if (Array.isArray(content)) {
    return content
      .map((b: { type?: string; text?: string }) => (b?.type === 'text' && typeof b.text === 'string' ? b.text : ''))
      .join('\n');
  }
  return '';
}

export function extractLatestAssistantDraft(messages: readonly AgentMessage[]): string {
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i] as { role?: string; content?: unknown; stopReason?: string };
    if (m.role !== 'assistant' || m.stopReason === 'error') continue;
    const text = stripThinkTags(extractTextContent(m.content)).trim();
    if (text) return text;
  }
  return '';
}

export function extractCandidateTextForTool(
  toolName: string,
  input: Record<string, unknown>,
  messages: readonly AgentMessage[],
): string {
  if (toolName === 'mcp__kubea__send_wecom_notification') {
    const body = input.content ?? input.message ?? input.text ?? input.markdown;
    return typeof body === 'string' && body.trim() ? body.trim() : JSON.stringify(input);
  }
  if (toolName === 'ExitPlanMode') {
    const plan = input.plan ?? input.summary;
    if (typeof plan === 'string' && plan.trim()) return plan.trim();
    const draft = extractLatestAssistantDraft(messages);
    return draft || JSON.stringify(input);
  }
  if (toolName === 'mcp__kubea__remediate_scale_deployment' || toolName === 'mcp__kubea__remediate_rollback_deployment') {
    // Match the Go L2 submission binding independently of object key order.
    return JSON.stringify([toolName.slice('mcp__kubea__'.length), input.namespace, input.deployment,
      toolName.endsWith('scale_deployment') ? input.target_replicas : 0, input.reason])
      .replace(/[<>&\u2028\u2029]/g, (char) => '\\u' + char.charCodeAt(0).toString(16).padStart(4, '0'));
  }
  const draft = extractLatestAssistantDraft(messages);
  return JSON.stringify({ tool: toolName, input, ...(draft ? { conclusion: draft.slice(0, 2000) } : {}) });
}

export function extractStructuredEvidenceFromMessages(
  messages: readonly AgentMessage[],
  extraRefs: readonly string[] = [],
): StructuredEvidenceDigest {
  const refSet = new Set<string>(extraRefs.filter(Boolean));
  const toolSet = new Set<string>();
  const genAtSet = new Set<string>();
  const winSet = new Set<string>();
  const tsSet = new Set<string>();
  const incomplete: string[] = [];
  const toolErrors: string[] = [];
  const snippets: string[] = [];

  for (const raw of messages) {
    const m = raw as { role?: string; toolName?: string; isError?: boolean; content?: unknown };
    const text = sanitizeArchiveContent(stripThinkTags(extractTextContent(m.content)));
    for (const match of text.matchAll(REF_ID_EXTRACT_RE)) {
      refSet.add(match[0]);
    }
    if (m.role !== 'toolResult') continue;
    const tName = m.toolName || 'tool';
    toolSet.add(tName);
    if (m.isError || /^ERROR:/m.test(text)) {
      toolErrors.push(`${tName}: ${text.slice(0, 160)}`);
    }
    if (/"is_complete"\s*:\s*false|source_truncated\s*=\s*true|"source_truncated"\s*:\s*true|\btopk\s*\(/i.test(text)) {
      incomplete.push(`${tName}: is_complete=false / truncated / topk sample`);
    }
    const omittedMatch = /"omitted"\s*:\s*(\d+)/.exec(text);
    if (omittedMatch && Number(omittedMatch[1]) > 0) {
      incomplete.push(`${tName}: omitted=${omittedMatch[1]}`);
    }
    if (/"total"\s*:\s*null/.test(text)) {
      incomplete.push(`${tName}: total=null (unknown population)`);
    }
    for (const gm of text.matchAll(/"generated_at"\s*:\s*"([^"]{4,64})"/g)) genAtSet.add(gm[1]);
    for (const wm of text.matchAll(/"window"\s*:\s*"([^"]{1,64})"/g)) winSet.add(wm[1]);
    for (const tm of text.matchAll(/"(?:timestamp|last_checked_at)"\s*:\s*"([^"]{4,64})"/g)) tsSet.add(tm[1]);
    snippets.push(`[${tName}${m.isError ? ' ERROR' : ''}] ${text.slice(0, 500)}`);
  }

  const summaryHeader = [
    `tools_called: ${[...toolSet].join(', ') || '(none)'}`,
    `evidence_refs: ${[...refSet].join(', ') || '(none)'}`,
    `generated_at: ${[...genAtSet].join(', ') || '(none)'}`,
    `window: ${[...winSet].join(', ') || '(none)'}`,
    `timestamps: ${[...tsSet].slice(0, 6).join(', ') || '(none)'}`,
    `incomplete_or_sampled: ${incomplete.join('; ') || '(none)'}`,
    `tool_errors: ${toolErrors.join('; ') || '(none)'}`,
  ].join('\n');

  const digestText = `${summaryHeader}\n\n${snippets.slice(-10).join('\n')}`.slice(0, 6000);
  return {
    evidenceRefs: [...refSet],
    toolNames: [...toolSet],
    generatedAtValues: [...genAtSet],
    windowValues: [...winSet],
    timestamps: [...tsSet],
    incompleteSignals: incomplete,
    toolErrors,
    digestText,
  };
}

export function runDeterministicEvidenceChecks(
  candidateText: string,
  evidence: StructuredEvidenceDigest,
  opts?: { requireRefs?: boolean },
): { findings: string[]; severeInsufficient: boolean } {
  const clean = candidateText.trim();
  const findings: string[] = [];
  let severeInsufficient = false;

  if (!clean) {
    return { findings: ['候选结论为空，无法通过证据复核'], severeInsufficient: true };
  }
  if (opts?.requireRefs && evidence.evidenceRefs.length === 0 && evidence.toolNames.length === 0) {
    findings.push('已开启 require_refs，但本轮缺少任何结构化证据引用或只读工具结果');
    severeInsufficient = true;
  }
  if (evidence.incompleteSignals.length > 0 && UNIVERSAL_CLAIM_RE.test(clean)) {
    findings.push(
      `检测到样本外推全量风险：证据含不完整/抽样/截断范围（${evidence.incompleteSignals.slice(0, 3).join('; ')}），但候选结论使用了全量断言，须限定在已核查样本范围`,
    );
  }
  if (evidence.toolErrors.length > 0 && ZERO_ERROR_CLAIM_RE.test(clean)) {
    findings.push(
      `检测到报错当零风险：存在工具查询报错或缺失（${evidence.toolErrors.slice(0, 2).join('; ')}），禁止将其表述为零错误或全部正常`,
    );
  }
  if (
    LIVE_STATE_CLAIM_RE.test(clean) &&
    evidence.toolNames.length === 0 &&
    evidence.evidenceRefs.length === 0
  ) {
    findings.push('候选结论声明了当前/近期运行状态，但本轮缺少任何只读工具取数或结构化证据引用');
    severeInsufficient = true;
  } else if (
    LIVE_STATE_CLAIM_RE.test(clean) &&
    (evidence.generatedAtValues.length > 0 || evidence.windowValues.length > 0) &&
    !TIME_CITATION_RE.test(clean)
  ) {
    findings.push('候选结论未标注快照 generated_at、采集时间或统计时间窗（window），请补充时效口径');
  }
  return { findings, severeInsufficient };
}

export function parseVerifierJsonOutput(
  rawText: string,
): { verdict: EvidenceVerdict; findings: string[]; evidenceRefs: string[] } | null {
  const cleaned = stripThinkTags(rawText)
    .trim()
    .replace(/^```(?:json)?\s*/i, '')
    .replace(/\s*```$/, '')
    .trim();
  if (!cleaned) return null;
  let parsed: unknown;
  try {
    parsed = JSON.parse(cleaned);
  } catch {
    const start = cleaned.indexOf('{');
    const end = cleaned.lastIndexOf('}');
    if (start < 0 || end <= start) return null;
    try {
      parsed = JSON.parse(cleaned.slice(start, end + 1));
    } catch {
      return null;
    }
  }
  if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return null;
  const obj = parsed as Record<string, unknown>;
  const verdict = obj.verdict;
  if (verdict !== 'pass' && verdict !== 'revise' && verdict !== 'insufficient') return null;
  const findings = Array.isArray(obj.findings)
    ? obj.findings.filter((f): f is string => typeof f === 'string' && Boolean(f.trim())).map((f) => f.trim())
    : [];
  const evidenceRefs = Array.isArray(obj.evidence_refs)
    ? obj.evidence_refs.filter((r): r is string => typeof r === 'string' && Boolean(r.trim())).map((r) => r.trim())
    : [];
  return { verdict, findings, evidenceRefs };
}

export async function persistEvidenceReviewToGo(opts: {
  bffUrl?: string;
  sidecarToken?: string;
  mcpScopeToken?: string;
  sessionId: string;
  turnId: string;
  ownerUserId?: string;
  review: EvidenceReviewResult;
  fetchFn?: typeof fetch;
}): Promise<{ persisted: boolean; reviewId?: string }> {
  const base = (opts.bffUrl ?? '').trim().replace(/\/+$/, '');
  if (!base) return { persisted: false };
  const fetchFn = opts.fetchFn ?? globalThis.fetch;
  const scopeTok = opts.mcpScopeToken?.trim() ?? '';
  try {
    const res = await fetchFn(`${base}/api/agent/internal/evidence-reviews`, {
      method: 'POST',
      headers: {
        'content-type': 'application/json',
        ...(opts.sidecarToken ? { authorization: `Bearer ${opts.sidecarToken}` } : {}),
        ...(scopeTok ? { 'X-Kubea-MCP-Scope': scopeTok } : {}),
      },
      body: JSON.stringify({
        session_id: opts.sessionId,
        turn_id: opts.turnId,
        owner_user_id: opts.ownerUserId ?? '',
        target_kind: opts.review.target_kind,
        content_sha256: opts.review.content_sha256,
        verdict: opts.review.verdict,
        findings: opts.review.findings,
        evidence_refs: opts.review.evidence_refs,
      }),
      signal: AbortSignal.timeout(4000),
    });
    if (!res.ok) return { persisted: false };
    const body = (await res.json().catch(() => ({}))) as { data?: { review_id?: string }; review_id?: string };
    const reviewId = body?.data?.review_id ?? body?.review_id;
    return { persisted: true, ...(reviewId ? { reviewId } : {}) };
  } catch {
    return { persisted: false };
  }
}

export interface RunEvidenceVerifierOptions {
  candidateText: string;
  targetKind: EvidenceTargetKind;
  evidence: StructuredEvidenceDigest;
  sessionId: string;
  turnId: string;
  ownerUserId?: string;
  subModel?: Model<Api>;
  subStreamFn?: StreamFn;
  mainModel?: Model<Api>;
  mainStreamFn?: StreamFn;
  mandatory?: boolean;
  requireRefs?: boolean;
  timeoutMs?: number;
  signal?: AbortSignal;
  bffUrl?: string;
  sidecarToken?: string;
  mcpScopeToken?: string;
  fetchFn?: typeof fetch;
  now?: () => number;
}

/**
 * Execute one clean-context read-only evidence verification pass.
 */
export async function runEvidenceVerifierPass(opts: RunEvidenceVerifierOptions): Promise<EvidenceReviewResult> {
  const now = opts.now ?? Date.now;
  const startedAt = now();
  const contentSha256 = computeEvidenceContentSha256(opts.candidateText);
  const det = runDeterministicEvidenceChecks(opts.candidateText, opts.evidence, { requireRefs: opts.requireRefs });

  const attempts: Array<{ model: Model<Api>; streamFn: StreamFn }> = [];
  if (opts.subModel && opts.subStreamFn) attempts.push({ model: opts.subModel, streamFn: opts.subStreamFn });
  if (
    opts.mainModel &&
    opts.mainStreamFn &&
    (!opts.subModel || opts.mainModel.id !== opts.subModel.id || opts.mainModel.api !== opts.subModel.api || opts.mainStreamFn !== opts.subStreamFn)
  ) {
    attempts.push({ model: opts.mainModel, streamFn: opts.mainStreamFn });
  }

  let llmResult: { verdict: EvidenceVerdict; findings: string[]; evidenceRefs: string[] } | null = null;
  let modelUsed = 'deterministic';
  let llmError: string | null = attempts.length === 0 ? '未配置可用的证据复核模型' : null;

  const userPrompt = [
    `[待复核目标类型] ${opts.targetKind}`,
    `[候选结论]\n${sanitizeArchiveContent(opts.candidateText).slice(0, 6000)}`,
    `[结构化证据摘要]\n${opts.evidence.digestText}`,
  ].join('\n\n');

  for (const attempt of attempts) {
    if (opts.signal?.aborted) {
      llmError = '证据复核已中止';
      break;
    }
    const maxTokens = resolveUtilityMaxTokens(attempt.model, VERIFIER_BASE_VISIBLE_TOKENS);
    const timeoutMs = Math.max(
      500,
      opts.timeoutMs ?? (isUtilityReasoningModel(attempt.model) ? DEFAULT_REASONING_VERIFIER_TIMEOUT_MS : DEFAULT_VERIFIER_TIMEOUT_MS),
    );
    const ac = new AbortController();
    const onParentAbort = () => ac.abort(opts.signal?.reason ?? 'aborted');
    opts.signal?.addEventListener('abort', onParentAbort, { once: true });
    const timer = setTimeout(() => ac.abort('verifier_timeout'), timeoutMs);
    timer.unref?.();
    try {
      const context = normalizeContext({
        systemPrompt: VERIFIER_SYSTEM_PROMPT,
        messages: [{ role: 'user', content: userPrompt, timestamp: now() }],
      });
      const response = await (await attempt.streamFn(attempt.model, context, { signal: ac.signal, maxTokens })).result();
      if (response.stopReason === 'stop') {
        const parsed = parseVerifierJsonOutput(extractTextContent(response.content));
        if (parsed) {
          llmResult = parsed;
          modelUsed = attempt.model.name;
          llmError = null;
          break;
        }
        llmError = '证据复核器返回非法 JSON 输出';
      } else {
        llmError = response.errorMessage || `复核模型异常终止 (${response.stopReason})`;
      }
    } catch (err) {
      llmError = err instanceof Error ? err.message : String(err);
    } finally {
      clearTimeout(timer);
      opts.signal?.removeEventListener('abort', onParentAbort);
    }
  }

  let verdict: EvidenceVerdict;
  const findingsSet = new Set<string>(det.findings);
  const refsSet = new Set<string>(opts.evidence.evidenceRefs);

  if (llmResult) {
    for (const f of llmResult.findings) findingsSet.add(f);
    for (const r of llmResult.evidenceRefs) refsSet.add(r);
    verdict = llmResult.verdict;
    // Deterministic violations may escalate 'pass' -> 'revise'/'insufficient', never downgrade.
    if (verdict === 'pass' && det.findings.length > 0) {
      verdict = det.severeInsufficient ? 'insufficient' : 'revise';
    }
  } else if (opts.mandatory) {
    verdict = 'insufficient';
    findingsSet.add(`强制证据复核不可用（${llmError ?? '未知错误'}），按 fail-closed 策略保留草稿并阻断外发`);
  } else {
    verdict = det.severeInsufficient ? 'insufficient' : det.findings.length > 0 ? 'revise' : 'pass';
    if (llmError) findingsSet.add(`已回落至规则核查（${llmError}）`);
  }

  const review: EvidenceReviewResult = {
    session_id: opts.sessionId,
    turn_id: opts.turnId,
    target_kind: opts.targetKind,
    verdict,
    findings: [...findingsSet],
    evidence_refs: [...refsSet],
    content_sha256: contentSha256,
    model_used: modelUsed,
    duration_ms: Math.max(0, now() - startedAt),
  };

  const persisted = await persistEvidenceReviewToGo({
    bffUrl: opts.bffUrl,
    sidecarToken: opts.sidecarToken,
    mcpScopeToken: opts.mcpScopeToken,
    sessionId: opts.sessionId,
    turnId: opts.turnId,
    ownerUserId: opts.ownerUserId,
    review,
    fetchFn: opts.fetchFn,
  });
  if (persisted.reviewId) review.review_id = persisted.reviewId;

  return review;
}

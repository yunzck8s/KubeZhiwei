import type { StreamFn } from '@earendil-works/pi-agent-core';
import { normalizeContext, type Api, type Model } from '@earendil-works/pi-ai';
import type { BashGuardDecision, ShellRiskTier } from '../bash-ast-guard/index.ts';
import type { GrayZoneClassification, GrayZoneDecision, PermissionMode } from '../../harness/types.ts';
import { resolveUtilityMaxTokens, stripThinkTags } from '../../thinking.ts';

export const DEFAULT_GRAYZONE_TIMEOUT_MS = 4000;
export const MAX_GRAYZONE_TIMEOUT_MS = 4000;

export type GrayZoneTarget = 'local_bash' | 'remote_host';

export interface GrayZoneCallMeta {
  target?: GrayZoneTarget;
  astSummary?: string;
}

const GRAYZONE_SYSTEM_PROMPT = `你是 KubeZhiwei 终端命令灰区安全分类器。仅评估无法被静态 AST 完全确认或处于高危灰区（Tier 2）的复杂 shell 命令风险。
规则：
- 若命令存在破坏性、提权、凭据窃取、隐蔽外联、持久化写入或不可逆系统/集群变更风险，输出 decision: "deny"。
- 若命令意图不明确或可能产生副作用，输出 decision: "ask"，并给出简洁清晰的风险解释供审批人参考。
- 严禁猜测安全；不要输出任何非 JSON 文本。
严格输出 JSON：{"decision":"allow"|"ask"|"deny","reason":"简短中文原因"}`;

const POTENTIAL_SECRET_RE =
  /(?:Bearer\s+[A-Za-z0-9._~+/=-]{8,}|sk-[A-Za-z0-9_-]{10,}|eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}|-----BEGIN\s+[A-Z0-9\s]+PRIVATE KEY-----|\/etc\/kubernetes\/(?:super-)?admin\.conf|\/etc\/(?:g?shadow|sudoers)|id_(?:rsa|ed25519|ecdsa)|client-key-data|\b(?:SIDECAR_TOKEN|KUBEA_MCP_TOKEN|KUBEA_AGENT_SECRET|AWS_SECRET_ACCESS_KEY|KUBECONFIG)\b|(?:password|passwd|secret|api[_-]?key|access[_-]?token|private[_-]?key)\s*[:=]\s*\S+)/i;

export function containsPotentialSecret(command: string): boolean {
  return POTENTIAL_SECRET_RE.test(command);
}

/**
 * Determine whether the optional gray-zone classifier is eligible to run.
 * Supports BOTH `Bash` (interactive `auto` mode on AST-`unknown` / Tier 2 grayzone)
 * AND `mcp__kubea__host_exec` (interactive modes on Tier 2 / AST-`unknown`).
 * NEVER runs on Tier 3 hard-blocked `deny`, Tier 0 `readonly`, Tier 1 `standard_ops`,
 * OOB Secret, or unattended runs.
 */
export function isGrayZoneClassifierEligible(opts: {
  enabled: boolean;
  effectiveMode: PermissionMode;
  unattended: boolean;
  toolName: string;
  astDecision?: BashGuardDecision;
  tier?: ShellRiskTier;
  isGrayzone?: boolean;
}): boolean {
  if (!opts.enabled) return false;
  if (opts.unattended || opts.effectiveMode === 'dontAsk' || opts.effectiveMode === 'plan') return false;
  if (opts.astDecision === 'deny' || opts.tier === 3 || opts.tier === 0 || opts.tier === 1) return false;

  if (opts.toolName === 'Bash') {
    if (opts.effectiveMode !== 'auto') return false;
    return opts.astDecision === 'unknown' || (opts.tier === 2 && opts.isGrayzone === true);
  }
  if (opts.toolName === 'mcp__kubea__host_exec') {
    if (opts.effectiveMode === 'bypassPermissions') return false;
    return opts.tier === 2 || opts.astDecision === 'unknown';
  }
  return false;
}

export function parseGrayZoneJson(rawText: string): { decision: GrayZoneDecision; reason: string } | null {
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
  const decision = obj.decision;
  const reason = typeof obj.reason === 'string' ? obj.reason.trim() : '';
  if ((decision !== 'allow' && decision !== 'ask' && decision !== 'deny') || !reason) {
    return null;
  }
  return { decision, reason: reason.slice(0, 300) };
}

export interface ClassifyGrayZoneOptions {
  command: string;
  target?: GrayZoneTarget;
  astSummary?: string;
  subModel?: Model<Api>;
  subStreamFn?: StreamFn;
  timeoutMs?: number;
  signal?: AbortSignal;
  isBudgetExhausted?: () => boolean;
  now?: () => number;
}

/**
 * Invoke `subModel` with strict `<= 4000ms` AbortSignal timeout for an AST-`unknown` / Tier 2 command.
 * Security invariants:
 * - NEVER forwards commands containing potential secrets to an extra model provider.
 * - Monotonic: may ONLY confirm `ask` with explanation or escalate to `deny` (NEVER downgrades to `allow`).
 * - Timeout, network error, abort, or invalid JSON ALWAYS fails closed to `ask`.
 */
export async function classifyGrayZoneCommand(opts: ClassifyGrayZoneOptions): Promise<GrayZoneClassification> {
  const cmd = opts.command.trim();
  if (!cmd) {
    return { decision: 'ask', reason: '空命令默认交由人工确认', failed_closed: true };
  }
  if (containsPotentialSecret(cmd)) {
    return {
      decision: 'ask',
      reason: '命令疑似包含凭据或敏感路径，跳过额外模型分类并交由人工单次确认',
      failed_closed: true,
    };
  }
  if (opts.isBudgetExhausted?.()) {
    return {
      decision: 'ask',
      reason: '当前回合预算已耗尽，跳过灰区模型分类并交由人工单次确认',
      failed_closed: true,
    };
  }
  if (!opts.subModel || !opts.subStreamFn) {
    return {
      decision: 'ask',
      reason: '未配置可用的灰区分类模型，按 fail-closed 策略交由人工单次确认',
      failed_closed: true,
    };
  }

  const timeoutMs = Math.max(50, Math.min(MAX_GRAYZONE_TIMEOUT_MS, Math.floor(opts.timeoutMs ?? DEFAULT_GRAYZONE_TIMEOUT_MS)));
  const ac = new AbortController();
  let timedOut = false;
  const onParentAbort = () => ac.abort(opts.signal?.reason ?? 'aborted');
  if (opts.signal?.aborted) {
    return { decision: 'ask', reason: '分类请求已中止，退回人工单次确认', failed_closed: true };
  }
  opts.signal?.addEventListener('abort', onParentAbort, { once: true });
  const timer = setTimeout(() => {
    timedOut = true;
    ac.abort('grayzone_classifier_timeout');
  }, timeoutMs);
  timer.unref?.();

  try {
    const targetLabel =
      opts.target === 'remote_host'
        ? '远程宿主机 (mcp__kubea__host_exec)'
        : 'Sidecar 本地终端 (Bash)';
    const astLine = opts.astSummary?.trim() ? `\n静态 AST 摘要：${opts.astSummary.trim().slice(0, 600)}` : '';
    const context = normalizeContext({
      systemPrompt: GRAYZONE_SYSTEM_PROMPT,
      messages: [
        {
          role: 'user',
          content: `目标环境：${targetLabel}${astLine}\n请评估以下处于灰区或高风险的 Shell 命令：\n\`\`\`bash\n${cmd.slice(0, 4000)}\n\`\`\``,
          timestamp: (opts.now ?? Date.now)(),
        },
      ],
    });
    const maxTokens = resolveUtilityMaxTokens(opts.subModel, 200);
    const stream = await opts.subStreamFn(opts.subModel, context, { signal: ac.signal, maxTokens });
    const response = await stream.result();
    if (timedOut) {
      return {
        decision: 'ask',
        reason: `灰区安全分类超时 (${timeoutMs}ms)，按 fail-closed 策略交由人工单次确认`,
        model_used: opts.subModel.name,
        timed_out: true,
        failed_closed: true,
      };
    }
    if (response.stopReason !== 'stop') {
      return {
        decision: 'ask',
        reason: '灰区安全分类器未能正常完成，按 fail-closed 策略交由人工单次确认',
        model_used: opts.subModel.name,
        failed_closed: true,
      };
    }
    const text = Array.isArray(response.content)
      ? response.content
          .map((b: { type?: string; text?: string }) => (b?.type === 'text' && typeof b.text === 'string' ? b.text : ''))
          .join('')
      : '';
    const parsed = parseGrayZoneJson(text);
    if (!parsed) {
      return {
        decision: 'ask',
        reason: '灰区安全分类器输出非法 JSON，按 fail-closed 策略交由人工单次确认',
        model_used: opts.subModel.name,
        failed_closed: true,
      };
    }
    // Monotonic security invariant: may ONLY confirm `ask` or escalate to `deny` (never downgrade to auto-allow).
    if (parsed.decision === 'deny') {
      return {
        decision: 'deny',
        raw_decision: 'deny',
        reason: `灰区安全分类器拒绝执行：${parsed.reason}`,
        model_used: opts.subModel.name,
      };
    }
    if (parsed.decision === 'allow') {
      return {
        decision: 'ask',
        raw_decision: 'allow',
        reason: `${parsed.reason}（按策略灰区分类器仅可确认询问或升级拒绝，仍需人工单次确认）`,
        model_used: opts.subModel.name,
      };
    }
    return {
      decision: 'ask',
      raw_decision: 'ask',
      reason: parsed.reason,
      model_used: opts.subModel.name,
    };
  } catch {
    return {
      decision: 'ask',
      reason: timedOut
        ? `灰区安全分类超时 (${timeoutMs}ms)，按 fail-closed 策略交由人工单次确认`
        : '灰区安全分类器网络或执行异常，按 fail-closed 策略交由人工单次确认',
      model_used: opts.subModel.name,
      timed_out: timedOut,
      failed_closed: true,
    };
  } finally {
    clearTimeout(timer);
    opts.signal?.removeEventListener('abort', onParentAbort);
  }
}

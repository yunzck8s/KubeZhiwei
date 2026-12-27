import type { AgentMessage, StreamFn } from '@earendil-works/pi-agent-core';
import type { Api, Model } from '@earendil-works/pi-ai';
import type { KubeaPlugin, KubeaPluginFactory } from '../../extensions/api.ts';
import type { EvidenceReviewResult, EvidenceTargetKind, SessionCommandResult } from '../../harness/types.ts';
import { EVIDENCE_VERIFIER_MANIFEST } from './manifest.ts';
import {
  DEFAULT_VERIFIER_TIMEOUT_MS,
  MAX_VERIFIER_REVISIONS,
  classifyGatedTool,
  computeEvidenceContentSha256,
  extractCandidateTextForTool,
  extractLatestAssistantDraft,
  extractStructuredEvidenceFromMessages,
  parseVerifierJsonOutput,
  persistEvidenceReviewToGo,
  runDeterministicEvidenceChecks,
  runEvidenceVerifierPass,
  type RunEvidenceVerifierOptions,
  type StructuredEvidenceDigest,
} from './verifier.ts';

export interface EvidenceGateControllerOptions {
  enabled: boolean;
  mandatory: boolean;
  policyUnavailable?: boolean;
  requireRefs?: boolean;
  maxRevisions?: number;
  timeoutMs?: number;
  sessionId: string;
  turnId: string;
  ownerUserId?: string;
  subModel?: Model<Api>;
  subStreamFn?: StreamFn;
  mainModel?: Model<Api>;
  mainStreamFn?: StreamFn;
  getMessages: () => readonly AgentMessage[];
  bffUrl?: string;
  sidecarToken?: string;
  mcpScopeToken?: string;
  fetchFn?: typeof fetch;
  onReviewCompleted?: (review: EvidenceReviewResult) => void;
  now?: () => number;
}

export interface EvidenceGateCheckResult {
  allow: boolean;
  reason?: string;
  shouldRevise?: boolean;
  review?: EvidenceReviewResult;
}

/**
 * Per-turn evidence review gate controller enforcing:
 * - Content SHA-256 binding (editing content after review invalidates prior pass).
 * - At most 1 revision pass back to main agent before holding draft and blocking send (0 sends).
 * - Fail-closed blocking under mandatory review when verifier is unavailable or verdict is insufficient.
 */
export class EvidenceSubmissionGateController {
  private readonly opts: EvidenceGateControllerOptions;
  private readonly maxRevisions: number;
  private readonly passedByHash = new Map<string, EvidenceReviewResult>();
  private readonly revisionCount = new Map<EvidenceTargetKind, number>();
  private readonly blockedTargets = new Map<EvidenceTargetKind, { reason: string; review?: EvidenceReviewResult }>();

  constructor(opts: EvidenceGateControllerOptions) {
    this.opts = opts;
    this.maxRevisions = Math.max(0, Math.min(MAX_VERIFIER_REVISIONS, Math.floor(opts.maxRevisions ?? MAX_VERIFIER_REVISIONS)));
  }

  get isMandatory(): boolean {
    return this.opts.enabled && this.opts.mandatory;
  }

  recordPassedReview(review: EvidenceReviewResult): void {
    if (review.verdict !== 'pass') return;
    this.passedByHash.set(`${review.target_kind}:${review.content_sha256}`, review);
  }

  async verifyToolSubmission(
    toolName: string,
    input: Record<string, unknown>,
    signal?: AbortSignal,
  ): Promise<EvidenceGateCheckResult> {
    const targetKind = classifyGatedTool(toolName, input);
    if (!targetKind || !this.isMandatory) return { allow: true };
    return this.verifyCandidate(targetKind, extractCandidateTextForTool(toolName, input, this.opts.getMessages()), signal);
  }

  async verifyCandidate(targetKind: EvidenceTargetKind, candidateText: string, signal?: AbortSignal): Promise<EvidenceGateCheckResult> {
    if (!this.isMandatory) return { allow: true };
    if (this.opts.policyUnavailable) {
      return { allow: false, reason: '证据复核策略不可用，已阻止提交并保留草稿' };
    }
    const latched = this.blockedTargets.get(targetKind);
    if (latched) {
      return { allow: false, shouldRevise: false, review: latched.review, reason: latched.reason };
    }

    const messages = this.opts.getMessages();
    const contentHash = computeEvidenceContentSha256(candidateText);
    const cacheKey = `${targetKind}:${contentHash}`;
    const existing = this.passedByHash.get(cacheKey);
    if (existing && existing.verdict === 'pass') {
      return { allow: true, review: existing };
    }

    const evidence = extractStructuredEvidenceFromMessages(messages);
    const review = await runEvidenceVerifierPass({
      candidateText,
      targetKind,
      evidence,
      sessionId: this.opts.sessionId,
      turnId: this.opts.turnId,
      ownerUserId: this.opts.ownerUserId,
      subModel: this.opts.subModel,
      subStreamFn: this.opts.subStreamFn,
      mainModel: this.opts.mainModel,
      mainStreamFn: this.opts.mainStreamFn,
      mandatory: true,
      requireRefs: this.opts.requireRefs,
      timeoutMs: this.opts.timeoutMs ?? DEFAULT_VERIFIER_TIMEOUT_MS,
      signal,
      bffUrl: this.opts.bffUrl,
      sidecarToken: this.opts.sidecarToken,
      mcpScopeToken: this.opts.mcpScopeToken,
      fetchFn: this.opts.fetchFn,
      now: this.opts.now,
    });
    this.opts.onReviewCompleted?.(review);

    if (review.verdict === 'pass') {
      this.passedByHash.set(cacheKey, review);
      return { allow: true, review };
    }

    const findingsSummary = review.findings.join('；') || '证据不充分或存在未核验推断';
    const usedRevisions = this.revisionCount.get(targetKind) ?? 0;
    if (review.verdict === 'revise' && usedRevisions < this.maxRevisions) {
      this.revisionCount.set(targetKind, usedRevisions + 1);
      return {
        allow: false,
        shouldRevise: true,
        review,
        reason: `证据复核要求修正（仅允许 ${this.maxRevisions} 次修订，当前未外发）：${findingsSummary}`,
      };
    }

    const blockReason = `证据复核未通过（${review.verdict}），已保留草稿并阻断外发：${findingsSummary}`;
    this.blockedTargets.set(targetKind, { reason: blockReason, review });
    return {
      allow: false,
      shouldRevise: false,
      review,
      reason: blockReason,
    };
  }
}

export function formatEvidenceReviewCommandResult(review: EvidenceReviewResult): SessionCommandResult {
  const lines = [
    `证据复核结果 (${review.verdict.toUpperCase()} | 模型: ${review.model_used ?? 'deterministic'})`,
    `- 内容摘要 SHA-256: ${review.content_sha256.slice(0, 16)}...`,
    `- 关联证据引用 (${review.evidence_refs.length}): ${review.evidence_refs.join(', ') || '(无)'}`,
    ...(review.findings.length > 0
      ? ['- 复核发现:', ...review.findings.map((f) => `  * ${f}`)]
      : ['- 复核发现: 未发现证据口径或样本外推违规。']),
  ];
  const text = lines.join('\n');
  return {
    ok: true,
    status: 200,
    command: '/review',
    summary: text,
    text,
    data: {
      verdict: review.verdict,
      findings: [...review.findings],
      evidence_refs: [...review.evidence_refs],
      content_sha256: review.content_sha256,
      model_used: review.model_used ?? 'deterministic',
      ...(review.duration_ms !== undefined ? { duration_ms: review.duration_ms } : {}),
      ...(review.review_id ? { review_id: review.review_id } : {}),
    },
  };
}

export function createEvidenceVerifierPluginFactory(): KubeaPluginFactory {
  return {
    manifest: EVIDENCE_VERIFIER_MANIFEST,
    create(): KubeaPlugin {
      return {
        manifest: EVIDENCE_VERIFIER_MANIFEST,
        setup(api) {
          const mandatory = Boolean(api.config.mandatory_gate === true || api.config.mandatory === true);
          api.storage.setState('mandatory', mandatory);
          api.events.emitPluginEvent('evidence_verifier_ready', {
            mandatory,
            max_revisions: Math.min(MAX_VERIFIER_REVISIONS, Number(api.config.max_revisions ?? MAX_VERIFIER_REVISIONS)),
          });
        },
      };
    },
  };
}

export {
  EVIDENCE_VERIFIER_MANIFEST,
  DEFAULT_VERIFIER_TIMEOUT_MS,
  MAX_VERIFIER_REVISIONS,
  classifyGatedTool,
  computeEvidenceContentSha256,
  extractCandidateTextForTool,
  extractLatestAssistantDraft,
  extractStructuredEvidenceFromMessages,
  parseVerifierJsonOutput,
  persistEvidenceReviewToGo,
  runDeterministicEvidenceChecks,
  runEvidenceVerifierPass,
  type RunEvidenceVerifierOptions,
  type StructuredEvidenceDigest,
};

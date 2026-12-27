import { createHash } from 'node:crypto';

export type AuditCallRole = 'main' | 'subagent';

export interface AuditCallIdentity {
  sessionId: string;
  turnId: string;
  role: AuditCallRole;
  parentToolUseId: string | null;
  rawToolCallId: string;
  invocationSeq: number;
}

export function normalizeAuditParentId(parentToolUseId?: string | null): string | null {
  const trimmed = typeof parentToolUseId === 'string' ? parentToolUseId.trim() : '';
  return trimmed || null;
}

export function normalizeAuditRole(
  role: AuditCallRole | undefined,
  parentToolUseId: string | null,
): AuditCallRole {
  if (role === 'main' || role === 'subagent') return role;
  return parentToolUseId !== null ? 'subagent' : 'main';
}

export function normalizeInvocationSeq(invocationSeq?: number): number {
  if (typeof invocationSeq === 'number' && Number.isInteger(invocationSeq) && invocationSeq >= 1) {
    return invocationSeq;
  }
  return 1;
}

/**
 * Unambiguous canonical key for all permission/audit maps and sets.
 * Uses JSON tuple framing so '/', '|', '#', etc. in IDs can never collide.
 */
export function auditIdentityKey(identity: {
  role: AuditCallRole;
  parentToolUseId: string | null;
  rawToolCallId: string;
  invocationSeq: number;
}): string {
  return JSON.stringify([
    identity.role,
    identity.parentToolUseId,
    identity.rawToolCallId,
    identity.invocationSeq,
  ]);
}

export function auditCallBaseKey(
  role: AuditCallRole,
  parentToolUseId: string | null,
  rawToolCallId: string,
): string {
  return JSON.stringify([role, parentToolUseId, rawToolCallId]);
}

/**
 * Compute a bounded deterministic audit event identifier (52 chars <= VARCHAR(128))
 * from the canonical JSON tuple of `AuditCallIdentity`.
 */
export function computeAuditEventIdFromIdentity(identity: AuditCallIdentity): string {
  const raw = JSON.stringify([
    identity.sessionId,
    identity.turnId,
    identity.role,
    identity.parentToolUseId,
    identity.rawToolCallId,
    identity.invocationSeq,
  ]);
  const digest = createHash('sha256').update(raw, 'utf8').digest('hex').slice(0, 48);
  return `evt_${digest}`;
}

/**
 * Compute a bounded deterministic audit event identifier (52 chars <= VARCHAR(128)):
 * `'evt_' + sha256(JSON.stringify([sessionId, turnId, role, parentToolUseId, rawToolCallId, invocationSeq])).slice(0, 48)`.
 * Includes the authoritative `turnId`, `role`, `parentToolUseId`, raw unmodified `toolCallId`,
 * and `invocationSeq` so cross-turn reuse, separator characters, and re-executions never collide.
 */
export function computeAuditEventId(
  sessionId: string,
  turnId: string,
  parentToolUseId: string | null | undefined,
  toolCallId: string,
  opts?: { role?: AuditCallRole; invocationSeq?: number },
): string {
  const normalizedParent = normalizeAuditParentId(parentToolUseId);
  const role = normalizeAuditRole(opts?.role, normalizedParent);
  return computeAuditEventIdFromIdentity({
    sessionId,
    turnId,
    role,
    parentToolUseId: normalizedParent,
    rawToolCallId: toolCallId,
    invocationSeq: normalizeInvocationSeq(opts?.invocationSeq),
  });
}

const SECRET_KEYS_RE = /(?:password|secret|token|api[_-]?key|private[_-]?key|authorization|cookie)/i;
const INLINE_SECRET_RE = /\b(?:Bearer\s+[A-Za-z0-9._~+/=-]{8,}|sk-[A-Za-z0-9]{12,}|ghp_[A-Za-z0-9]{16,})/gi;

export function sanitizeAuditInput(input: unknown): Record<string, unknown> {
  const cleanVal = (val: unknown, depth: number): unknown => {
    if (depth > 5) return '[truncated]';
    if (typeof val === 'string') {
      return val.replace(INLINE_SECRET_RE, '[REDACTED]').slice(0, 2000);
    }
    if (Array.isArray(val)) return val.slice(0, 50).map((item) => cleanVal(item, depth + 1));
    if (val && typeof val === 'object') {
      const out: Record<string, unknown> = {};
      for (const [k, v] of Object.entries(val as Record<string, unknown>)) {
        out[k] = SECRET_KEYS_RE.test(k) ? '[REDACTED]' : cleanVal(v, depth + 1);
      }
      return out;
    }
    return val;
  };
  const cleaned = cleanVal(input ?? {}, 0);
  return cleaned && typeof cleaned === 'object' && !Array.isArray(cleaned)
    ? (cleaned as Record<string, unknown>)
    : {};
}

import { randomUUID } from 'node:crypto';
import { applyRuntimeOverrides, effectiveSettings } from './config.ts';
import {
  isPiSessionId,
  type ChatRequest,
  type ConfirmToolRequest,
  type SseEmitter,
  type SteerMode,
  type SteerResult,
  type TurnActionResult,
} from './harness/types.ts';

export type TurnKind = 'pi' | 'direct_shell';

export const SHELL_ONLY_SENTINEL = '_shell_only_';

export interface ActiveTurnEntry {
  readonly sessionId: string;
  readonly turnId: string;
  readonly kind: TurnKind;
  readonly controller: AbortController;
  phase: 'initializing' | 'running' | 'finishing';
  abort: (reason: string) => boolean;
  settleConfirm?: (body: ConfirmToolRequest) => boolean;
  steer?: (message: string, mode: SteerMode, turnId?: string) => SteerResult;
  lastActive: number;
}

export interface TurnManagerOptions {
  runPiTurn: (req: ChatRequest, emit: SseEmitter, signal: AbortSignal) => Promise<void>;
  runDirectShellTurn: (req: ChatRequest, emit: SseEmitter, signal: AbortSignal) => Promise<void>;
  abortPiSession?: (sessionId: string, reason: string, turnId?: string) => boolean;
  settlePiConfirm?: (sessionId: string, body: ConfirmToolRequest) => boolean;
  steerPiSession?: (sessionId: string, message: string, mode: SteerMode, turnId?: string) => SteerResult;
  getSettings?: () => { maxConcurrentSessions: number; piDisabled: boolean };
  now?: () => number;
}

/**
 * Determine whether a persisted sdk_session_id must be rejected as read-only or invalid before
 * reserving concurrency, dispatching DirectShell (`!`), or emitting `init`.
 */
export function checkReadonlySdkSessionId(
  rawId?: string | null,
): { refused: false } | { refused: true; code: 'legacy_session_readonly' | 'invalid_session_id'; message: string } {
  const sid = rawId?.trim() ?? '';
  if (!sid) return { refused: false };
  if (sid === SHELL_ONLY_SENTINEL) {
    return {
      refused: true,
      code: 'invalid_session_id',
      message: '禁止将内部只读占位符作为会话绑定提交',
    };
  }
  if (isPiSessionId(sid)) return { refused: false };
  return {
    refused: true,
    code: 'legacy_session_readonly',
    message: '该历史会话基于旧版引擎，现仅支持只读浏览；请新建对话或 Fork 后继续',
  };
}

/**
 * Resolve the authoritative turn_id from `req.turn_id` with fallback to `req.execution_scope?.turn_id`.
 * Rejects the request when both are present and differ. Never invents a random turn_id when a caller
 * provides one (only generates a fallback ID when both fields are absent).
 */
export function resolveAuthoritativeTurnId(
  req: Pick<ChatRequest, 'turn_id' | 'execution_scope'>,
): { ok: true; turnId: string; provided: boolean } | { ok: false; code: 'turn_mismatch'; message: string } {
  const topTurnId = typeof req.turn_id === 'string' ? req.turn_id.trim() : '';
  const scopeTurnId = typeof req.execution_scope?.turn_id === 'string' ? req.execution_scope.turn_id.trim() : '';
  if (topTurnId && scopeTurnId && topTurnId !== scopeTurnId) {
    return {
      ok: false,
      code: 'turn_mismatch',
      message: '请求 turn_id 与 execution_scope.turn_id 冲突',
    };
  }
  const authoritative = topTurnId || scopeTurnId;
  if (authoritative) {
    return { ok: true, turnId: authoritative, provided: true };
  }
  return { ok: true, turnId: `turn-${randomUUID().slice(0, 12)}`, provided: false };
}

export interface TurnManager {
  runTurn(req: ChatRequest, emit: SseEmitter, outerSignal: AbortSignal): Promise<void>;
  abortSession(sessionId: string, reason: string, turnId?: string): boolean;
  abortSessionDetailed(sessionId: string, reason: string, turnId?: string): TurnActionResult;
  settleConfirm(sessionId: string, body: ConfirmToolRequest): boolean;
  settleConfirmDetailed(sessionId: string, body: ConfirmToolRequest): TurnActionResult;
  steerSession(sessionId: string, message: string, mode: SteerMode, turnId?: string): SteerResult;
  activeSessionCount(): number;
  getActiveTurn(sessionId: string): Readonly<ActiveTurnEntry> | undefined;
}

/**
 * Shared process-level turn coordinator across Pi and DirectShell.
 * - Applies runtime settings overrides per turn.
 * - Enforces ONE atomic shared concurrency cap synchronously before the first `await`.
 * - Handles cross-path takeover (`Pi <-> Shell`, `Pi -> Pi`) and turn_id-checked
 *   abort/confirm/cleanup so stale stops or delayed cleanups never disrupt a newer turn.
 * - Returns 404 when no turn is active, 409 `steer_unavailable` when active but not steerable
 *   (initializing/finishing/direct_shell).
 */
export function createTurnManager(opts: TurnManagerOptions): TurnManager {
  const activeTurns = new Map<string, ActiveTurnEntry>();
  const now = opts.now ?? Date.now;
  const readSettings =
    opts.getSettings ??
    (() => {
      const s = effectiveSettings();
      return { maxConcurrentSessions: s.maxConcurrentSessions, piDisabled: s.piDisabled };
    });

  return {
    activeSessionCount(): number {
      return activeTurns.size;
    },

    getActiveTurn(sessionId: string): Readonly<ActiveTurnEntry> | undefined {
      return activeTurns.get(sessionId);
    },

    async runTurn(req: ChatRequest, emit: SseEmitter, outerSignal: AbortSignal): Promise<void> {
      // 1. Readonly / invalid sdk_session_id & authoritative turn_id guard BEFORE applying overrides, `!`, slot reservation, or `init`.
      const readonlyCheck = checkReadonlySdkSessionId(req.sdk_session_id);
      if (readonlyCheck.refused) {
        emit({
          event: 'error',
          data: { code: readonlyCheck.code, message: readonlyCheck.message },
        });
        return;
      }

      const turnIdCheck = resolveAuthoritativeTurnId(req);
      if (!turnIdCheck.ok) {
        emit({
          event: 'error',
          data: { code: turnIdCheck.code, message: turnIdCheck.message },
        });
        return;
      }

      applyRuntimeOverrides(req.settings);

      const settings = readSettings();
      const kind: TurnKind = req.message.trimStart().startsWith('!') ? 'direct_shell' : 'pi';

      // Honor pi_disabled fail-closed even for `!` on bound `pi:` sessions.
      if (settings.piDisabled && (kind === 'pi' || isPiSessionId(req.sdk_session_id))) {
        emit({
          event: 'error',
          data: {
            code: 'pi_disabled',
            message: 'Pi 引擎已紧急熔断禁用；存量 pi: 会话保持只读，请明确解除熔断后再发送',
          },
        });
        return;
      }

      const sessionId = req.session_id?.trim() || `anon-${kind}-${randomUUID().slice(0, 8)}`;
      const turnId = turnIdCheck.turnId;

      // 2. Atomic shared concurrency reservation BEFORE the first await.
      const existing = activeTurns.get(sessionId);
      if (!existing && activeTurns.size >= settings.maxConcurrentSessions) {
        emit({
          event: 'error',
          data: {
            code: 'too_many_sessions',
            message: `并发会话数已达上限 ${settings.maxConcurrentSessions}，请稍后重试`,
          },
        });
        return;
      }

      if (outerSignal.aborted) {
        emit({
          event: 'error',
          data: { code: 'aborted', message: 'Operation aborted' },
        });
        return;
      }

      // 3. Cross-path takeover: abort old turn before replacing slot.
      if (existing) {
        existing.abort('replaced_by_new_turn');
      }

      const controller = new AbortController();
      const onOuterAbort = () => {
        controller.abort(outerSignal.reason ?? 'outer_abort');
      };
      outerSignal.addEventListener('abort', onOuterAbort, { once: true });

      const entry: ActiveTurnEntry = {
        sessionId,
        turnId,
        kind,
        controller,
        phase: 'initializing',
        lastActive: now(),
        abort: (reason: string) => {
          controller.abort(reason);
          if (kind === 'pi') return opts.abortPiSession?.(sessionId, reason, turnId) ?? true;
          return true;
        },
        settleConfirm:
          kind === 'pi'
            ? (body) => opts.settlePiConfirm?.(sessionId, { ...body, turn_id: turnId }) ?? false
            : undefined,
        steer:
          kind === 'pi'
            ? (message, mode, reqTurnId) => {
                const normalizedReqTurnId = typeof reqTurnId === 'string' ? reqTurnId.trim() : '';
                if (!normalizedReqTurnId) {
                  return { ok: false, status: 400, error: 'turn_id_required' };
                }
                if (entry.turnId !== normalizedReqTurnId) {
                  return { ok: false, status: 409, error: 'turn_mismatch' };
                }
                if (entry.phase !== 'running' || controller.signal.aborted) {
                  return { ok: false, status: 409, error: 'steer_unavailable' };
                }
                return (
                  opts.steerPiSession?.(sessionId, message, mode, normalizedReqTurnId) ?? {
                    ok: false,
                    status: 409,
                    error: 'steer_unavailable',
                  }
                );
              }
            : undefined,
      };

      activeTurns.set(sessionId, entry);
      const effectiveReq: ChatRequest = { ...req, session_id: sessionId, turn_id: turnId };
      try {
        entry.phase = 'running';
        if (kind === 'direct_shell') {
          await opts.runDirectShellTurn(effectiveReq, emit, controller.signal);
        } else {
          await opts.runPiTurn(effectiveReq, emit, controller.signal);
        }
      } finally {
        entry.phase = 'finishing';
        outerSignal.removeEventListener('abort', onOuterAbort);
        // Identity-checked cleanup: a delayed old turn must never evict a newer turn on the same sessionId.
        if (activeTurns.get(sessionId) === entry) {
          activeTurns.delete(sessionId);
        }
      }
    },

    abortSessionDetailed(sessionId: string, reason: string, turnId?: string): TurnActionResult {
      const normalizedTurnId = typeof turnId === 'string' ? turnId.trim() : '';
      if (!normalizedTurnId) {
        return { ok: false, status: 400, error: 'turn_id_required' };
      }
      const entry = activeTurns.get(sessionId);
      if (!entry) {
        return { ok: false, status: 404, error: 'not_found' };
      }
      if (entry.turnId !== normalizedTurnId) {
        return { ok: false, status: 409, error: 'turn_mismatch' };
      }
      const ok = entry.abort(reason);
      return ok ? { ok: true, status: 200 } : { ok: false, status: 404, error: 'not_found' };
    },

    abortSession(sessionId: string, reason: string, turnId?: string): boolean {
      return this.abortSessionDetailed(sessionId, reason, turnId).ok;
    },

    settleConfirmDetailed(sessionId: string, body: ConfirmToolRequest): TurnActionResult {
      const normalizedTurnId = typeof body.turn_id === 'string' ? body.turn_id.trim() : '';
      if (!normalizedTurnId) {
        return { ok: false, status: 400, error: 'turn_id_required' };
      }
      const entry = activeTurns.get(sessionId);
      if (!entry) {
        return { ok: false, status: 404, error: '无对应的挂起确认（可能已超时或会话已结束）' };
      }
      if (entry.turnId !== normalizedTurnId) {
        return { ok: false, status: 409, error: 'turn_mismatch' };
      }
      entry.lastActive = now();
      const ok = entry.settleConfirm ? entry.settleConfirm({ ...body, turn_id: normalizedTurnId }) : false;
      return ok
        ? { ok: true, status: 200 }
        : { ok: false, status: 404, error: '无对应的挂起确认（可能已超时或会话已结束）' };
    },

    settleConfirm(sessionId: string, body: ConfirmToolRequest): boolean {
      return this.settleConfirmDetailed(sessionId, body).ok;
    },

    steerSession(sessionId: string, message: string, mode: SteerMode, turnId?: string): SteerResult {
      const normalizedTurnId = typeof turnId === 'string' ? turnId.trim() : '';
      if (!normalizedTurnId) {
        return { ok: false, status: 400, error: 'turn_id_required' };
      }
      const entry = activeTurns.get(sessionId);
      if (!entry) {
        return { ok: false, status: 404, error: '无对应的活跃会话' };
      }
      if (entry.turnId !== normalizedTurnId) {
        return { ok: false, status: 409, error: 'turn_mismatch' };
      }
      if (entry.phase !== 'running' || entry.controller.signal.aborted) {
        return {
          ok: false,
          status: 409,
          error: 'steer_unavailable',
        };
      }
      entry.lastActive = now();
      return entry.steer
        ? entry.steer(message, mode, normalizedTurnId)
        : { ok: false, status: 409, error: 'steer_unavailable' };
    },
  };
}

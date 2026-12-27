import type { ExecutionScope } from '../chatScope.ts';
import type { RuntimeSettings } from '../config.ts';
import type { SubagentConfig } from '../subagents.ts';
import type { UsageFields } from '../usage.ts';

export type HarnessId = 'pi';
export type ApiProtocol =
  | 'anthropic-messages'
  | 'openai-completions'
  | 'openai-responses'
  | 'google-generative-ai';
export type SteerMode = 'steer' | 'follow_up';
export type PermissionMode =
  | 'default'
  | 'acceptEdits'
  | 'bypassPermissions'
  | 'plan'
  | 'dontAsk'
  | 'auto';
export type ConfirmDecision = 'allow' | 'allow_always' | 'deny' | 'timeout';
export type AuditDecision = ConfirmDecision | 'cancelled';

export interface Credentials {
  base_url?: string;
  auth_style?: 'api_key' | 'auth_token';
  api_key?: string;
  model: string;
  context_window?: number;
  is_native_anthropic?: boolean;
  api_protocol?: ApiProtocol;
}

export interface PluginSnapshotEntry {
  enabled?: boolean;
  config?: Record<string, unknown>;
  revision?: number;
}

export type PluginSnapshot = Record<string, PluginSnapshotEntry>;

export interface SessionCommandRequest {
  command: string;
  model_info?: Pick<Credentials, 'model' | 'api_protocol' | 'context_window'>;
  args?: string;
  request_id?: string;
  user_id?: string;
  sdk_session_id?: string;
  workspace_id?: string;
  active_leaf_entry_id?: string;
  branched?: boolean;
  execution_scope?: ExecutionScope;
  plugin_snapshot?: PluginSnapshot;
  credentials?: Credentials;
  llm_router_url?: string;
  llm_router_token?: string;
  subagent_config?: SubagentConfig;
  settings?: RuntimeSettings;
  traceparent?: string;
}

export interface SessionCommandResult {
  ok: boolean;
  status: number;
  command?: string;
  summary?: string;
  text?: string;
  data?: Record<string, unknown>;
  error?: string;
}

export interface ChatRequest {
  session_id?: string;
  turn_id?: string;
  user_id?: string;
  sdk_session_id?: string;
  workspace_id?: string;
  message: string;
  credentials?: Credentials;
  llm_router_url?: string;
  llm_router_token?: string;
  subagent_config?: SubagentConfig;
  effort?: 'low' | 'medium' | 'high' | 'max';
  context?: { cluster?: string; namespace?: string; alert?: unknown };
  attachments?: { path: string; size?: number; mime?: string }[];
  system_prompt_extra?: string;
  skills?: string[] | null;
  permission_mode?: PermissionMode;
  settings?: RuntimeSettings;
  remediation_run_token?: string;
  schedule_notify_token?: string;
  max_turns?: number;
  execution_scope?: ExecutionScope & { turn_id?: string };
  mcp_scope_token?: string;
  plugin_snapshot?: PluginSnapshot;
  traceparent?: string;
  active_leaf_entry_id?: string;
  branched?: boolean;
  lease_generation?: number;
}

export type SseEvent = { event: string; data: unknown };
export type SseEmitter = (e: SseEvent) => void;

export interface ConfirmToolRequest {
  tool_use_id: string;
  turn_id?: string;
  decision: Exclude<ConfirmDecision, 'timeout'>;
  reason?: string;
  answers?: Record<string, string>;
}

export interface TurnActionResult {
  ok: boolean;
  status: 200 | 400 | 404 | 409;
  error?: string;
}

export interface SteerRequest {
  message: string;
  mode: SteerMode;
  turn_id?: string;
  target_task_id?: string;
}

export interface SteerResult {
  ok: boolean;
  status: number;
  error?: string;
  target_task_id?: string;
}

export type SubagentTaskStatus = 'queued' | 'running' | 'completed' | 'failed' | 'cancelled';

export interface SubagentTaskUsageSummary {
  total_tokens: number;
  tool_uses: number;
  duration_ms: number;
  input_tokens?: number;
  output_tokens?: number;
}

export interface SubagentTaskRecord {
  task_id: string;
  session_id: string;
  turn_id: string;
  parent_task_id?: string;
  owner_user_id?: string;
  subagent_type: string;
  depends_on?: string[];
  status: SubagentTaskStatus;
  evidence_refs?: string[];
  usage?: SubagentTaskUsageSummary;
  artifact_key?: string;
  error_msg?: string;
}

export type EvidenceVerdict = 'pass' | 'revise' | 'insufficient';
export type EvidenceTargetKind = 'wecom_notification' | 'exit_plan' | 'report' | 'remediation' | 'manual_review' | 'unattended_report';

export interface EvidenceReviewResult {
  review_id?: string;
  session_id?: string;
  turn_id?: string;
  target_kind: EvidenceTargetKind;
  verdict: EvidenceVerdict;
  findings: string[];
  evidence_refs: string[];
  content_sha256: string;
  model_used?: string;
  duration_ms?: number;
  revision?: number;
}

export type GrayZoneDecision = 'allow' | 'ask' | 'deny';

export interface GrayZoneClassification {
  decision: GrayZoneDecision;
  raw_decision?: GrayZoneDecision;
  reason: string;
  model_used?: string;
  timed_out?: boolean;
  failed_closed?: boolean;
}

export interface ReadSessionMessagesOptions {
  workspaceCwd: string;
  workspaceId?: string;
  workspaceBase?: string;
  userId?: string;
  claudeConfigDir: string;
  baseClaudeConfigDir?: string;
  allowLegacyRoot?: boolean;
  activeLeafEntryId?: string;
  branched?: boolean;
}

export type TurnTerminalStatus = 'completed' | 'interrupted' | 'error';

export interface TurnTerminalPayload {
  turn_id: string;
  status: TurnTerminalStatus;
  final_entry_id: string;
  rejected_images?: { api: string; model: string; hashes: string[] };
  lease_generation?: number;
  reason?: string;
}

export interface ReplayEventRecord {
  seq: number;
  turn_id: string;
  event: string;
  data: unknown;
  timestamp: number;
}

export interface ReplayResponse {
  active?: boolean;
  pending_confirm_ids?: string[];
  session_id: string;
  turn_id: string;
  events: ReplayEventRecord[];
  truncated: boolean;
  oldest_seq: number;
  latest_seq: number;
}

export type CheckpointChangeKind = 'created' | 'modified' | 'deleted';

export interface CheckpointFileChange {
  path: string;
  kind: CheckpointChangeKind;
  before_sha256?: string;
  after_sha256?: string;
  before_size?: number;
  after_size?: number;
}

export type CheckpointSkipReason =
  | 'node_modules'
  | 'kubea_internal'
  | 'symlink'
  | 'too_large'
  | 'scan_limit'
  | 'unreadable'
  | 'confined_error';

export interface CheckpointSkippedItem {
  path: string;
  reason: CheckpointSkipReason;
  size?: number;
}

export interface WorkspaceCheckpointRecord {
  checkpoint_id: string;
  session_id: string;
  owner_user_id?: string;
  entry_id?: string;
  turn_id?: string;
  source_tool: string;
  partial: boolean;
  manifest: CheckpointFileChange[];
  skipped: CheckpointSkippedItem[];
  total_bytes: number;
  created_at: string;
}

export interface CheckpointDiffEntry {
  path: string;
  kind: CheckpointChangeKind;
  action?: CheckpointChangeKind;
  diff: string;
  current_sha256?: string | null;
  target_sha256?: string | null;
  truncated?: boolean;
  redacted?: boolean;
  sensitive_redacted?: boolean;
}

export interface CheckpointDiffResult {
  checkpoint_id: string;
  session_id: string;
  partial: boolean;
  skipped: CheckpointSkippedItem[];
  diffs: CheckpointDiffEntry[];
  files?: CheckpointDiffEntry[];
  expected_hashes: Record<string, string | null>;
  redacted: boolean;
  external_ops_not_rolled_back: true;
}

export interface CheckpointRestoreConflict {
  path: string;
  expected_sha256: string | null;
  actual_sha256: string | null;
  reason: string;
}

export interface CheckpointRestoreResult {
  ok: boolean;
  status: number;
  checkpoint_id: string;
  restored: string[];
  restored_paths?: string[];
  deleted: string[];
  conflicts: CheckpointRestoreConflict[];
  protection_checkpoint_id?: string;
  external_ops_not_rolled_back: true;
  error?: string;
}

export interface DrainAndFlushResult {
  drained: boolean;
  flushed: number;
  failed: number;
  timedOut: boolean;
}

export interface HistoryToolCall {
  id?: string;
  name?: string;
  input?: unknown;
  parent_id: string | null;
}

export interface HistoryToolResult {
  tool_use_id?: string;
  is_error: boolean;
  preview: string;
  truncated: boolean;
  full_len: number;
}

export interface HistoryMessage {
  turn_id?: string;
  role: string;
  stop_reason?: 'stop' | 'error' | 'aborted' | 'length' | 'toolUse';
  text: string;
  thinking?: string;
  usage?: UsageFields;
  tools: HistoryToolCall[];
  results: HistoryToolResult[];
  _injectedShellIds?: string[];
}

export type SessionReadStatus = 'ok' | 'not_found' | 'forbidden' | 'corrupt' | 'truncated' | 'error';

export interface SessionMessagesReadResult {
  messages: HistoryMessage[];
  status: SessionReadStatus;
  error?: string;
  truncated?: boolean;
  corruptLines?: number;
  recoveredTrailingLine?: boolean;
}

export interface AgentHarnessEngine {
  readonly id: HarnessId;
  runTurn(req: ChatRequest, emit: SseEmitter, signal: AbortSignal): Promise<void>;
  abortSession(sessionId: string, reason: string, turnId?: string): boolean;
  settleConfirm(sessionId: string, body: ConfirmToolRequest): boolean;
  steerSession(
    sessionId: string,
    message: string,
    mode: SteerMode,
    turnId?: string,
    targetTaskId?: string,
  ): SteerResult;
  executeCommand?(sessionId: string, req: SessionCommandRequest, signal?: AbortSignal): Promise<SessionCommandResult>;
  readSessionMessages(sessionId: string, opts: ReadSessionMessagesOptions): Promise<HistoryMessage[]>;
  readSessionMessagesDetailed(sessionId: string, opts: ReadSessionMessagesOptions): Promise<SessionMessagesReadResult>;
  getReplayEvents?(sessionId: string, turnId: string, afterSeq?: number, leaseGeneration?: number): ReplayResponse | null;
  drainAndFlush?(timeoutMs?: number): Promise<DrainAndFlushResult>;
  hasActiveTurn?(sessionId: string): boolean;
  activeSessionCount(): number;
}

export const PI_SESSION_PREFIX = 'pi:';

export function isPiSessionId(sessionId?: string | null): boolean {
  return typeof sessionId === 'string' && sessionId.startsWith(PI_SESSION_PREFIX) && sessionId.length > PI_SESSION_PREFIX.length;
}

export function stripPiPrefix(sessionId: string): string {
  return sessionId.startsWith(PI_SESSION_PREFIX) ? sessionId.slice(PI_SESSION_PREFIX.length) : sessionId;
}

export type { ExecutionScope };

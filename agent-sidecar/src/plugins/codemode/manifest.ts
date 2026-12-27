import type { AgentTool } from '@earendil-works/pi-agent-core';
import type { PluginManifest } from '../../extensions/api.ts';
import {
  K8S_MCP_READONLY_TOOLS,
  KUBEA_MCP_READONLY_TOOLS,
  isKubeaK8sWriteTool,
  isMemoryTool,
  isKubeaNotifyTool,
} from '../../remediationPermissions.ts';
import { SUBAGENT_HARD_BANNED_TOOL_SET } from '../../subagents.ts';

export const CODEMODE_PLUGIN_ID = 'codemode';
export const CODEMODE_TOOL_NAME = 'run_analysis_script';

export const DEFAULT_CODEMODE_MAX_CALLS = 20;
export const DEFAULT_CODEMODE_TIMEOUT_MS = 30_000;
export const DEFAULT_CODEMODE_MEMORY_LIMIT_MIB = 64;
export const DEFAULT_CODEMODE_MAX_RETURN_BYTES = 16_384;
export const DEFAULT_CODEMODE_MAX_CONCURRENT_CALLBACKS = 4;
export const DEFAULT_CODEMODE_MAX_PER_USER = 2;
export const DEFAULT_CODEMODE_MAX_PER_POD = 4;

const SECRET_TOOL_NAME_RE = /secret/i;
/** Host-targeting tools excluded from Code Mode (G9: prevent batch host file reads / host probing from QuickJS). */
const CODEMODE_EXCLUDED_HOST_TOOLS: ReadonlySet<string> = new Set([
  'mcp__kubea__host_file_read',
  'mcp__kubea__probe_host',
]);

export const CODEMODE_MANIFEST: PluginManifest = {
  id: CODEMODE_PLUGIN_ID,
  version: '1.0.0',
  apiVersion: 1,
  description:
    'Read-only QuickJS/WASI analysis sandbox (@earendil-works/pi-codemode@1.10.0) for batch log/metric/event correlation with strict call, timeout, memory, return-size, and concurrency bounds.',
  capabilities: ['tools.register', 'events.emit', 'budget.read'],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      max_calls: {
        type: 'number',
        default: DEFAULT_CODEMODE_MAX_CALLS,
        description: 'Hard ceiling on host tool callbacks per script (<= 20)',
      },
      max_tool_calls: {
        type: 'number',
        default: DEFAULT_CODEMODE_MAX_CALLS,
        description: 'Go allowlisted alias for max_calls (<= 20)',
      },
      max_code_bytes: {
        type: 'number',
        default: 65_536,
        description: 'Go allowlisted maximum UTF-8 script size in bytes (<= 65536)',
      },
      timeout_ms: {
        type: 'number',
        default: DEFAULT_CODEMODE_TIMEOUT_MS,
        description: 'Hard execution timeout in milliseconds (<= 30000)',
      },
      memory_limit_mib: {
        type: 'number',
        default: DEFAULT_CODEMODE_MEMORY_LIMIT_MIB,
        description: 'QuickJS/WASI VM heap allocation cap in MiB (<= 64; strict OS RSS requires container/process cgroup)',
      },
      max_return_bytes: {
        type: 'number',
        default: DEFAULT_CODEMODE_MAX_RETURN_BYTES,
        description: 'Maximum UTF-8 bytes returned to the model (<= 16384)',
      },
      max_concurrent_callbacks: {
        type: 'number',
        default: DEFAULT_CODEMODE_MAX_CONCURRENT_CALLBACKS,
        description: 'Maximum simultaneous in-flight host MCP callbacks per script',
      },
      max_per_user_concurrent: {
        type: 'number',
        default: DEFAULT_CODEMODE_MAX_PER_USER,
        description: 'Shared per-user active sandbox concurrency cap',
      },
      max_pod_concurrent: {
        type: 'number',
        default: DEFAULT_CODEMODE_MAX_PER_POD,
        description: 'Shared per-pod active sandbox concurrency cap',
      },
    },
    additionalProperties: false,
  },
  enabledByDefault: false,
};

/**
 * Strict physical tool allowlist for Code Mode sandbox injection.
 * Only read-only, non-secret, scope-authorized MCP tools (+ managed archive recall) may ever enter the VM.
 */
export function isCodemodeAllowedReadonlyTool(toolName: string): boolean {
  if (!toolName || typeof toolName !== 'string') return false;
  if (toolName === CODEMODE_TOOL_NAME || toolName === 'web_fetch_readonly') return false;
  if (CODEMODE_EXCLUDED_HOST_TOOLS.has(toolName)) return false;
  if (SUBAGENT_HARD_BANNED_TOOL_SET.has(toolName)) return false;
  if (SECRET_TOOL_NAME_RE.test(toolName)) return false;
  // A script result has no per-field provenance for later revocation. Keep memory in direct, scoped MCP calls.
  if (isKubeaK8sWriteTool(toolName) || isMemoryTool(toolName) || isKubeaNotifyTool(toolName)) {
    return false;
  }
  if (toolName.startsWith('mcp__kubea__remediate_')) return false;
  return (
    KUBEA_MCP_READONLY_TOOLS.has(toolName) ||
    K8S_MCP_READONLY_TOOLS.has(toolName) ||
    toolName === 'recall_archived_output'
  );
}

export function filterCodemodeAllowedTools(authorizedTools: readonly AgentTool<any>[]): AgentTool<any>[] {
  return authorizedTools.filter((t) => isCodemodeAllowedReadonlyTool(t.name));
}

export interface CodemodeConcurrencyOptions {
  maxPerUser?: number;
  maxPerPod?: number;
}

/**
 * Shared process-level admission semaphore enforcing per-user and per-pod Code Mode worker caps.
 * Permits are released only when the QuickJS/WASI Worker thread actually exits (or on launch failure).
 */
export class CodemodeConcurrencyLimiter {
  private readonly maxPerUser: number;
  private readonly maxPerPod: number;
  private activePod = 0;
  private readonly activeByUser = new Map<string, number>();

  constructor(opts: CodemodeConcurrencyOptions = {}) {
    this.maxPerUser = Math.max(1, Math.floor(opts.maxPerUser ?? DEFAULT_CODEMODE_MAX_PER_USER));
    this.maxPerPod = Math.max(1, Math.floor(opts.maxPerPod ?? DEFAULT_CODEMODE_MAX_PER_POD));
  }

  tryAcquire(userKey: string): () => void {
    const key = userKey.trim() || '__anonymous__';
    const userCount = this.activeByUser.get(key) ?? 0;
    if (this.activePod >= this.maxPerPod) {
      throw new Error(`Code Mode Pod 并发已达上限 (${this.maxPerPod})，请稍后重试`);
    }
    if (userCount >= this.maxPerUser) {
      throw new Error(`当前用户 Code Mode 并发已达上限 (${this.maxPerUser})，请等待前一个脚本结束`);
    }
    this.activePod += 1;
    this.activeByUser.set(key, userCount + 1);
    let released = false;
    return () => {
      if (released) return;
      released = true;
      this.activePod = Math.max(0, this.activePod - 1);
      const cur = (this.activeByUser.get(key) ?? 1) - 1;
      if (cur <= 0) this.activeByUser.delete(key);
      else this.activeByUser.set(key, cur);
    };
  }

  getStats(): { activePod: number; activeUsers: number } {
    return { activePod: this.activePod, activeUsers: this.activeByUser.size };
  }
}

export const defaultCodemodeLimiter = new CodemodeConcurrencyLimiter();

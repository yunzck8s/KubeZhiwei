import type { AgentTool, AgentToolResult } from '@earendil-works/pi-agent-core';
import { unsafe } from '@earendil-works/pi-schema';
import type { KubeaPlugin, KubeaPluginFactory } from '../../extensions/api.ts';
import { clampUtf8Bytes } from '../../extensions/storage.ts';
import {
  DEFAULT_WEB_ACCESS_MAX_BYTES,
  DEFAULT_WEB_ACCESS_TIMEOUT_MS,
  WEB_ACCESS_MANIFEST,
  WEB_ACCESS_PLUGIN_ID,
  WEB_ACCESS_TOOL_NAME,
} from './manifest.ts';

export interface WebAccessPluginDeps {
  bffUrl?: string;
  sidecarToken?: string;
  mcpScopeToken?: string;
  fetchFn?: typeof fetch;
}

export interface WebAccessGatewayResponse {
  url: string;
  status: number;
  contentType?: string;
  body: string;
  truncated?: boolean;
}

function validateReadonlyHttpUrl(rawUrl: string): { ok: true; url: URL } | { ok: false; error: string } {
  const trimmed = rawUrl.trim();
  if (!trimmed) return { ok: false, error: 'url is required' };
  let parsed: URL;
  try {
    parsed = new URL(trimmed);
  } catch {
    return { ok: false, error: `invalid URL: ${trimmed.slice(0, 120)}` };
  }
  if (parsed.protocol !== 'https:' && parsed.protocol !== 'http:') {
    return { ok: false, error: `unsupported URL scheme "${parsed.protocol}"; only http/https allowed` };
  }
  if (parsed.username || parsed.password) {
    return { ok: false, error: 'URLs with embedded credentials are forbidden' };
  }
  return { ok: true, url: parsed };
}

/**
 * Call Go internal web-access gateway (`POST /api/agent/internal/web-access/fetch`).
 * Sidecar NEVER performs direct outbound HTTP requests to arbitrary external URLs and NEVER forwards
 * private conversation context, user secrets, or KubeZhiwei scope headers into outbound requests.
 */
export async function fetchViaGoWebAccessGateway(opts: {
  bffUrl: string;
  sidecarToken: string;
  mcpScopeToken?: string;
  url: string;
  query?: string;
  timeoutMs?: number;
  maxBytes?: number;
  signal?: AbortSignal;
  fetchFn?: typeof fetch;
}): Promise<{ ok: true; data: WebAccessGatewayResponse } | { ok: false; status: number; error: string }> {
  const base = opts.bffUrl.trim().replace(/\/+$/, '');
  if (!base) {
    return { ok: false, status: 503, error: 'web-access gateway unavailable in offline/standalone mode' };
  }
  const urlCheck = validateReadonlyHttpUrl(opts.url);
  if (!urlCheck.ok) {
    return { ok: false, status: 400, error: urlCheck.error };
  }

  const timeoutMs = Math.max(500, Math.min(30_000, Math.floor(opts.timeoutMs ?? DEFAULT_WEB_ACCESS_TIMEOUT_MS)));
  const maxBytes = Math.max(1024, Math.min(DEFAULT_WEB_ACCESS_MAX_BYTES, Math.floor(opts.maxBytes ?? DEFAULT_WEB_ACCESS_MAX_BYTES)));

  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort('web_access_timeout'), timeoutMs);
  timer.unref?.();
  const onOuterAbort = () => ctrl.abort(opts.signal?.reason ?? 'aborted');
  opts.signal?.addEventListener('abort', onOuterAbort, { once: true });
  if (opts.signal?.aborted) onOuterAbort();

  try {
    const endpoint = `${base}/api/agent/internal/web-access/fetch`;
    const headers: Record<string, string> = { 'content-type': 'application/json' };
    if (opts.sidecarToken.trim()) {
      headers.authorization = `Bearer ${opts.sidecarToken.trim()}`;
    }
    const scopeTok = opts.mcpScopeToken?.trim() ?? '';
    if (scopeTok) {
      headers['X-Kubea-MCP-Scope'] = scopeTok;
    }
    const res = await (opts.fetchFn ?? globalThis.fetch)(endpoint, {
      method: 'POST',
      headers,
      body: JSON.stringify({
        url: urlCheck.url.toString(),
        ...(opts.query?.trim() ? { query: opts.query.trim().slice(0, 512) } : {}),
        timeout_ms: timeoutMs,
        max_bytes: maxBytes,
      }),
      signal: ctrl.signal,
    });

    const raw = await res.text();
    let parsed: Record<string, unknown> | null = null;
    try {
      parsed = JSON.parse(raw) as Record<string, unknown>;
    } catch {
      parsed = null;
    }

    if (!res.ok) {
      const msg =
        (typeof parsed?.msg === 'string' && parsed.msg) ||
        (typeof parsed?.error === 'string' && parsed.error) ||
        `Go web-access gateway rejected request (HTTP ${res.status})`;
      return { ok: false, status: res.status, error: msg };
    }

    const payload = (parsed?.data && typeof parsed.data === 'object' ? parsed.data : parsed) as Record<string, unknown> | null;
    const rawBody =
      typeof payload?.content === 'string'
        ? payload.content
        : typeof payload?.body === 'string'
          ? payload.body
          : typeof payload?.text === 'string'
            ? payload.text
            : raw;
    const clamped = clampUtf8Bytes(rawBody, maxBytes);
    const status =
      typeof payload?.status_code === 'number'
        ? payload.status_code
        : typeof payload?.status === 'number'
          ? payload.status
          : 200;
    const finalUrl =
      (typeof payload?.final_url === 'string' && payload.final_url) ||
      (typeof payload?.url === 'string' && payload.url) ||
      urlCheck.url.toString();
    const contentType = typeof payload?.content_type === 'string' ? payload.content_type : undefined;

    return {
      ok: true,
      data: {
        url: finalUrl,
        status,
        contentType,
        body: clamped.text,
        truncated: Boolean(payload?.truncated) || clamped.truncated,
      },
    };
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    return { ok: false, status: 502, error: `web-access gateway error: ${msg}` };
  } finally {
    clearTimeout(timer);
    opts.signal?.removeEventListener('abort', onOuterAbort);
  }
}

export function createWebAccessPluginFactory(deps: WebAccessPluginDeps = {}): KubeaPluginFactory {
  return {
    manifest: WEB_ACCESS_MANIFEST,
    create(): KubeaPlugin {
      return {
        manifest: WEB_ACCESS_MANIFEST,
        setup(api) {
          const timeoutMs =
            typeof api.config.timeout_ms === 'number' && api.config.timeout_ms > 0
              ? Math.min(30_000, Math.floor(api.config.timeout_ms))
              : DEFAULT_WEB_ACCESS_TIMEOUT_MS;
          const maxBytes =
            typeof api.config.max_bytes === 'number' && api.config.max_bytes >= 1024
              ? Math.min(DEFAULT_WEB_ACCESS_MAX_BYTES, Math.floor(api.config.max_bytes))
              : DEFAULT_WEB_ACCESS_MAX_BYTES;

          const tool: AgentTool<any> = {
            name: WEB_ACCESS_TOOL_NAME,
            label: WEB_ACCESS_TOOL_NAME,
            description:
              'Fetch a read-only allowlisted documentation/status URL exclusively via KubeZhiwei Go outbound SSRF gateway (GET-only, <= 64 KiB). Never include private cluster secrets or user tokens in URLs or queries.',
            parameters: unsafe({
              type: 'object',
              properties: {
                url: { type: 'string', description: 'Target https:// or http:// URL on an admin-allowlisted domain' },
                query: { type: 'string', description: 'Optional public keyword filter (never pass private user context)' },
              },
              required: ['url'],
            }),
            execute: async (
              _toolCallId: string,
              params: { url: string; query?: string },
              signal?: AbortSignal,
            ): Promise<AgentToolResult<undefined>> => {
              const budgetCheck = api.budget.isExhausted();
              if (budgetCheck.exhausted) {
                return {
                  content: [{ type: 'text', text: `ERROR: ${budgetCheck.reason ?? '回合预算已耗尽'}` }],
                  details: undefined,
                  isError: true,
                };
              }
              const result = await fetchViaGoWebAccessGateway({
                bffUrl: deps.bffUrl ?? '',
                sidecarToken: deps.sidecarToken ?? '',
                mcpScopeToken: deps.mcpScopeToken,
                url: params?.url ?? '',
                query: params?.query,
                timeoutMs,
                maxBytes,
                signal: signal ?? api.signal,
                fetchFn: deps.fetchFn,
              });
              api.events.emitPluginEvent('web_access_fetched', {
                ok: result.ok,
                status: result.ok ? result.data.status : result.status,
                host: (() => {
                  try {
                    return new URL(params?.url ?? '').hostname;
                  } catch {
                    return '';
                  }
                })(),
                ...(result.ok ? { truncated: Boolean(result.data.truncated) } : {}),
              });
              if (!result.ok) {
                return {
                  content: [{ type: 'text', text: `ERROR: web_fetch_readonly failed (${result.status}): ${result.error}` }],
                  details: undefined,
                  isError: true,
                };
              }
              const header = `[web_access_readonly: url=${result.data.url} status=${result.data.status}${result.data.truncated ? ' truncated=true' : ''}]`;
              return {
                content: [{ type: 'text', text: `${header}\n${result.data.body}` }],
                details: undefined,
              };
            },
          };

          api.tools.registerTool(tool);
        },
      };
    },
  };
}

export {
  WEB_ACCESS_MANIFEST,
  WEB_ACCESS_PLUGIN_ID,
  WEB_ACCESS_TOOL_NAME,
  DEFAULT_WEB_ACCESS_TIMEOUT_MS,
  DEFAULT_WEB_ACCESS_MAX_BYTES,
};

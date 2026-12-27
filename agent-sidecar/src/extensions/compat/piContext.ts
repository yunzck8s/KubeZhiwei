import type { KubeaPluginAPI } from '../api.ts';
import type { PiSessionEntry } from '../../harness/pi/sessionStore.ts';
import { UnsupportedCompatApiError } from './piEvents.ts';

export interface CompatBranchEntryProjection {
  readonly entry_id: string;
  readonly parent_id: string;
  readonly seq: number;
  readonly entry_type: string;
  readonly role?: string;
  readonly created_at: string;
}

export interface CompatSelectResult {
  readonly ok: boolean;
  readonly selected?: string;
  readonly cancelled: boolean;
  readonly reason?: string;
}

export interface CompatConfirmResult {
  readonly confirmed: boolean;
  readonly cancelled: boolean;
  readonly reason?: string;
}

export interface CompatCompactResult {
  readonly compacted: boolean;
  readonly preTokens: number;
  readonly postTokens: number;
  readonly modelUsed: string;
  readonly reason?: string;
}

export interface CompatUiHostHandlers {
  select?(prompt: string, options: readonly string[]): Promise<string | null>;
  confirm?(prompt: string): Promise<boolean>;
}

export interface CompatContextHostOptions {
  pluginId: string;
  api: KubeaPluginAPI;
  getAuthorizedBranchEntries?: () => readonly PiSessionEntry[];
  getActiveLeafEntryId?: () => string;
  requestCompact?: (opts?: { reason?: string }) => Promise<CompatCompactResult>;
  uiHandlers?: CompatUiHostHandlers;
}

export interface CompatUiBridge {
  notify(message: string, level?: 'info' | 'warning' | 'error'): void;
  setStatus(key: string, text: string): void;
  select(prompt: string, options: readonly string[]): Promise<CompatSelectResult>;
  confirm(prompt: string): Promise<CompatConfirmResult>;
  /** Explicitly unsupported TUI primitives — ALWAYS throw UnsupportedCompatApiError. */
  renderTui(): never;
  mountWidget(): never;
  openModal(): never;
}

export interface CompatSessionManagerView {
  getSessionId(): string;
  getActiveLeafId(): string;
  getBranchEntries(): readonly CompatBranchEntryProjection[];
  getExtensionState<T = unknown>(key: string): T | undefined;
  setExtensionState<T = unknown>(key: string, value: T): void;
  /** Explicitly unsupported raw/mutating primitives — ALWAYS throw UnsupportedCompatApiError. */
  getRawSessionFilePath(): never;
  writeRawEntry(): never;
  switchBranchDirectly(): never;
}

export interface CompatExtensionContext {
  readonly sessionId: string;
  readonly turnId: string;
  readonly unattended: boolean;
  readonly ui: CompatUiBridge;
  readonly sessionManager: CompatSessionManagerView;
  compact(opts?: { reason?: string }): Promise<CompatCompactResult>;
  /** Explicitly unsupported host-FS / process primitives — ALWAYS throw UnsupportedCompatApiError. */
  readLocalFile(): never;
  writeLocalFile(): never;
  execProcess(): never;
  spawn(): never;
}

function projectBranchEntries(entries: readonly PiSessionEntry[]): readonly CompatBranchEntryProjection[] {
  return Object.freeze(
    entries.map((e) => {
      const payload = e.payload && typeof e.payload === 'object' ? (e.payload as { role?: unknown }) : undefined;
      return Object.freeze({
        entry_id: e.entry_id,
        parent_id: e.parent_id,
        seq: e.seq,
        entry_type: e.entry_type,
        ...(typeof payload?.role === 'string' ? { role: payload.role } : {}),
        created_at: e.created_at,
      });
    }),
  );
}

/**
 * Create a scoped, read-only `CompatExtensionContext` adhering strictly to §3.3:
 * - `ctx.ui.notify/select/confirm/setStatus` emit declarative events; unattended runs NEVER wait.
 * - `ctx.sessionManager` exposes ONLY an authorized branch read-only projection + managed state.
 * - `ctx.compact` routes through host compaction (never mutates messages directly).
 * - Any TUI, local filesystem, or host process call explicitly throws `UnsupportedCompatApiError`.
 */
export function createCompatExtensionContext(opts: CompatContextHostOptions): CompatExtensionContext {
  const { pluginId, api } = opts;
  const unattended = api.scope.unattended;

  const ui: CompatUiBridge = Object.freeze({
    notify(message: string, level: 'info' | 'warning' | 'error' = 'info'): void {
      const text = String(message ?? '').trim().slice(0, 512);
      if (!text) return;
      api.events.emitPluginEvent('compat_ui_notify', {
        source_plugin: pluginId,
        level,
        message: text,
      });
    },
    setStatus(key: string, text: string): void {
      const cleanKey = String(key ?? '').trim().slice(0, 64);
      if (!cleanKey) return;
      api.events.emitPluginEvent('compat_ui_status', {
        source_plugin: pluginId,
        key: cleanKey,
        text: String(text ?? '').trim().slice(0, 256),
      });
    },
    async select(prompt: string, options: readonly string[]): Promise<CompatSelectResult> {
      const cleanPrompt = String(prompt ?? '').trim().slice(0, 512);
      const cleanOptions = (Array.isArray(options) ? options : []).map((o) => String(o).slice(0, 128)).slice(0, 20);
      if (unattended) {
        api.events.emitPluginEvent('compat_ui_unattended_skipped', {
          source_plugin: pluginId,
          kind: 'select',
          prompt: cleanPrompt,
        });
        return { ok: false, cancelled: true, reason: 'unattended_never_waits' };
      }
      api.events.emitPluginEvent('compat_ui_select', {
        source_plugin: pluginId,
        prompt: cleanPrompt,
        options: cleanOptions,
      });
      if (!opts.uiHandlers?.select) {
        return { ok: false, cancelled: true, reason: 'interactive_select_handler_unavailable' };
      }
      const chosen = await opts.uiHandlers.select(cleanPrompt, cleanOptions);
      if (chosen === null || !cleanOptions.includes(chosen)) {
        return { ok: false, cancelled: true, reason: 'cancelled_or_invalid_selection' };
      }
      return { ok: true, selected: chosen, cancelled: false };
    },
    async confirm(prompt: string): Promise<CompatConfirmResult> {
      const cleanPrompt = String(prompt ?? '').trim().slice(0, 512);
      if (unattended) {
        api.events.emitPluginEvent('compat_ui_unattended_skipped', {
          source_plugin: pluginId,
          kind: 'confirm',
          prompt: cleanPrompt,
        });
        return { confirmed: false, cancelled: true, reason: 'unattended_never_waits' };
      }
      api.events.emitPluginEvent('compat_ui_confirm', {
        source_plugin: pluginId,
        prompt: cleanPrompt,
      });
      if (!opts.uiHandlers?.confirm) {
        return { confirmed: false, cancelled: true, reason: 'interactive_confirm_handler_unavailable' };
      }
      const confirmed = await opts.uiHandlers.confirm(cleanPrompt);
      return { confirmed: Boolean(confirmed), cancelled: !confirmed };
    },
    renderTui(): never {
      throw new UnsupportedCompatApiError(pluginId, 'ctx.ui.renderTui', 'declarative Web card via plugin_event');
    },
    mountWidget(): never {
      throw new UnsupportedCompatApiError(pluginId, 'ctx.ui.mountWidget', 'ZhiweiFloatingHud status via ctx.ui.setStatus');
    },
    openModal(): never {
      throw new UnsupportedCompatApiError(pluginId, 'ctx.ui.openModal', 'declarative ctx.ui.select/confirm');
    },
  });

  const sessionManager: CompatSessionManagerView = Object.freeze({
    getSessionId: () => api.scope.sessionId,
    getActiveLeafId: () => opts.getActiveLeafEntryId?.() ?? '',
    getBranchEntries: () => projectBranchEntries(opts.getAuthorizedBranchEntries?.() ?? []),
    getExtensionState: <T = unknown>(key: string) => api.storage.getState<T>(`compat:${key}`),
    setExtensionState: <T = unknown>(key: string, value: T) => api.storage.setState<T>(`compat:${key}`, value),
    getRawSessionFilePath(): never {
      throw new UnsupportedCompatApiError(
        pluginId,
        'ctx.sessionManager.getRawSessionFilePath',
        'ctx.sessionManager.getBranchEntries() read-only projection',
      );
    },
    writeRawEntry(): never {
      throw new UnsupportedCompatApiError(
        pluginId,
        'ctx.sessionManager.writeRawEntry',
        'ctx.sessionManager.setExtensionState() managed state',
      );
    },
    switchBranchDirectly(): never {
      throw new UnsupportedCompatApiError(
        pluginId,
        'ctx.sessionManager.switchBranchDirectly',
        'explicit user /tree branch API with CAS',
      );
    },
  });

  return Object.freeze({
    sessionId: api.scope.sessionId,
    turnId: api.scope.turnId,
    unattended,
    ui,
    sessionManager,
    async compact(compactOpts?: { reason?: string }): Promise<CompatCompactResult> {
      api.events.emitPluginEvent('compat_compact_requested', {
        source_plugin: pluginId,
        reason: String(compactOpts?.reason ?? '').slice(0, 200),
      });
      if (!opts.requestCompact) {
        return {
          compacted: false,
          preTokens: 0,
          postTokens: 0,
          modelUsed: 'none',
          reason: 'host_compaction_unavailable',
        };
      }
      return opts.requestCompact(compactOpts);
    },
    readLocalFile(): never {
      throw new UnsupportedCompatApiError(pluginId, 'ctx.readLocalFile', 'managed storage or authorized Read tool');
    },
    writeLocalFile(): never {
      throw new UnsupportedCompatApiError(pluginId, 'ctx.writeLocalFile', 'managed storage via ctx.sessionManager.setExtensionState');
    },
    execProcess(): never {
      throw new UnsupportedCompatApiError(pluginId, 'ctx.execProcess', 'isolated L3 RPC runner (l3RpcRunner)');
    },
    spawn(): never {
      throw new UnsupportedCompatApiError(pluginId, 'ctx.spawn', 'isolated L3 RPC runner (l3RpcRunner)');
    },
  });
}

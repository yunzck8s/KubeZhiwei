import type { AgentTool } from '@earendil-works/pi-agent-core';
import type { PluginToolRegistryView } from './api.ts';
import { RESERVED_TOOL_NAMES } from './capabilities.ts';

/**
 * Per-turn tool registry enforcing global name uniqueness, reserved system tool protection,
 * additive-only in-turn unlocking (stable declaration order), and immediate revocation support.
 */
export class TurnToolRegistry {
  private readonly authorizedByName = new Map<string, AgentTool<any>>();
  private readonly orderedAuthorizedNames: string[] = [];
  private readonly pluginToolOwners = new Map<string, string>();
  private readonly activeOrder: string[] = [];
  private readonly activeSet = new Set<string>();
  private readonly revokedSet = new Set<string>();
  private readonly promptSections: string[] = [];
  private initialActiveConfigured = false;
  private frozen = false;
  private dirty = false;

  constructor(baseAuthorizedTools: readonly AgentTool<any>[]) {
    for (const tool of baseAuthorizedTools) {
      if (this.authorizedByName.has(tool.name)) continue;
      this.authorizedByName.set(tool.name, tool);
      this.orderedAuthorizedNames.push(tool.name);
      this.activeOrder.push(tool.name);
      this.activeSet.add(tool.name);
    }
  }

  freeze(): void {
    this.frozen = true;
  }

  registerPluginTool(pluginId: string, tool: AgentTool<any>): void {
    if (this.frozen) {
      throw new Error(`Plugin "${pluginId}" cannot register tool "${tool.name}" after setup freeze`);
    }
    if (!tool?.name || typeof tool.name !== 'string') {
      throw new Error(`Plugin "${pluginId}" attempted to register a tool without a valid name`);
    }
    if (RESERVED_TOOL_NAMES.has(tool.name)) {
      throw new Error(`Plugin "${pluginId}" cannot override reserved system tool "${tool.name}"`);
    }
    if (this.authorizedByName.has(tool.name)) {
      const owner = this.pluginToolOwners.get(tool.name) ?? 'host';
      throw new Error(`Duplicate tool name "${tool.name}" from plugin "${pluginId}" (already owned by ${owner})`);
    }
    this.authorizedByName.set(tool.name, tool);
    this.orderedAuthorizedNames.push(tool.name);
    this.pluginToolOwners.set(tool.name, pluginId);
    if (!this.activeSet.has(tool.name)) {
      this.activeOrder.push(tool.name);
      this.activeSet.add(tool.name);
    }
  }

  setInitialActiveToolNames(names: readonly string[]): void {
    if (this.frozen) {
      throw new Error('Cannot replace initial active toolset after setup freeze');
    }
    const nextOrder: string[] = [];
    const nextSet = new Set<string>();
    for (const name of names) {
      if (!this.authorizedByName.has(name) || this.revokedSet.has(name) || nextSet.has(name)) continue;
      nextSet.add(name);
      nextOrder.push(name);
    }
    this.activeOrder.length = 0;
    this.activeOrder.push(...nextOrder);
    this.activeSet.clear();
    for (const n of nextSet) this.activeSet.add(n);
    this.initialActiveConfigured = true;
  }

  /**
   * Additive-only unlock within a turn: appends newly authorized deferred tools in stable order.
   * Never unlocks unauthorized or revoked tools.
   */
  unlockTools(names: readonly string[]): readonly string[] {
    const added: string[] = [];
    for (const name of names) {
      if (!this.authorizedByName.has(name) || this.revokedSet.has(name) || this.activeSet.has(name)) continue;
      this.activeSet.add(name);
      this.activeOrder.push(name);
      added.push(name);
      this.dirty = true;
    }
    return added;
  }

  /**
   * Revoke tools mid-turn (e.g. policy revocation, plugin disable, kill-switch).
   * Takes precedence over additive-only behavior.
   */
  revokeTools(names: readonly string[]): readonly string[] {
    const removed: string[] = [];
    for (const name of names) {
      if (this.revokedSet.has(name)) continue;
      this.revokedSet.add(name);
      if (this.activeSet.delete(name)) {
        const idx = this.activeOrder.indexOf(name);
        if (idx >= 0) this.activeOrder.splice(idx, 1);
        removed.push(name);
        this.dirty = true;
      }
    }
    return removed;
  }

  isAuthorized(toolName: string): boolean {
    return this.authorizedByName.has(toolName) && !this.revokedSet.has(toolName);
  }

  isActive(toolName: string): boolean {
    return this.activeSet.has(toolName) && !this.revokedSet.has(toolName);
  }

  getAuthorizedToolNames(): ReadonlySet<string> {
    const out = new Set<string>();
    for (const name of this.orderedAuthorizedNames) {
      if (!this.revokedSet.has(name)) out.add(name);
    }
    return out;
  }

  getAuthorizedTools(): readonly AgentTool<any>[] {
    const out: AgentTool<any>[] = [];
    for (const name of this.orderedAuthorizedNames) {
      if (this.revokedSet.has(name)) continue;
      const tool = this.authorizedByName.get(name);
      if (tool) out.push(tool);
    }
    return out;
  }

  getActiveTools(): readonly AgentTool<any>[] {
    const out: AgentTool<any>[] = [];
    for (const name of this.activeOrder) {
      if (this.revokedSet.has(name)) continue;
      const tool = this.authorizedByName.get(name);
      if (tool) out.push(tool);
    }
    return out;
  }

  getDeferredTools(): readonly AgentTool<any>[] {
    const out: AgentTool<any>[] = [];
    for (const name of this.orderedAuthorizedNames) {
      if (this.revokedSet.has(name) || this.activeSet.has(name)) continue;
      const tool = this.authorizedByName.get(name);
      if (tool) out.push(tool);
    }
    return out;
  }

  hasPendingChanges(): boolean {
    return this.dirty;
  }

  consumeNextTurnTools(currentContextTools?: readonly AgentTool<any>[]): AgentTool<any>[] | null {
    const active = [...this.getActiveTools()];
    if (!this.dirty && currentContextTools) {
      const sameLength = currentContextTools.length === active.length;
      if (sameLength && currentContextTools.every((t, i) => t.name === active[i].name)) {
        return null;
      }
    }
    this.dirty = false;
    return active;
  }

  appendSystemPromptSection(section: string): void {
    const trimmed = section.trim();
    if (!trimmed) return;
    if (this.frozen) {
      throw new Error('Cannot append system prompt section after setup freeze');
    }
    this.promptSections.push(trimmed);
  }

  getSystemPromptSections(): readonly string[] {
    return [...this.promptSections];
  }

  isInitialActiveConfigured(): boolean {
    return this.initialActiveConfigured;
  }

  createView(
    pluginId: string,
    opts: { canRegister: boolean; canDiscover: boolean },
  ): PluginToolRegistryView {
    return {
      registerTool: (tool) => {
        if (!opts.canRegister) {
          throw new Error(`Plugin "${pluginId}" lacks capability "tools.register"`);
        }
        this.registerPluginTool(pluginId, tool);
      },
      getAuthorizedTools: () => this.getAuthorizedTools(),
      getActiveTools: () => this.getActiveTools(),
      getDeferredTools: () => this.getDeferredTools(),
      setInitialActiveToolNames: (names) => {
        if (!opts.canDiscover) {
          throw new Error(`Plugin "${pluginId}" lacks capability "tools.discover"`);
        }
        this.setInitialActiveToolNames(names);
      },
      unlockTools: (names) => {
        if (!opts.canDiscover) {
          throw new Error(`Plugin "${pluginId}" lacks capability "tools.discover"`);
        }
        return this.unlockTools(names);
      },
      revokeTools: (names) => {
        if (!opts.canDiscover) {
          throw new Error(`Plugin "${pluginId}" lacks capability "tools.discover"`);
        }
        return this.revokeTools(names);
      },
      appendSystemPromptSection: (section) => {
        if (!opts.canDiscover && !opts.canRegister) {
          throw new Error(`Plugin "${pluginId}" lacks capability to append tool index prompt`);
        }
        this.appendSystemPromptSection(section);
      },
    };
  }
}

import type { SessionCommandResult } from '../harness/types.ts';
import type { PluginCommandRegistryView, SlashCommandContext, SlashCommandDefinition } from './api.ts';

const COMMAND_NAME_RE = /^\/[a-z][a-z0-9_-]{0,31}$/;

export function normalizeSlashCommandName(raw: string): string {
  const trimmed = raw.trim().toLowerCase();
  if (!trimmed) return '';
  return trimmed.startsWith('/') ? trimmed : `/${trimmed}`;
}

/**
 * Per-turn explicit slash command registry.
 * Enforces unique command names, setup-freeze immutability, and explicit invocation only.
 */
export class TurnCommandRegistry {
  private readonly commands = new Map<string, { pluginId: string; def: SlashCommandDefinition }>();
  private frozen = false;

  freeze(): void {
    this.frozen = true;
  }

  register(pluginId: string, def: SlashCommandDefinition): void {
    if (this.frozen) {
      throw new Error(`Plugin "${pluginId}" cannot register command "${def.name}" after setup freeze`);
    }
    const name = normalizeSlashCommandName(def.name);
    if (!COMMAND_NAME_RE.test(name)) {
      throw new Error(`Invalid slash command name "${def.name}" from plugin "${pluginId}"`);
    }
    const existing = this.commands.get(name);
    if (existing) {
      throw new Error(`Duplicate slash command "${name}" from plugin "${pluginId}" (already owned by ${existing.pluginId})`);
    }
    this.commands.set(name, {
      pluginId,
      def: { ...def, name },
    });
  }

  list(): readonly { name: string; description: string; readOnly: boolean }[] {
    return [...this.commands.values()]
      .map(({ def }) => ({
        name: def.name,
        description: def.description,
        readOnly: def.readOnly,
      }))
      .sort((a, b) => a.name.localeCompare(b.name));
  }

  has(commandName: string): boolean {
    return this.commands.has(normalizeSlashCommandName(commandName));
  }

  async execute(commandName: string, ctx: SlashCommandContext): Promise<SessionCommandResult> {
    const normalized = normalizeSlashCommandName(commandName);
    const entry = this.commands.get(normalized);
    if (!entry) {
      return { ok: false, status: 404, error: `未知命令: ${commandName}` };
    }
    try {
      return await entry.def.execute({ ...ctx, command: normalized });
    } catch (err) {
      return {
        ok: false,
        status: 500,
        command: normalized,
        error: err instanceof Error ? err.message : String(err),
      };
    }
  }

  createView(pluginId: string, canRegister: boolean): PluginCommandRegistryView {
    return {
      registerCommand: (def) => {
        if (!canRegister) {
          throw new Error(`Plugin "${pluginId}" lacks capability "commands.register"`);
        }
        this.register(pluginId, def);
      },
      listCommands: () => this.list(),
    };
  }
}

import type { Capability, PluginManifest, SessionKind } from './api.ts';

export const ALL_CAPABILITIES: ReadonlySet<Capability> = new Set<Capability>([
  'tools.register',
  'tools.discover',
  'commands.register',
  'events.subscribe',
  'events.emit',
  'tool.output.transform',
  'context.transform',
  'context.compact',
  'storage.archive',
  'storage.recall',
  'storage.state',
  'telemetry.record',
  'budget.read',
]);

export const ALL_SESSION_KINDS: ReadonlySet<SessionKind> = new Set<SessionKind>([
  'chat',
  'investigate',
  'schedule',
]);

export const RESERVED_TOOL_NAMES: ReadonlySet<string> = new Set([
  'Read',
  'Write',
  'Edit',
  'MultiEdit',
  'NotebookEdit',
  'Glob',
  'Grep',
  'Bash',
  'AskUserQuestion',
  'ExitPlanMode',
  'EnterPlanMode',
  'TodoWrite',
  'Skill',
  'Agent',
  'Task',
]);

const PLUGIN_ID_RE = /^[a-z][a-z0-9-]{1,62}$/;
const SEMVER_RE = /^\d+\.\d+\.\d+(?:-[a-zA-Z0-9.-]+)?$/;

export class PluginCapabilityError extends Error {
  readonly pluginId: string;
  readonly capability: Capability;

  constructor(pluginId: string, capability: Capability) {
    super(`Plugin "${pluginId}" lacks required capability "${capability}"`);
    this.name = 'PluginCapabilityError';
    this.pluginId = pluginId;
    this.capability = capability;
  }
}

export class PluginManifestError extends Error {
  readonly pluginId: string;

  constructor(pluginId: string, message: string) {
    super(`Invalid plugin manifest (${pluginId || 'unknown'}): ${message}`);
    this.name = 'PluginManifestError';
    this.pluginId = pluginId || 'unknown';
  }
}

export function assertCapability(manifest: PluginManifest, required: Capability): void {
  if (!manifest.capabilities.includes(required)) {
    throw new PluginCapabilityError(manifest.id, required);
  }
}

export function validatePluginManifest(raw: unknown): PluginManifest {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) {
    throw new PluginManifestError('unknown', 'manifest must be an object');
  }
  const m = raw as Partial<PluginManifest>;
  const id = typeof m.id === 'string' ? m.id.trim() : '';
  if (!id || !PLUGIN_ID_RE.test(id)) {
    throw new PluginManifestError(id, 'id must match /^[a-z][a-z0-9-]{1,62}$/');
  }
  if (typeof m.version !== 'string' || !SEMVER_RE.test(m.version.trim())) {
    throw new PluginManifestError(id, 'version must be a valid semver string');
  }
  if (m.apiVersion !== 1) {
    throw new PluginManifestError(id, `unsupported apiVersion: ${String(m.apiVersion)} (expected 1)`);
  }
  if (typeof m.description !== 'string' || !m.description.trim()) {
    throw new PluginManifestError(id, 'description must be a non-empty string');
  }
  if (!Array.isArray(m.capabilities)) {
    throw new PluginManifestError(id, 'capabilities must be an array');
  }
  for (const cap of m.capabilities) {
    if (!ALL_CAPABILITIES.has(cap)) {
      throw new PluginManifestError(id, `unknown capability "${String(cap)}"`);
    }
  }
  if (!Array.isArray(m.sessionKinds) || m.sessionKinds.length === 0) {
    throw new PluginManifestError(id, 'sessionKinds must be a non-empty array');
  }
  for (const kind of m.sessionKinds) {
    if (!ALL_SESSION_KINDS.has(kind)) {
      throw new PluginManifestError(id, `unknown sessionKind "${String(kind)}"`);
    }
  }
  if (!Array.isArray(m.requires)) {
    throw new PluginManifestError(id, 'requires must be an array');
  }
  for (const reqId of m.requires) {
    if (typeof reqId !== 'string' || !PLUGIN_ID_RE.test(reqId)) {
      throw new PluginManifestError(id, `invalid required plugin id "${String(reqId)}"`);
    }
    if (reqId === id) {
      throw new PluginManifestError(id, 'plugin cannot require itself');
    }
  }
  if (!m.configSchema || typeof m.configSchema !== 'object' || m.configSchema.type !== 'object') {
    throw new PluginManifestError(id, 'configSchema must be an object schema');
  }
  if (typeof m.enabledByDefault !== 'boolean') {
    throw new PluginManifestError(id, 'enabledByDefault must be a boolean');
  }
  return m as PluginManifest;
}

const SENSITIVE_CONFIG_KEY_RE = /(?:api[_-]?key|token|secret|password|authorization|cookie|private[_-]?key)/i;

/**
 * Produce a frozen, sanitized read-only plugin config snapshot according to configSchema.
 * Strips undeclared keys and any sensitive credential-shaped keys unless explicitly declared
 * (never leaks raw LLM keys, Bearer tokens, or other plugins' config).
 */
export function sanitizePluginConfig(
  manifest: PluginManifest,
  rawConfig?: Record<string, unknown>,
): Readonly<Record<string, unknown>> {
  const props = manifest.configSchema.properties ?? {};
  const out: Record<string, unknown> = {};
  for (const [key, def] of Object.entries(props)) {
    if (SENSITIVE_CONFIG_KEY_RE.test(key)) continue;
    const incoming = rawConfig?.[key];
    if (incoming !== undefined) {
      if (def.type && typeof incoming !== def.type) {
        if (def.default !== undefined) out[key] = def.default;
        continue;
      }
      if (def.enum && !def.enum.includes(incoming)) {
        if (def.default !== undefined) out[key] = def.default;
        continue;
      }
      out[key] = incoming;
    } else if (def.default !== undefined) {
      out[key] = def.default;
    }
  }
  return Object.freeze(out);
}

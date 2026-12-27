import type {
  KubeaPluginFactory,
  PluginHealthState,
  PluginManifest,
  PluginSnapshot,
  PluginStatusRecord,
  SessionKind,
} from './api.ts';
import { PluginManifestError, validatePluginManifest } from './capabilities.ts';

interface CircuitState {
  consecutiveErrors: number;
  degradedUntil: number;
  lastError?: string;
}

export interface PluginRegistryOptions {
  breakerThreshold?: number;
  breakerCooldownMs?: number;
  now?: () => number;
}

/**
 * Process-level static plugin factory registry.
 * Stores ONLY validated manifests, factories, and circuit-breaker health counters — NEVER per-turn state,
 * user credentials, headers, histories, or confirmed tool decisions.
 */
export class PluginRegistry {
  private readonly factories = new Map<string, KubeaPluginFactory>();
  private readonly breakers = new Map<string, CircuitState>();
  private readonly breakerThreshold: number;
  private readonly breakerCooldownMs: number;
  private readonly now: () => number;
  private cachedOrder: KubeaPluginFactory[] | null = null;

  constructor(opts: PluginRegistryOptions = {}) {
    this.breakerThreshold = Math.max(1, opts.breakerThreshold ?? 5);
    this.breakerCooldownMs = Math.max(1000, opts.breakerCooldownMs ?? 60_000);
    this.now = opts.now ?? Date.now;
  }

  register(factory: KubeaPluginFactory): void {
    const manifest = validatePluginManifest(factory?.manifest);
    if (typeof factory?.create !== 'function') {
      throw new PluginManifestError(manifest.id, 'factory.create must be a function');
    }
    if (this.factories.has(manifest.id)) {
      throw new PluginManifestError(manifest.id, `duplicate plugin id "${manifest.id}"`);
    }
    this.factories.set(manifest.id, factory);
    this.cachedOrder = null;
  }

  has(pluginId: string): boolean {
    return this.factories.has(pluginId);
  }

  listManifests(): readonly PluginManifest[] {
    return [...this.factories.values()]
      .map((f) => f.manifest)
      .sort((a, b) => a.id.localeCompare(b.id));
  }

  /**
   * Deterministically sort registered factories in topological dependency order with lexical ID tie-breaking.
   * Rejects missing dependencies and dependency cycles cleanly.
   */
  resolveOrderedFactories(): readonly KubeaPluginFactory[] {
    if (this.cachedOrder) return this.cachedOrder;

    const ids = [...this.factories.keys()].sort((a, b) => a.localeCompare(b));
    const inDegree = new Map<string, number>();
    const dependents = new Map<string, string[]>();

    for (const id of ids) {
      inDegree.set(id, 0);
      dependents.set(id, []);
    }

    for (const id of ids) {
      const m = this.factories.get(id)!.manifest;
      for (const reqId of m.requires) {
        if (!this.factories.has(reqId)) {
          throw new PluginManifestError(id, `missing required dependency "${reqId}"`);
        }
        dependents.get(reqId)!.push(id);
        inDegree.set(id, (inDegree.get(id) ?? 0) + 1);
      }
    }

    // Kahn's algorithm with sorted ready queue for deterministic topological + ID order.
    const ready = ids.filter((id) => (inDegree.get(id) ?? 0) === 0);
    const ordered: KubeaPluginFactory[] = [];

    while (ready.length > 0) {
      ready.sort((a, b) => a.localeCompare(b));
      const nextId = ready.shift()!;
      ordered.push(this.factories.get(nextId)!);
      for (const depId of dependents.get(nextId) ?? []) {
        const nextDeg = (inDegree.get(depId) ?? 1) - 1;
        inDegree.set(depId, nextDeg);
        if (nextDeg === 0) ready.push(depId);
      }
    }

    if (ordered.length !== ids.length) {
      const remaining = ids.filter((id) => (inDegree.get(id) ?? 0) > 0);
      throw new PluginManifestError(remaining[0] ?? 'unknown', `dependency cycle detected involving: ${remaining.join(', ')}`);
    }

    this.cachedOrder = ordered;
    return ordered;
  }

  resolveEnabledForTurn(
    sessionKind: SessionKind,
    snapshot?: PluginSnapshot,
    overrides?: Record<string, boolean | undefined>,
  ): { active: KubeaPluginFactory[]; statuses: PluginStatusRecord[] } {
    const ordered = this.resolveOrderedFactories();
    const enabledSet = new Set<string>();
    const active: KubeaPluginFactory[] = [];
    const statuses: PluginStatusRecord[] = [];
    const currentMs = this.now();

    for (const factory of ordered) {
      const m = factory.manifest;
      if (!m.sessionKinds.includes(sessionKind)) {
        statuses.push({ id: m.id, version: m.version, status: 'disabled', reason: `session kind ${sessionKind} excluded` });
        continue;
      }

      const explicitOverride = overrides?.[m.id];
      const snapEnabled = snapshot?.[m.id]?.enabled;
      const desired = m.core
        ? true
        : (explicitOverride !== undefined
          ? explicitOverride
          : (snapEnabled !== undefined ? snapEnabled : m.enabledByDefault));

      if (!desired) {
        statuses.push({ id: m.id, version: m.version, status: 'disabled', reason: 'disabled by configuration' });
        continue;
      }

      const breaker = this.breakers.get(m.id);
      if (!m.core && breaker && breaker.degradedUntil > currentMs) {
        statuses.push({
          id: m.id,
          version: m.version,
          status: 'degraded',
          reason: breaker.lastError ?? 'circuit breaker open',
        });
        continue;
      }

      const missingDep = m.requires.find((reqId) => !enabledSet.has(reqId));
      if (missingDep) {
        statuses.push({
          id: m.id,
          version: m.version,
          status: 'disabled',
          reason: `dependency "${missingDep}" is not active`,
        });
        continue;
      }

      enabledSet.add(m.id);
      active.push(factory);
      statuses.push({ id: m.id, version: m.version, status: 'active' });
    }

    return { active, statuses };
  }

  recordSuccess(pluginId: string): void {
    const b = this.breakers.get(pluginId);
    if (b) {
      b.consecutiveErrors = 0;
      b.degradedUntil = 0;
      b.lastError = undefined;
    }
  }

  recordFailure(pluginId: string, err: unknown): void {
    const msg = err instanceof Error ? err.message : String(err);
    const cur = this.breakers.get(pluginId) ?? { consecutiveErrors: 0, degradedUntil: 0 };
    cur.consecutiveErrors += 1;
    cur.lastError = msg;
    if (cur.consecutiveErrors >= this.breakerThreshold) {
      cur.degradedUntil = this.now() + this.breakerCooldownMs;
    }
    this.breakers.set(pluginId, cur);
  }

  getPluginHealth(pluginId: string): { status: PluginHealthState; reason?: string } {
    const f = this.factories.get(pluginId);
    if (!f) return { status: 'incompatible', reason: 'not registered' };
    const b = this.breakers.get(pluginId);
    if (b && b.degradedUntil > this.now()) {
      return { status: 'degraded', reason: b.lastError };
    }
    return { status: f.manifest.enabledByDefault ? 'active' : 'disabled' };
  }
}

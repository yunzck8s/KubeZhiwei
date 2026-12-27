import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import { existsSync, mkdirSync, realpathSync, statSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { isAbsolute, join, relative, resolve } from 'node:path';

export const L3_RPC_API_VERSION = 1;
export const L3_ISOLATION_ENV_KEY = 'KUBEA_L3_ISOLATION_VERIFIED';
export const DEFAULT_L3_RPC_TIMEOUT_MS = 5_000;

export class L3IsolationRequiredError extends Error {
  readonly code = 'l3_isolation_required';
  constructor(message: string) {
    super(message);
    this.name = 'L3IsolationRequiredError';
  }
}

export class L3RpcTimeoutError extends Error {
  readonly code = 'l3_rpc_timeout';
  readonly timeoutMs: number;
  constructor(method: string, timeoutMs: number) {
    super(`L3 RPC call "${method}" timed out after ${timeoutMs}ms; child process terminated`);
    this.name = 'L3RpcTimeoutError';
    this.timeoutMs = timeoutMs;
  }
}

export class L3RpcProtocolError extends Error {
  readonly code = 'l3_rpc_protocol_error';
  constructor(message: string) {
    super(message);
    this.name = 'L3RpcProtocolError';
  }
}

export interface L3RpcRunnerOptions {
  /** L3 runner is DISABLED by default; caller must explicitly opt in. */
  enabled?: boolean;
  /** Explicit isolation attestation flag (or set env `KUBEA_L3_ISOLATION_VERIFIED=1`). */
  isolationVerified?: boolean;
  /** Allowed root directory confining L3 script entrypoints (blocks path traversal). */
  allowedEntrypointsDir: string;
  /** Path to L3 worker entrypoint JS/MJS file inside `allowedEntrypointsDir`. */
  entrypoint: string;
  /** Optional empty scratch directory (NEVER a user workspace!). */
  isolatedCwd?: string;
  /** Default per-call timeout in ms (default 5000ms). */
  defaultTimeoutMs?: number;
  /** Optional process env lookup override for deterministic tests. */
  hostEnv?: Readonly<Record<string, string | undefined>>;
}

interface PendingRpcCall {
  readonly method: string;
  readonly timer: ReturnType<typeof setTimeout>;
  resolve: (value: unknown) => void;
  reject: (err: Error) => void;
}

interface L3RpcResponseMessage {
  jsonrpc?: unknown;
  apiVersion?: unknown;
  id?: unknown;
  result?: unknown;
  error?: { code?: number; message?: string } | null;
}

function resolveConfinedEntrypoint(allowedDir: string, entrypoint: string): string {
  const base = resolve(allowedDir);
  if (!existsSync(base)) {
    throw new L3IsolationRequiredError(`L3 allowedEntrypointsDir does not exist: ${base}`);
  }
  const abs = isAbsolute(entrypoint) ? resolve(entrypoint) : resolve(base, entrypoint);
  const lexicalRel = relative(base, abs);
  if (lexicalRel.startsWith('..') || isAbsolute(lexicalRel) || lexicalRel === '') {
    throw new L3IsolationRequiredError(`L3 entrypoint "${entrypoint}" escapes allowed root "${base}"`);
  }
  if (!existsSync(abs)) {
    throw new L3IsolationRequiredError(`L3 entrypoint does not exist: ${abs}`);
  }
  const realBase = realpathSync(base);
  const realAbs = realpathSync(abs);
  const realRel = relative(realBase, realAbs);
  if (realRel.startsWith('..') || isAbsolute(realRel) || realRel === '') {
    throw new L3IsolationRequiredError(`L3 entrypoint symlink "${entrypoint}" escapes allowed root "${realBase}"`);
  }
  if (!statSync(realAbs).isFile()) {
    throw new L3IsolationRequiredError(`L3 entrypoint must be a regular file: ${realAbs}`);
  }
  return realAbs;
}

/**
 * Isolated L3 external-code JSON-RPC (`apiVersion: 1`) child-process runner.
 * - Default disabled (`enabled: false`).
 * - Refuses to start unless explicit isolation flag/env (`KUBEA_L3_ISOLATION_VERIFIED=1`) is verified.
 * - Spawns child with empty/stripped environment (ZERO host credentials, tokens, or workspace mount).
 * - Per-call timeout kills the child process and destroys stdio pipes cleanly.
 */
export class L3IsolatedRpcRunner {
  private readonly opts: L3RpcRunnerOptions;
  private child: ChildProcessWithoutNullStreams | null = null;
  private lastChildExit: Promise<void> | null = null;
  private stdoutBuf = '';
  private nextId = 1;
  private readonly pending = new Map<number, PendingRpcCall>();
  private closed = false;
  private lastSpawnedEnvKeys: string[] = [];

  constructor(opts: L3RpcRunnerOptions) {
    this.opts = opts;
  }

  get isRunning(): boolean {
    return Boolean(this.child && !this.child.killed && this.child.exitCode === null);
  }

  get spawnedEnvKeys(): readonly string[] {
    return [...this.lastSpawnedEnvKeys];
  }

  start(): void {
    if (this.child) return;
    if (this.opts.enabled !== true) {
      throw new L3IsolationRequiredError('L3 isolated RPC runner is disabled by default (set enabled: true)');
    }
    const envSource = this.opts.hostEnv ?? process.env;
    const isolationOk =
      this.opts.isolationVerified === true || envSource[L3_ISOLATION_ENV_KEY]?.trim() === '1';
    if (!isolationOk) {
      throw new L3IsolationRequiredError(
        `Refusing to start L3 RPC runner without verified isolation boundary (set ${L3_ISOLATION_ENV_KEY}=1 or isolationVerified: true)`,
      );
    }

    const confinedEntry = resolveConfinedEntrypoint(this.opts.allowedEntrypointsDir, this.opts.entrypoint);
    const emptyCwd = this.opts.isolatedCwd
      ? resolve(this.opts.isolatedCwd)
      : join(tmpdir(), 'kubea-l3-empty-cwd');
    mkdirSync(emptyCwd, { recursive: true });

    // Strictly stripped environment: ZERO host tokens, credentials, HOME, PATH secrets, or workspace mounts!
    const minimalEnv: Record<string, string> = {
      KUBEA_L3_API_VERSION: String(L3_RPC_API_VERSION),
      NODE_NO_WARNINGS: '1',
    };
    this.lastSpawnedEnvKeys = Object.keys(minimalEnv);

    const child = spawn(process.execPath, [confinedEntry], {
      cwd: emptyCwd,
      env: minimalEnv,
      stdio: ['pipe', 'pipe', 'pipe'],
      windowsHide: true,
    });
    this.child = child;
    this.closed = false;
    this.lastChildExit = new Promise<void>((resolveExit) => {
      child.once('exit', () => resolveExit());
      child.once('error', () => resolveExit());
    });

    child.stdout.setEncoding('utf8');
    child.stdout.on('data', (chunk: string) => this.handleStdoutChunk(chunk));
    child.stderr.on('data', () => {
      // Discard untrusted stderr noise; never leak into host logs.
    });
    child.once('error', (err) => {
      this.failAllPending(new L3RpcProtocolError(`L3 child process error: ${err.message}`));
      this.cleanupProcess();
    });
    child.once('exit', (code, signal) => {
      this.failAllPending(
        new L3RpcProtocolError(`L3 child exited unexpectedly (code=${String(code)}, signal=${String(signal)})`),
      );
      this.child = null;
    });
  }

  private handleStdoutChunk(chunk: string): void {
    this.stdoutBuf += chunk;
    if (this.stdoutBuf.length > 512 * 1024) {
      this.terminateDueToFault(new L3RpcProtocolError('L3 stdout buffer exceeded 512 KiB'));
      return;
    }
    let idx = this.stdoutBuf.indexOf('\n');
    while (idx >= 0) {
      const line = this.stdoutBuf.slice(0, idx).trim();
      this.stdoutBuf = this.stdoutBuf.slice(idx + 1);
      if (line) this.handleLine(line);
      idx = this.stdoutBuf.indexOf('\n');
    }
  }

  private handleLine(line: string): void {
    let msg: L3RpcResponseMessage;
    try {
      msg = JSON.parse(line) as L3RpcResponseMessage;
    } catch {
      this.terminateDueToFault(new L3RpcProtocolError('L3 child emitted malformed JSON'));
      return;
    }
    if (msg.jsonrpc !== '2.0' || msg.apiVersion !== L3_RPC_API_VERSION) {
      this.terminateDueToFault(
        new L3RpcProtocolError(`L3 protocol/version mismatch (expected apiVersion=${L3_RPC_API_VERSION})`),
      );
      return;
    }
    if (typeof msg.id !== 'number') return;
    const pending = this.pending.get(msg.id);
    if (!pending) return;
    this.pending.delete(msg.id);
    clearTimeout(pending.timer);
    if (msg.error) {
      pending.reject(new L3RpcProtocolError(msg.error.message ?? 'L3 RPC returned error'));
    } else {
      pending.resolve(msg.result);
    }
  }

  async call<T = unknown>(
    method: string,
    params: Record<string, unknown> = {},
    timeoutMs = this.opts.defaultTimeoutMs ?? DEFAULT_L3_RPC_TIMEOUT_MS,
  ): Promise<T> {
    if (this.closed) {
      throw new L3RpcProtocolError('L3 RPC runner is closed');
    }
    if (!this.child) this.start();
    const child = this.child;
    if (!child || !child.stdin.writable) {
      throw new L3RpcProtocolError('L3 child process stdin is not writable');
    }

    const id = this.nextId++;
    const effectiveTimeout = Math.max(20, Math.min(30_000, Math.floor(timeoutMs)));
    return new Promise<T>((resolvePromise, rejectPromise) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        const err = new L3RpcTimeoutError(method, effectiveTimeout);
        this.terminateDueToFault(err);
        rejectPromise(err);
      }, effectiveTimeout);
      timer.unref?.();

      this.pending.set(id, {
        method,
        timer,
        resolve: resolvePromise as (v: unknown) => void,
        reject: rejectPromise,
      });

      const payload = JSON.stringify({
        jsonrpc: '2.0',
        apiVersion: L3_RPC_API_VERSION,
        id,
        method,
        params,
      });
      child.stdin.write(`${payload}\n`, (writeErr) => {
        if (writeErr) {
          const entry = this.pending.get(id);
          if (entry) {
            this.pending.delete(id);
            clearTimeout(entry.timer);
            entry.reject(new L3RpcProtocolError(`L3 stdin write failed: ${writeErr.message}`));
          }
        }
      });
    });
  }

  private terminateDueToFault(err: Error): void {
    this.failAllPending(err);
    this.cleanupProcess();
  }

  private failAllPending(err: Error): void {
    for (const [id, entry] of [...this.pending.entries()]) {
      this.pending.delete(id);
      clearTimeout(entry.timer);
      entry.reject(err);
    }
  }

  private cleanupProcess(): void {
    const child = this.child;
    this.child = null;
    this.stdoutBuf = '';
    if (!child) return;
    try { child.stdin.destroy(); } catch { /* ignore */ }
    try { child.stdout.destroy(); } catch { /* ignore */ }
    try { child.stderr.destroy(); } catch { /* ignore */ }
    try {
      if (child.exitCode === null && !child.killed) {
        child.kill('SIGKILL');
      }
    } catch { /* ignore */ }
  }

  async dispose(): Promise<void> {
    this.closed = true;
    const waitExit = this.lastChildExit;
    this.failAllPending(new L3RpcProtocolError('L3 RPC runner disposed'));
    this.cleanupProcess();
    if (!waitExit) return;
    await Promise.race([
      waitExit,
      new Promise<void>((r) => {
        const t = setTimeout(r, 500);
        t.unref?.();
      }),
    ]);
  }
}

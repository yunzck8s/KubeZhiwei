import { type ChildProcess, spawn } from 'node:child_process';
import { existsSync } from 'node:fs';
import { createServer } from 'node:net';
import { homedir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { sanitizeChildProcessEnv } from './chatScope.ts';
import { getBaseClaudeConfigDir } from './userConfigDir.ts';

export type K8sMcpAccessLevel = 'readonly' | 'no-destructive' | 'full';

type McpHttpServerConfig = { type: 'http'; url: string };
type McpStdioServerConfig = { type: 'stdio'; command: string; args: string[]; env?: Record<string, string> };
type McpServerConfig = McpHttpServerConfig | McpStdioServerConfig;

const DEFAULT_STDIO_BIN = fileURLToPath(new URL('../node_modules/.bin/kubernetes-mcp-server', import.meta.url));
const DEFAULT_DAEMON_SCRIPT = fileURLToPath(
  new URL('../node_modules/kubernetes-mcp-server/bin/index.js', import.meta.url),
);

export function hasK8sCredentials(kubeconfigPath?: string): boolean {
  const inCluster = Boolean(process.env.KUBERNETES_SERVICE_HOST);
  return Boolean(kubeconfigPath || inCluster || existsSync(join(homedir(), '.kube', 'config')));
}

export function buildK8sMcpArgs(
  access: K8sMcpAccessLevel,
  kubeconfigPath?: string,
  port?: number,
): string[] {
  const args = ['--toolsets', 'core,config', '--log-file', 'stderr'];
  if (typeof port === 'number' && Number.isFinite(port) && port > 0) {
    args.push('--port', String(port), '--bind-address', '127.0.0.1');
  }
  if (access === 'readonly') args.push('--read-only');
  else if (access === 'no-destructive') args.push('--disable-destructive');
  if (kubeconfigPath) args.push('--kubeconfig', kubeconfigPath);
  return args;
}

export function resolveK8sMcpStdioConfig(opts: {
  access: K8sMcpAccessLevel;
  kubeconfigPath?: string;
  binPath?: string;
}): McpStdioServerConfig {
  return {
    type: 'stdio',
    command: opts.binPath ?? DEFAULT_STDIO_BIN,
    args: buildK8sMcpArgs(opts.access, opts.kubeconfigPath),
  };
}

async function allocateEphemeralLoopbackPort(): Promise<number> {
  return new Promise<number>((resolvePort, reject) => {
    const srv = createServer();
    srv.unref();
    srv.on('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const addr = srv.address();
      if (!addr || typeof addr === 'string') {
        srv.close(() => reject(new Error('failed to allocate ephemeral port')));
        return;
      }
      const { port } = addr;
      srv.close((err) => (err ? reject(err) : resolvePort(port)));
    });
  });
}

async function defaultCheckHealth(port: number): Promise<boolean> {
  try {
    const res = await fetch(`http://127.0.0.1:${port}/healthz`, {
      signal: AbortSignal.timeout(500),
    });
    return res.ok;
  } catch {
    return false;
  }
}

export function isTestEnvironment(): boolean {
  return (
    process.env.NODE_ENV === 'test' ||
    process.execArgv.includes('--test') ||
    Boolean(process.env.NODE_TEST_CONTEXT)
  );
}

export interface K8sMcpDaemonDeps {
  spawnFn?: typeof spawn;
  allocatePort?: () => Promise<number>;
  checkHealth?: (port: number) => Promise<boolean>;
  hasCredentials?: (kubeconfigPath?: string) => boolean;
  isTestEnv?: () => boolean;
  daemonScript?: string;
  stdioBin?: string;
  startupTimeoutMs?: number;
  pollIntervalMs?: number;
  failureCooldownMs?: number;
}

interface RunningDaemon {
  child: ChildProcess;
  port: number;
  url: string;
  configKey: string;
}

export function createK8sMcpDaemonManager(deps: K8sMcpDaemonDeps = {}) {
  const spawnFn = deps.spawnFn ?? spawn;
  const allocatePort = deps.allocatePort ?? allocateEphemeralLoopbackPort;
  const checkHealth = deps.checkHealth ?? defaultCheckHealth;
  const checkCreds = deps.hasCredentials ?? hasK8sCredentials;
  const checkTestEnv = deps.isTestEnv ?? isTestEnvironment;
  const daemonScript = deps.daemonScript ?? DEFAULT_DAEMON_SCRIPT;
  const stdioBin = deps.stdioBin ?? DEFAULT_STDIO_BIN;
  const startupTimeoutMs = deps.startupTimeoutMs ?? 5000;
  const pollIntervalMs = deps.pollIntervalMs ?? 50;
  const failureCooldownMs = deps.failureCooldownMs ?? 60_000;

  let running: RunningDaemon | null = null;
  let inFlightStart: { key: string; promise: Promise<McpHttpServerConfig | null> } | null = null;
  let startGen = 0;
  let lastFailureAt = 0;
  let missingCredsWarned = false;
  let httpFallbackWarned = false;

  const stop = async (): Promise<void> => {
    startGen++;
    inFlightStart = null;
    const cur = running;
    running = null;
    if (!cur) return;
    try {
      cur.child.kill('SIGTERM');
    } catch {
      // ignore
    }
  };

  const startHttpDaemon = async (
    access: K8sMcpAccessLevel,
    kubeconfigPath: string,
    configKey: string,
    myGen: number,
  ): Promise<McpHttpServerConfig | null> => {
    if (running && running.configKey === configKey) {
      return { type: 'http', url: running.url };
    }
    if (running && running.configKey !== configKey) {
      const cur = running;
      running = null;
      try {
        cur.child.kill('SIGTERM');
      } catch {
        // ignore
      }
    }

    let child: ChildProcess | null = null;
    try {
      const port = await allocatePort();
      if (myGen !== startGen) {
        return null;
      }
      const args = [daemonScript, ...buildK8sMcpArgs(access, kubeconfigPath, port)];
      const daemonEnv = {
        ...sanitizeChildProcessEnv(process.env),
        CLAUDE_CONFIG_DIR: getBaseClaudeConfigDir(),
      };
      child = spawnFn(process.execPath, args, {
        stdio: ['ignore', 'ignore', 'pipe'],
        env: daemonEnv,
        windowsHide: true,
      });
      child.unref?.();

      let exited = false;
      const onExit = () => {
        exited = true;
        if (running?.child === child) running = null;
      };
      child.once('exit', onExit);
      child.once('error', onExit);
      child.stderr?.on('data', () => {
        // 排空 stderr 避免管道写满阻塞
      });

      const deadline = Date.now() + startupTimeoutMs;
      while (!exited && Date.now() < deadline) {
        if (myGen !== startGen) {
          try {
            child.kill('SIGTERM');
          } catch {
            // ignore
          }
          return null;
        }
        if (await checkHealth(port)) {
          if (myGen !== startGen) {
            try {
              child.kill('SIGTERM');
            } catch {
              // ignore
            }
            return null;
          }
          const url = `http://127.0.0.1:${port}/mcp`;
          running = { child, port, url, configKey };
          lastFailureAt = 0;
          return { type: 'http', url };
        }
        await new Promise((r) => setTimeout(r, pollIntervalMs));
      }
      throw new Error(`kubernetes-mcp-server HTTP daemon did not become ready within ${startupTimeoutMs}ms`);
    } catch (err) {
      lastFailureAt = Date.now();
      if (child) {
        try {
          child.kill('SIGTERM');
        } catch {
          // ignore
        }
      }
      if (!httpFallbackWarned) {
        httpFallbackWarned = true;
        console.warn('[k8s-mcp] 常驻 HTTP 守护启动失败，回退 stdio 模式:', err instanceof Error ? err.message : String(err));
      }
      return null;
    }
  };

  const getServerConfig = async (opts: {
    enabled: boolean;
    access: K8sMcpAccessLevel;
    kubeconfigPath?: string;
    preferHttp?: boolean;
  }): Promise<McpServerConfig | null> => {
    if (!opts.enabled) return null;
    const kubeconfigPath = opts.kubeconfigPath ?? '';
    if (!checkCreds(kubeconfigPath)) {
      if (!missingCredsWarned) {
        console.warn('[k8s-mcp] 未发现 kubeconfig 且非 in-cluster 环境，跳过 kubernetes MCP 加载');
        missingCredsWarned = true;
      }
      return null;
    }

    const useHttp = opts.preferHttp ?? !checkTestEnv();
    if (!useHttp) {
      return resolveK8sMcpStdioConfig({ access: opts.access, kubeconfigPath, binPath: stdioBin });
    }

    const configKey = `${opts.access}|${kubeconfigPath}`;
    if (running && running.configKey === configKey) {
      return { type: 'http', url: running.url };
    }
    if (lastFailureAt > 0 && Date.now() - lastFailureAt < failureCooldownMs) {
      return resolveK8sMcpStdioConfig({ access: opts.access, kubeconfigPath, binPath: stdioBin });
    }

    if (!inFlightStart || inFlightStart.key !== configKey) {
      const myGen = ++startGen;
      const p = startHttpDaemon(opts.access, kubeconfigPath, configKey, myGen).finally(() => {
        if (inFlightStart?.promise === p) inFlightStart = null;
      });
      inFlightStart = { key: configKey, promise: p };
    }

    const httpCfg = await inFlightStart.promise;
    if (httpCfg) return httpCfg;
    return resolveK8sMcpStdioConfig({ access: opts.access, kubeconfigPath, binPath: stdioBin });
  };

  return {
    getServerConfig,
    stop,
    isRunning: () => Boolean(running),
    currentUrl: () => running?.url ?? null,
  };
}

const defaultDaemonManager = createK8sMcpDaemonManager();

export async function resolveK8sMcpServerConfig(opts: {
  enabled: boolean;
  access: K8sMcpAccessLevel;
  kubeconfigPath?: string;
}): Promise<McpServerConfig | null> {
  return defaultDaemonManager.getServerConfig(opts);
}

export async function warmupK8sMcpDaemon(opts: {
  enabled: boolean;
  access: K8sMcpAccessLevel;
  kubeconfigPath?: string;
}): Promise<void> {
  await defaultDaemonManager.getServerConfig(opts);
}

export async function stopK8sMcpDaemon(): Promise<void> {
  await defaultDaemonManager.stop();
}

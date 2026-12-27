/**
 * Static manifest for the built-in L1 `bash-ast-guard` plugin.
 * Conforms to the v2 §3.2 PluginManifest contract.
 */
export interface BashAstGuardManifest {
  readonly id: 'bash-ast-guard';
  readonly version: string;
  readonly apiVersion: 1;
  readonly description: string;
  readonly capabilities: readonly ['tool.guard.bash'];
  readonly sessionKinds: readonly ('chat' | 'investigate' | 'schedule')[];
  readonly requires: readonly string[];
  readonly configSchema: {
    readonly type: 'object';
    readonly properties: {
      readonly maxBytes: { readonly type: 'number'; readonly default: number };
      readonly maxDepth: { readonly type: 'number'; readonly default: number };
      readonly maxWrapperDepth: { readonly type: 'number'; readonly default: number };
      readonly maxParseMs: { readonly type: 'number'; readonly default: number };
    };
    readonly additionalProperties: false;
  };
  readonly enabledByDefault: true;
}

export const bashAstGuardManifest: BashAstGuardManifest = {
  id: 'bash-ast-guard',
  version: '0.1.0',
  apiVersion: 1,
  description:
    'Static Bash/POSIX AST command classifier powered by sh-syntax (mvdan/sh WASM) with fail-closed dynamic/error handling.',
  capabilities: ['tool.guard.bash'],
  sessionKinds: ['chat', 'investigate', 'schedule'],
  requires: [],
  configSchema: {
    type: 'object',
    properties: {
      maxBytes: { type: 'number', default: 65536 },
      maxDepth: { type: 'number', default: 32 },
      maxWrapperDepth: { type: 'number', default: 8 },
      maxParseMs: { type: 'number', default: 50 },
    },
    additionalProperties: false,
  },
  enabledByDefault: true,
};

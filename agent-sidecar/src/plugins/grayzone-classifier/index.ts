import type { StreamFn } from '@earendil-works/pi-agent-core';
import type { Api, Model } from '@earendil-works/pi-ai';
import type { KubeaPlugin, KubeaPluginFactory } from '../../extensions/api.ts';
import type { GrayZoneClassification } from '../../harness/types.ts';
import {
  DEFAULT_GRAYZONE_TIMEOUT_MS,
  MAX_GRAYZONE_TIMEOUT_MS,
  classifyGrayZoneCommand,
  containsPotentialSecret,
  isGrayZoneClassifierEligible,
  parseGrayZoneJson,
  type ClassifyGrayZoneOptions,
  type GrayZoneCallMeta,
  type GrayZoneTarget,
} from './classifier.ts';
import { GRAYZONE_CLASSIFIER_MANIFEST } from './manifest.ts';

export function createGrayZoneClassifierCallback(opts: {
  enabled: boolean;
  subModel?: Model<Api>;
  subStreamFn?: StreamFn;
  timeoutMs?: number;
  isBudgetExhausted?: () => boolean;
  onClassified?: (res: GrayZoneClassification) => void;
  now?: () => number;
}): ((command: string, signal?: AbortSignal, meta?: GrayZoneCallMeta) => Promise<GrayZoneClassification>) | undefined {
  if (!opts.enabled) return undefined;
  return async (command: string, signal?: AbortSignal, meta?: GrayZoneCallMeta) => {
    const result = await classifyGrayZoneCommand({
      command,
      target: meta?.target,
      astSummary: meta?.astSummary,
      subModel: opts.subModel,
      subStreamFn: opts.subStreamFn,
      timeoutMs: opts.timeoutMs ?? DEFAULT_GRAYZONE_TIMEOUT_MS,
      signal,
      isBudgetExhausted: opts.isBudgetExhausted,
      now: opts.now,
    });
    opts.onClassified?.(result);
    return result;
  };
}

export function createGrayZoneClassifierPluginFactory(): KubeaPluginFactory {
  return {
    manifest: GRAYZONE_CLASSIFIER_MANIFEST,
    create(): KubeaPlugin {
      return {
        manifest: GRAYZONE_CLASSIFIER_MANIFEST,
        setup(api) {
          const timeoutMs = Math.min(
            MAX_GRAYZONE_TIMEOUT_MS,
            typeof api.config.timeout_ms === 'number' ? api.config.timeout_ms : DEFAULT_GRAYZONE_TIMEOUT_MS,
          );
          api.events.emitPluginEvent('grayzone_classifier_ready', { timeout_ms: timeoutMs });
        },
      };
    },
  };
}

export {
  GRAYZONE_CLASSIFIER_MANIFEST,
  DEFAULT_GRAYZONE_TIMEOUT_MS,
  MAX_GRAYZONE_TIMEOUT_MS,
  classifyGrayZoneCommand,
  containsPotentialSecret,
  isGrayZoneClassifierEligible,
  parseGrayZoneJson,
  type ClassifyGrayZoneOptions,
  type GrayZoneCallMeta,
  type GrayZoneTarget,
};

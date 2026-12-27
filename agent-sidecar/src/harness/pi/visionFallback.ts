import type { Api, AssistantMessage, AssistantMessageEvent, AssistantMessageEventStream, Context } from '@earendil-works/pi-ai';
import { readHttpStatus } from './models.ts';
import { INLINE_IMAGE_NOTE } from './readFileMedia.ts';

const NON_VISION_FATAL_RE =
  /context[_\s-]?length|maximum\s+context|too\s+many\s+tokens|token\s+limit|prompt\s+is\s+too\s+long|quota|insufficient[_\s-]?quota|balance|rate[_\s-]?limit|unauthorized|invalid[_\s-]*(?:api[_\s-]*)?key|model[_\s-]*not[_\s-]*found/i;

const EXPLICIT_VISION_REJECT_RE =
  /(?:image|images|vision|multimodal|media|visual)\s+(?:input\s+)?(?:is\s+|are\s+)?(?:not\s+supported|unsupported|not\s+allowed|disabled)|does\s+not\s+support\s+(?:image|images|vision|multimodal)|no\s+vision|not\s+a\s+vision\s+model|text[_\s-]?only\s+model|不支持.{0,8}(?:图片|图像|视觉|多模态)|仅支持纯?文本|无法(?:识别|处理|查看).{0,6}(?:图片|图像)/i;

const SCHEMA_IMAGE_REJECT_RE =
  /(?:unknown\s+variant|invalid\s+(?:content|media|block)|content\s+block|expected\s+(?:a\s+)?string|deserialize|invalid_content_type|unsupported.{0,12}(?:type|media|content)).{0,80}(?:image|image_url|input_image|inlineData|inline_data|media_type|base64|content)|(?:image|image_url|input_image|inlineData|inline_data|media_type|base64).{0,80}(?:unknown\s+variant|invalid|unsupported|not\s+allowed|expected\s+(?:a\s+)?string|must\s+be\s+(?:a\s+)?string|deserialize)|messages\[\d+\]\.content.*expected\s+(?:a\s+)?string|invalid\s+type:\s*sequence,\s*expected\s+(?:a\s+)?string/i;

export function contextHasImages(context: Context): boolean {
  const messages = context?.messages;
  if (!Array.isArray(messages)) return false;
  for (const msg of messages) {
    if (!msg || (msg.role !== 'user' && msg.role !== 'toolResult')) continue;
    if (!Array.isArray(msg.content)) continue;
    if (msg.content.some((b) => b?.type === 'image')) return true;
  }
  return false;
}

const MESSAGE_CONTENT_PATH = /\bmessages(?:\[\d+\]|\.\d+)\.content\b/i;
const STRING_TYPE_ERROR = /\b(?:expected|must be)\s+(?:a\s+)?string\b/i;
const IMAGE_DECODE_ERROR = /\b(?:invalid|corrupt(?:ed)?|truncated|unreadable) image\b|\b(?:failed|unable) to decode (?:the )?image\b/i;
const BARE_STRING_ERROR = /^(?:failed to deserialize:\s*)?(?:invalid type:\s*sequence,\s*)?(?:expected|must be)\s+(?:a\s+)?string\.?$/i;

// Pi can prefix the OpenAI error object with the HTTP status and unwrap its "error" field.
function completionsSchemaRejected(reason: string): boolean {
  let message = reason.replace(/^(?:400|422)[:\s]+/, '').trim();
  let param = '';
  if (message.startsWith('{')) {
    try {
      const body = JSON.parse(message);
      const error = body.error ?? body;
      param = typeof error.param === 'string' ? error.param.trim() : '';
      if (param && param.search(MESSAGE_CONTENT_PATH) !== 0) return false;
      if (typeof error.message === 'string') message = error.message.trim();
      else if (typeof error === 'string') message = error.trim();
      else return false;
    } catch {
      return false;
    }
  }
  // Never let the generic sequence error override a field named in the error itself.
  if (STRING_TYPE_ERROR.test(message)) {
    return Boolean(param) || MESSAGE_CONTENT_PATH.test(message) || BARE_STRING_ERROR.test(message);
  }
  return IMAGE_DECODE_ERROR.test(message) || SCHEMA_IMAGE_REJECT_RE.test(message);
}

export function isVisionRejectionError(status: number | undefined, message: string | undefined, api?: Api): boolean {
  if (status === 401 || status === 403 || status === 404 || status === 429) return false;
  if (status !== undefined && status >= 500) return false;
  const msg = (message ?? '').trim();
  if (!msg) return false;
  if (NON_VISION_FATAL_RE.test(msg)) return false;
  if (EXPLICIT_VISION_REJECT_RE.test(msg)) return true;
  if (status !== 400 && status !== 422) return false;
  if (api === 'openai-completions') return completionsSchemaRejected(msg);
  return IMAGE_DECODE_ERROR.test(msg) || SCHEMA_IMAGE_REJECT_RE.test(msg);
}

export function formatVisionFallbackBlockText(modelName: string, mimeType?: string): string {
  const label = mimeType?.trim() || 'image';
  return `[图片拦截：当前模型（${modelName}）的接口未接受本次图片输入（${label}），本轮仅处理文字。请勿猜测图片内容或断言模型没有视觉能力。建议检查图片是否完整，转为 PNG 或 JPEG 后重新上传，或提供文字描述。]`;
}

/** Return a non-mutating clone of Context with every image block replaced by a readable interception note. */
export function stripContextImagesForFallback<T extends Context>(context: T, modelName: string, api?: Api): T {
  const messages = context.messages.map((msg) => {
    if (!msg || (msg.role !== 'user' && msg.role !== 'toolResult')) return msg;
    if (!Array.isArray(msg.content)) return msg;
    // String-only Completions endpoints reject arrays even on earlier text-only user turns.
    const asString = api === 'openai-completions' && msg.role === 'user';
    const hasImage = msg.content.some((b) => b?.type === 'image');
    if (!asString && !hasImage) return msg;
    const content = msg.content.map((b) => {
      if (b?.type === 'image') return { type: 'text' as const, text: formatVisionFallbackBlockText(modelName, b.mimeType) };
      if (hasImage && b?.type === 'text' && b.text.includes(INLINE_IMAGE_NOTE)) return { ...b, text: b.text.replaceAll(INLINE_IMAGE_NOTE, '') };
      return b;
    });
    if (asString) return { ...msg, content: content.map((b) => b.text).join('\n') };
    return { ...msg, content };
  });
  return { ...context, messages };
}

type FallbackInitDecision =
  | { mode: 'fallback'; stream: AssistantMessageEventStream }
  | { mode: 'primary'; stream: AssistantMessageEventStream; iterator: AsyncIterator<AssistantMessageEvent>; buffered: AssistantMessageEvent[] }
  | { mode: 'thrown'; err: unknown };

export interface VisionFallbackStreamOptions {
  api?: Api;
  attempt1: AssistantMessageEventStream;
  getAttempt1Status: () => number | undefined;
  flushAttempt1HttpError: () => void;
  signal?: AbortSignal;
  onDowngrade: (info: { status?: number; reason: string }) => void;
  dispatchFallback: () => AssistantMessageEventStream;
}

/**
 * Wrap a streaming LLM call so that if attempt 1 rejects image/multimodal input before any
 * content/done event is emitted, attempt 2 retries transparently with images stripped.
 * Coordinates both `[Symbol.asyncIterator]()` and `result()` through one shared `initPromise`.
 */
export function wrapStreamWithVisionFallback(opts: VisionFallbackStreamOptions): AssistantMessageEventStream {
  let initPromise: Promise<FallbackInitDecision> | null = null;

  const ensureInit = (): Promise<FallbackInitDecision> => {
    if (initPromise) return initPromise;
    initPromise = (async (): Promise<FallbackInitDecision> => {
      const it1 = opts.attempt1[Symbol.asyncIterator]();
      const buffered: AssistantMessageEvent[] = [];
      const primary: FallbackInitDecision = { mode: 'primary', stream: opts.attempt1, iterator: it1, buffered };
      const decide = async (err: unknown, reason: string, otherwise: FallbackInitDecision): Promise<FallbackInitDecision> => {
        const status = readHttpStatus(err) ?? opts.getAttempt1Status();
        if (opts.signal?.aborted || !isVisionRejectionError(status, reason, opts.api)) {
          opts.flushAttempt1HttpError();
          return otherwise;
        }
        await it1.return?.().catch(() => {});
        opts.attempt1.result().catch(() => {});
        if (opts.signal?.aborted) return otherwise;
        opts.onDowngrade({ status, reason });
        return { mode: 'fallback', stream: opts.dispatchFallback() };
      };
      // Only probe the first event and an optional event immediately after start.
      // Fallback dispatch errors must never enter the primary retry decision again.
      do {
        let step: IteratorResult<AssistantMessageEvent>;
        try {
          step = await it1.next();
        } catch (err) {
          return decide(err, err instanceof Error ? err.message : String(err), { mode: 'thrown', err });
        }
        if (step.done) break;
        const ev = step.value;
        buffered.push(ev);
        if (ev.type === 'error') return decide(ev.error, ev.error.errorMessage ?? '', primary);
      } while (buffered.length === 1 && buffered[0].type === 'start');
      return primary;
    })();
    return initPromise;
  };

  return {
    [Symbol.asyncIterator](): AsyncIterator<AssistantMessageEvent> {
      let delegate: AsyncIterator<AssistantMessageEvent> | null = null;
      let isPrimary = false;
      let bufIdx = 0;
      let buffered: AssistantMessageEvent[] = [];
      return {
        async next(): Promise<IteratorResult<AssistantMessageEvent>> {
          if (!delegate) {
            const init = await ensureInit();
            if (init.mode === 'thrown') throw init.err;
            if (init.mode === 'fallback') {
              delegate = init.stream[Symbol.asyncIterator]();
              isPrimary = false;
            } else {
              delegate = init.iterator;
              buffered = init.buffered;
              isPrimary = true;
            }
          }
          if (bufIdx < buffered.length) {
            return { value: buffered[bufIdx++], done: false };
          }
          try {
            const step = await delegate.next();
            if (isPrimary && !step.done && step.value.type === 'error') {
              opts.flushAttempt1HttpError();
            }
            return step;
          } catch (err) {
            if (isPrimary) opts.flushAttempt1HttpError();
            throw err;
          }
        },
        return: async (v?: unknown) => {
          if (delegate?.return) return delegate.return(v);
          if (!delegate && initPromise) {
            const init = await initPromise.catch(() => null);
            if (init?.mode === 'primary') {
              await init.iterator.return?.(v).catch(() => {});
            }
          }
          return { value: v, done: true };
        },
        throw: async (e?: unknown) => {
          if (delegate?.throw) return delegate.throw(e);
          throw e;
        },
      };
    },
    async result(): Promise<AssistantMessage> {
      const init = await ensureInit();
      if (init.mode === 'thrown') throw init.err;
      if (init.mode === 'fallback') return init.stream.result();
      try {
        const res = await init.stream.result();
        if (res.stopReason === 'error') opts.flushAttempt1HttpError();
        return res;
      } catch (err) {
        opts.flushAttempt1HttpError();
        throw err;
      }
    },
  } as unknown as AssistantMessageEventStream;
}

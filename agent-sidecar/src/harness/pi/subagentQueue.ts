export const DEFAULT_SUBAGENT_MAX_CONCURRENT = 3;

/**
 * Bounded FIFO concurrency semaphore with timeout & AbortSignal cancellation.
 * Ensures queued subagents never leak slots when aborted or timed out before dispatch.
 */
export class FifoSemaphore {
  private readonly maxConcurrent: number;
  private running = 0;
  private readonly waiters: Array<{
    resolve: (release: () => void) => void;
    reject: (err: Error) => void;
    cleanup: () => void;
  }> = [];

  constructor(maxConcurrent = DEFAULT_SUBAGENT_MAX_CONCURRENT) {
    this.maxConcurrent = Math.max(1, Math.floor(maxConcurrent));
  }

  get activeCount(): number {
    return this.running;
  }

  get queuedCount(): number {
    return this.waiters.length;
  }

  acquire(opts: { signal?: AbortSignal; timeoutMs?: number } = {}): Promise<() => void> {
    if (opts.signal?.aborted) return Promise.reject(new Error('Operation aborted'));
    const makeRelease = () => {
      let released = false;
      return () => {
        if (released) return;
        released = true;
        this.running = Math.max(0, this.running - 1);
        this.pump();
      };
    };
    if (this.running < this.maxConcurrent) {
      this.running += 1;
      return Promise.resolve(makeRelease());
    }
    return new Promise<() => void>((resolve, reject) => {
      let settled = false;
      let timer: ReturnType<typeof setTimeout> | undefined;
      const cleanup = () => {
        if (timer) clearTimeout(timer);
        opts.signal?.removeEventListener('abort', onAbort);
      };
      const removeWaiter = () => {
        const idx = this.waiters.indexOf(entry);
        if (idx >= 0) this.waiters.splice(idx, 1);
      };
      const onAbort = () => {
        if (settled) return;
        settled = true;
        cleanup();
        removeWaiter();
        reject(new Error('Operation aborted'));
      };
      const entry = {
        resolve: (release: () => void) => {
          if (settled) {
            release();
            return;
          }
          settled = true;
          cleanup();
          resolve(release);
        },
        reject: (err: Error) => {
          if (settled) return;
          settled = true;
          cleanup();
          reject(err);
        },
        cleanup,
      };
      opts.signal?.addEventListener('abort', onAbort, { once: true });
      if (typeof opts.timeoutMs === 'number' && opts.timeoutMs > 0) {
        timer = setTimeout(() => {
          if (settled) return;
          settled = true;
          cleanup();
          removeWaiter();
          reject(new Error(`子代理排队超时 (${opts.timeoutMs}ms)`));
        }, opts.timeoutMs);
        timer.unref?.();
      }
      this.waiters.push(entry);
    });
  }

  private pump(): void {
    while (this.running < this.maxConcurrent && this.waiters.length > 0) {
      const next = this.waiters.shift()!;
      this.running += 1;
      let released = false;
      next.resolve(() => {
        if (released) return;
        released = true;
        this.running = Math.max(0, this.running - 1);
        this.pump();
      });
    }
  }
}

// Pi exposes only explicit full snapshots. Historical task tools are replay-only.
export const RUNTIME_TASK_TOOLS: ReadonlySet<string> = new Set(['TodoWrite']);

export interface TodoSnapshotItem {
  content: string;
  status: string;
  activeForm?: string;
}

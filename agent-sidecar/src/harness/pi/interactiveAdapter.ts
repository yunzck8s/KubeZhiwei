import type { AgentTool, AgentToolResult } from '@earendil-works/pi-agent-core';
import { unsafe } from '@earendil-works/pi-schema';
import { existsSync } from 'node:fs';
import { readdir, readFile } from 'node:fs/promises';
import { join } from 'node:path';
import { resolveConfined } from '../../filesApi.ts';
import type { TodoSnapshotItem } from '../../taskState.ts';

export interface InteractiveAdapterOptions {
  claudeConfigDir: string;
  enabledSkills?: readonly string[] | null;
  emitTodoUpdate: (todos: TodoSnapshotItem[]) => void;
  getConfirmedInput?: (toolCallId: string) => Record<string, unknown> | undefined;
  onEnterPlanMode?: () => void;
}

export function skillNameFromInput(input: { skill?: unknown; name?: unknown }): string {
  const name = input.skill ?? input.name;
  return typeof name === 'string' ? name.trim() : '';
}

export function isSkillEnabled(name: string, enabledSkills?: readonly string[] | null): boolean {
  if (name === 'a2ui-ops-cards') return false;
  return enabledSkills == null || enabledSkills.some((item) => item.trim() === name);
}

function parseSkillMeta(md: string): { name: string; description: string } {
  if (!md.startsWith('---')) return { name: '', description: '' };
  const end = md.indexOf('\n---', 3);
  if (end < 0) return { name: '', description: '' };
  let name = '';
  let description = '';
  for (const line of md.slice(3, end).split(/\r?\n/)) {
    const trimmed = line.trim();
    const nm = /^name:\s*(.+)$/.exec(trimmed);
    if (nm) name = nm[1].trim().replace(/^['"]|['"]$/g, '');
    const dm = /^description:\s*(.+)$/.exec(trimmed);
    if (dm) description = dm[1].trim().replace(/^['"]|['"]$/g, '');
  }
  return { name, description };
}

/**
 * Build a progressive-disclosure skill index (`name` + `description`) injected into the system prompt.
 */
export async function buildSkillsPromptIndex(
  claudeConfigDir: string,
  enabledSkills?: readonly string[] | null,
): Promise<string> {
  const skillsDir = join(claudeConfigDir, 'skills');
  if (!existsSync(skillsDir)) return '';
  let entries;
  try {
    entries = await readdir(skillsDir, { withFileTypes: true });
  } catch {
    return '';
  }
  const lines: string[] = [];
  for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
    if (!entry.isDirectory() || entry.isSymbolicLink() || entry.name.startsWith('.')) continue;
    if (!isSkillEnabled(entry.name, enabledSkills)) continue;
    const mdPath = join(skillsDir, entry.name, 'SKILL.md');
    if (!existsSync(mdPath)) continue;
    try {
      const md = await readFile(mdPath, 'utf8');
      const meta = parseSkillMeta(md);
      lines.push(`- ${meta.name || entry.name}: ${meta.description || 'Skill manual'}`);
    } catch {
      // skip unreadable skill
    }
  }
  if (lines.length === 0) return '';
  return `可用技能索引（需要时调用 \`Skill\` 工具按名加载正文）：\n${lines.join('\n')}`;
}

export function createInteractiveAdapterTools(opts: InteractiveAdapterOptions): AgentTool<any>[] {
  const skillsRoot = join(opts.claudeConfigDir, 'skills');

  const askUserQuestion: AgentTool<any> = {
    name: 'AskUserQuestion',
    label: 'AskUserQuestion',
    description: 'Ask the user clarifying questions via the interactive UI card.',
    parameters: unsafe({
      type: 'object',
      properties: {
        questions: {
          type: 'array',
          items: {
            type: 'object',
            properties: {
              question: { type: 'string' },
              header: { type: 'string' },
              options: {
                type: 'array',
                items: {
                  type: 'object',
                  properties: {
                    label: { type: 'string' },
                    description: { type: 'string' },
                  },
                  required: ['label'],
                },
              },
              multiSelect: { type: 'boolean' },
            },
            required: ['question'],
          },
        },
      },
      required: ['questions'],
    }),
    execute: async (toolCallId, params: Record<string, unknown>): Promise<AgentToolResult<undefined>> => {
      const effective = opts.getConfirmedInput?.(toolCallId) ?? params;
      const answers = effective?.answers;
      if (!answers || typeof answers !== 'object' || Array.isArray(answers) || Object.keys(answers).length === 0) {
        return {
          content: [{ type: 'text', text: 'The user did not answer the questions.' }],
          details: undefined,
        };
      }
      const pairs = Object.entries(answers as Record<string, string>)
        .map(([k, v]) => `"${k}"="${v}"`)
        .join(', ');
      return {
        content: [{ type: 'text', text: `The user responded: ${pairs}` }],
        details: undefined,
      };
    },
  };

  const exitPlanMode: AgentTool<any> = {
    name: 'ExitPlanMode',
    label: 'ExitPlanMode',
    description: 'Present the final plan to the user for approval before exiting plan mode.',
    parameters: unsafe({
      type: 'object',
      properties: {
        plan: { type: 'string', description: 'Execution plan markdown' },
      },
      required: ['plan'],
    }),
    execute: async (): Promise<AgentToolResult<undefined>> => ({
      content: [{ type: 'text', text: 'Plan approved by user. Proceeding with execution.' }],
      details: undefined,
    }),
  };

  const enterPlanMode: AgentTool<any> = {
    name: 'EnterPlanMode',
    label: 'EnterPlanMode',
    description: 'Switch the current turn into read-only planning mode.',
    parameters: unsafe({ type: 'object', properties: {} }),
    execute: async (): Promise<AgentToolResult<undefined>> => {
      opts.onEnterPlanMode?.();
      return {
        content: [{ type: 'text', text: 'Entered plan mode.' }],
        details: undefined,
      };
    },
  };

  const todoWrite: AgentTool<any> = {
    name: 'TodoWrite',
    label: 'TodoWrite',
    description: 'Update the structured turn task checklist directly.',
    parameters: unsafe({
      type: 'object',
      properties: {
        todos: {
          type: 'array',
          items: {
            type: 'object',
            properties: {
              content: { type: 'string' },
              status: { type: 'string', enum: ['pending', 'in_progress', 'completed'] },
              activeForm: { type: 'string' },
            },
            required: ['content', 'status'],
          },
        },
      },
      required: ['todos'],
    }),
    execute: async (_id, params: { todos: TodoSnapshotItem[] }): Promise<AgentToolResult<undefined>> => {
      const normalized: TodoSnapshotItem[] = Array.isArray(params?.todos)
        ? params.todos.map((t) => ({
            content: String(t.content ?? ''),
            status: String(t.status ?? 'pending'),
            ...(t.activeForm ? { activeForm: String(t.activeForm) } : {}),
          }))
        : [];
      opts.emitTodoUpdate(normalized);
      return {
        content: [{ type: 'text', text: `Updated ${normalized.length} task(s).` }],
        details: undefined,
      };
    },
  };

  const skillTool: AgentTool<any> = {
    name: 'Skill',
    label: 'Skill',
    description: 'Load a runtime skill manual (SKILL.md) by name.',
    parameters: unsafe({
      type: 'object',
      properties: {
        skill: { type: 'string', description: 'Skill directory name' },
        name: { type: 'string', description: 'Alias for skill name' },
      },
    }),
    execute: async (_id, params: { skill?: string; name?: string }): Promise<AgentToolResult<undefined>> => {
      const rawName = skillNameFromInput(params);
      if (!rawName || !/^[a-zA-Z0-9_-][a-zA-Z0-9._-]*$/.test(rawName) || rawName.includes('..')) {
        return { content: [{ type: 'text', text: `ERROR: invalid skill name: ${rawName}` }], details: undefined, isError: true };
      }
      if (!isSkillEnabled(rawName, opts.enabledSkills)) {
        return {
          content: [{ type: 'text', text: `ERROR: skill "${rawName}" is not enabled for this session` }],
          details: undefined,
          isError: true,
        };
      }
      try {
        const loc = resolveConfined(skillsRoot, `${rawName}/SKILL.md`);
        if (!existsSync(loc.realAbs)) {
          return { content: [{ type: 'text', text: `ERROR: skill not found: ${rawName}` }], details: undefined, isError: true };
        }
        const md = await readFile(loc.realAbs, 'utf8');
        return { content: [{ type: 'text', text: md }], details: undefined };
      } catch (err) {
        return {
          content: [{ type: 'text', text: `ERROR: ${err instanceof Error ? err.message : String(err)}` }],
          details: undefined,
          isError: true,
        };
      }
    },
  };

  return [askUserQuestion, exitPlanMode, enterPlanMode, todoWrite, skillTool];
}

// Bash 高危/变更命令拦截（由 sh-syntax AST 分类器驱动）与写文件工具流式 JSON 增量解析
import {
  classifyBashCommand,
  classifyShellCommand,
  detectHostK8sBypassViaAst,
  warmupBashAstParser,
  type BashClassification,
  type BashClassifyOptions,
  type BashGuardDecision,
  type ShellClassifyOptions,
  type ShellGuardDecision,
  type ShellInspectionReport,
  type ShellRiskTier,
  type ShellTarget,
} from './plugins/bash-ast-guard/index.ts';

export {
  classifyBashCommand,
  classifyShellCommand,
  warmupBashAstParser,
  type BashClassification,
  type BashClassifyOptions,
  type BashGuardDecision,
  type ShellClassifyOptions,
  type ShellGuardDecision,
  type ShellInspectionReport,
  type ShellRiskTier,
  type ShellTarget,
};

/**
 * 检测宿主机命令是否执行 K8s 变更（mutating kubectl/helm）或读取宿主机高权限 kubeconfig（/etc/kubernetes/(super-)?admin.conf）。
 * 命中时返回简洁风险提示文案（不阻断执行），否则返回 null。
 */
export function detectHostK8sBypassCommand(rawCmd: string): string | null {
  return detectHostK8sBypassViaAst(rawCmd);
}

// isDestructiveOrMutatingBash 判定 Bash 命令是否包含集群变更、容器操作、系统/文件破坏性命令或无法静态解析的动态命令。
// 命中时在 auto 模式下返回 permissionDecision: 'ask'，交由前端 McpToolDecisionCard 人工确认。
export function isDestructiveOrMutatingBash(rawCmd: string): boolean {
  return classifyBashCommand(rawCmd).mutating;
}

// ===== 写文件工具流式 JSON 增量解析（供右侧文件面板实时流式预览，规避落盘前 HTTP 404）=====
export function extractAllPartialJsonStrings(buf: string, key: string): Array<{ value: string; complete: boolean }> {
  const re = new RegExp(`(?:^|[{,]\\s*)"${key}"\\s*:\\s*"`, 'g');
  const results: Array<{ value: string; complete: boolean }> = [];
  let m: RegExpExecArray | null;
  while ((m = re.exec(buf)) !== null) {
    let i = m.index + m[0].length;
    let out = '';
    let complete = false;
    while (i < buf.length) {
      const ch = buf[i];
      if (ch === '"') {
        complete = true;
        i++;
        break;
      }
      if (ch === '\\') {
        if (i + 1 >= buf.length) break;
        const next = buf[i + 1];
        if (next === 'n') out += '\n';
        else if (next === 'r') out += '\r';
        else if (next === 't') out += '\t';
        else if (next === '"') out += '"';
        else if (next === '\\') out += '\\';
        else if (next === '/') out += '/';
        else if (next === 'b') out += '\b';
        else if (next === 'f') out += '\f';
        else if (next === 'u') {
          if (i + 5 >= buf.length) break;
          const hex = buf.slice(i + 2, i + 6);
          const code = Number.parseInt(hex, 16);
          if (!Number.isNaN(code)) out += String.fromCharCode(code);
          i += 6;
          continue;
        } else {
          out += next;
        }
        i += 2;
        continue;
      }
      out += ch;
      i++;
    }
    results.push({ value: out, complete });
    re.lastIndex = i;
    if (!complete) break;
  }
  return results;
}

export function extractPartialJsonString(buf: string, key: string): { value: string; complete: boolean } | undefined {
  return extractAllPartialJsonStrings(buf, key)[0];
}

export function extractPartialWriteFields(jsonBuf: string): {
  filePath?: string;
  content?: string;
  oldString?: string;
  newString?: string;
} {
  const fp = extractPartialJsonString(jsonBuf, 'file_path') ?? extractPartialJsonString(jsonBuf, 'notebook_path');
  const content = extractPartialJsonString(jsonBuf, 'content') ?? extractPartialJsonString(jsonBuf, 'new_source');
  const oldStrings = extractAllPartialJsonStrings(jsonBuf, 'old_string');
  const newStrings = extractAllPartialJsonStrings(jsonBuf, 'new_string');
  return {
    filePath: fp?.complete ? fp.value : undefined,
    content: content?.value,
    oldString: oldStrings.length > 0 ? oldStrings.map((s) => s.value).join('\n\n---\n\n') : undefined,
    newString: newStrings.length > 0 ? newStrings.map((s) => s.value).join('\n\n---\n\n') : undefined,
  };
}

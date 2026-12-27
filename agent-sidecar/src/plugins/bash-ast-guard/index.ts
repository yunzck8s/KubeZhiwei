export {
  MAX_AST_DEPTH,
  MAX_BASH_INPUT_BYTES,
  MAX_PARSE_MS,
  MAX_WRAPPER_DEPTH,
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
} from './astClassifier.ts';
export { bashAstGuardManifest, type BashAstGuardManifest } from './manifest.ts';

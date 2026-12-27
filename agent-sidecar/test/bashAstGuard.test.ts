import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import {
  bashAstGuardManifest,
  classifyBashCommand,
  classifyShellCommand,
  detectHostK8sBypassViaAst,
  warmupBashAstParser,
} from '../src/plugins/bash-ast-guard/index.ts';
import { detectHostK8sBypassCommand, isDestructiveOrMutatingBash } from '../src/bashGuard.ts';
import { checkBashCommand } from '../src/chatScope.ts';
import { runDirectShellTurn } from '../src/directShell.ts';
import type { SseEvent } from '../src/harness/types.ts';

test('bashAstGuardManifest conforms to v2 PluginManifest shape and warmup is idempotent', () => {
  warmupBashAstParser();
  warmupBashAstParser();
  assert.equal(bashAstGuardManifest.id, 'bash-ast-guard');
  assert.equal(bashAstGuardManifest.apiVersion, 1);
  assert.deepEqual(bashAstGuardManifest.capabilities, ['tool.guard.bash']);
  assert.equal(bashAstGuardManifest.enabledByDefault, true);
});

test('AST classifier fixes hyphenated flag value bypasses and triggers hostK8sBypass', () => {
  const cases = [
    'kubectl -n kube-system delete pod foo',
    'kubectl --namespace my-app scale deploy web --replicas=0',
    'helm -n my-ns uninstall app',
  ];
  for (const cmd of cases) {
    const cls = classifyBashCommand(cmd);
    assert.equal(cls.decision, 'require_once', `expected require_once: ${cmd}`);
    assert.equal(cls.mutating, true, `expected mutating: ${cmd}`);
    assert.ok(cls.hostK8sBypass && cls.hostK8sBypass.includes('kubectl/helm'), `expected bypass warning: ${cmd}`);
    assert.ok(detectHostK8sBypassCommand(cmd));
    assert.ok(detectHostK8sBypassViaAst(cmd));
    assert.equal(isDestructiveOrMutatingBash(cmd), true);
  }

  const systemctl = classifyBashCommand('systemctl --host my-node restart nginx');
  assert.equal(systemctl.decision, 'require_once');
  assert.equal(systemctl.mutating, true);
  assert.equal(systemctl.hostK8sBypass, null);
});

test('AST classifier hard-blocks catastrophic wipes and obfuscated secret exfiltration', () => {
  const denied = [
    'rm -rf -- /',
    'rm -rf /*',
    "cat /var/run/secrets/kubernetes.''io/serviceaccount/token",
    'cat /proc/self/environ',
    'echo $SIDECAR_TOKEN',
    'sudo -u root sh -c "rm -rf -- /"',
    'echo "$(cat /var/run/secrets/kubernetes.\'\'io/serviceaccount/token)"',
    'dd if=/dev/zero of=/dev/sda bs=1M',
    'mkfs.ext4 /dev/sdb1',
    ':(){ :|:& };:',
  ];
  for (const cmd of denied) {
    const cls = classifyBashCommand(cmd);
    assert.equal(cls.decision, 'deny', `expected deny: ${cmd} (got ${cls.decision})`);
    assert.equal(cls.hardBlocked, true, `expected hardBlocked: ${cmd}`);
    assert.equal(cls.mutating, true, `expected mutating: ${cmd}`);
    assert.equal(checkBashCommand(cmd).allowed, false, `checkBashCommand must deny: ${cmd}`);
  }
});

test('AST classifier detects interpreters, mutating HTTP/fs/git, escapes, and wrappers', () => {
  const mutating = [
    'python3 -c "import os; print(1)"',
    'node -e "console.log(1)"',
    'perl -e "print 1"',
    'ruby -e "puts 1"',
    'curl -X DELETE http://localhost:8080/items/1',
    'curl -X PUT http://localhost:8080/items/1',
    'curl -X POST http://localhost:8080/items',
    'curl --request=POST http://localhost:8080/items',
    'curl -d "a=1" http://localhost:8080/items',
    'find . -name "*.tmp" -delete',
    'find . -name "*.tmp" -exec rm -rf {} +',
    'rsync --delete src/ dst/',
    'git checkout -- .',
    'git reset --hard HEAD~1',
    '\\rm -rf ./x',
    'command rm -rf ./x',
    "$'\\x72m' -rf ./x",
    'env FOO=bar rm -rf ./x',
    'nohup kubectl -n prod delete pod api-0',
    'timeout 10 helm -n prod uninstall web',
    'xargs kubectl delete pod',
    'sh -c "kubectl delete pod x"',
    'bash -lc "helm uninstall prod"',
    'eval "rm -rf ./x"',
    'ls <(kubectl delete pod x)',
    'echo $(rm -rf ./x)',
    'echo hi >> /tmp/out.txt',
    'echo hi > /tmp/out.txt',
    'VAR=$(( $(rm -rf ./x) ))',
    '[[ $(kubectl delete pod x) == "ok" ]]',
  ];
  for (const cmd of mutating) {
    const cls = classifyBashCommand(cmd);
    assert.equal(cls.decision, 'require_once', `expected require_once: ${cmd} (got ${cls.decision})`);
    assert.equal(cls.mutating, true, `expected mutating: ${cmd}`);
  }
});

test('AST classifier eliminates quoted false positives and allows safe readonly commands', () => {
  const readonly = [
    'grep "kubectl delete" audit.log',
    'echo "helm uninstall prod"',
    "grep 'rm -rf /' README.md",
    'echo "a > b" | grep a',
    'kubectl -n kube-system get pods -o wide',
    'kubectl -n prod rollout status deploy/api',
    'kubectl -n prod rollout history deploy/api',
    'helm -n my-ns list',
    'systemctl --host my-node status nginx',
    'curl -s http://localhost:8080/health -o /dev/null',
    'cat /var/log/syslog 2>/dev/null',
    'git status && git log -n 5',
    'find . -name "*.log" -exec ls -l {} \\;',
    'command -v kubectl',
  ];
  for (const cmd of readonly) {
    const cls = classifyBashCommand(cmd);
    assert.equal(cls.decision, 'readonly', `expected readonly: ${cmd} (got ${cls.decision}: ${cls.reason})`);
    assert.equal(cls.mutating, false, `expected mutating=false: ${cmd}`);
    assert.equal(cls.hostK8sBypass, null, `expected null hostK8sBypass: ${cmd}`);
  }
});

test('AST classifier fails closed to unknown on parse errors, dynamic commands, byte cap, and depth cap', () => {
  const unknowns = [
    '$cmd arg',
    'kubectl $action pods',
    'sh -c "$script"',
    'eval "$user_input"',
    'echo "$(unterminated',
    'echo hi > $out',
  ];
  for (const cmd of unknowns) {
    const cls = classifyBashCommand(cmd);
    assert.equal(cls.decision, 'unknown', `expected unknown: ${cmd} (got ${cls.decision})`);
    assert.equal(cls.mutating, true, `expected mutating=true: ${cmd}`);
    assert.equal(cls.hardBlocked, false);
  }

  const oversized = classifyBashCommand('echo ' + 'a'.repeat(70_000));
  assert.equal(oversized.decision, 'unknown');
  assert.match(oversized.reason ?? '', /字节/);

  const deepNested = classifyBashCommand('( '.repeat(40) + 'echo ok' + ' )'.repeat(40));
  assert.equal(deepNested.decision, 'unknown');
  assert.match(deepNested.reason ?? '', /深度/);
});

test('directShell fails closed when require_once or unknown lacks confirmFn, and runs when confirmed', async () => {
  const noConfirmEvents: SseEvent[] = [];
  const noConfirmAudits: Array<Record<string, unknown>> = [];
  let spawned = false;
  await runDirectShellTurn(
    {
      session_id: 's-ds-1',
      sdk_session_id: 'pi:ds-1',
      message: '! kubectl -n kube-system delete pod foo',
      execution_scope: { allow_platform_shell: true },
    },
    (e) => noConfirmEvents.push(e),
    new AbortController().signal,
    {
      auditFn: (_sid, fields) => noConfirmAudits.push(fields),
      spawnFn: (() => {
        spawned = true;
        throw new Error('must not spawn without confirmFn');
      }) as any,
    },
  );
  assert.equal(spawned, false);
  assert.equal(noConfirmEvents.at(-1)?.event, 'error');
  assert.equal((noConfirmEvents.at(-1)?.data as { code: string }).code, 'confirmation_required');
  assert.equal(noConfirmAudits.length, 1);
  assert.equal(noConfirmAudits[0].decision, 'deny');

  // Dynamic unknown command also fails closed without confirmFn
  const unkEvents: SseEvent[] = [];
  await runDirectShellTurn(
    {
      session_id: 's-ds-2',
      sdk_session_id: 'pi:ds-2',
      message: '! $dynamic_cmd',
      execution_scope: { allow_platform_shell: true },
    },
    (e) => unkEvents.push(e),
    new AbortController().signal,
    { auditFn: () => {} },
  );
  assert.equal(unkEvents.at(-1)?.event, 'error');
  assert.equal((unkEvents.at(-1)?.data as { code: string }).code, 'confirmation_required');

  // Rejected confirmation cancels execution with audit
  const rejEvents: SseEvent[] = [];
  const rejAudits: Array<Record<string, unknown>> = [];
  await runDirectShellTurn(
    {
      session_id: 's-ds-3',
      sdk_session_id: 'pi:ds-3',
      message: '! rm -rf ./temp',
      execution_scope: { allow_platform_shell: true },
    },
    (e) => rejEvents.push(e),
    new AbortController().signal,
    {
      confirmFn: async () => false,
      auditFn: (_sid, fields) => rejAudits.push(fields),
    },
  );
  assert.equal(rejEvents.at(-1)?.event, 'error');
  assert.equal((rejEvents.at(-1)?.data as { code: string }).code, 'permission_denied');
  assert.equal(rejAudits[0].decision, 'deny');

  // Rejected/throwing confirmFn promise fails closed with audit + SSE error (never unhandled)
  const throwEvents: SseEvent[] = [];
  const throwAudits: Array<Record<string, unknown>> = [];
  await runDirectShellTurn(
    {
      session_id: 's-ds-4',
      sdk_session_id: 'pi:ds-4',
      message: '! rm -rf ./temp',
      execution_scope: { allow_platform_shell: true },
    },
    (e) => throwEvents.push(e),
    new AbortController().signal,
    {
      confirmFn: async () => {
        throw new Error('confirm channel disconnected');
      },
      auditFn: (_sid, fields) => throwAudits.push(fields),
    },
  );
  assert.equal(throwEvents.at(-1)?.event, 'error');
  assert.equal((throwEvents.at(-1)?.data as { code: string }).code, 'permission_denied');
  assert.equal(throwAudits[0].decision, 'deny');
  assert.match(String(throwAudits[0].reason ?? ''), /确认通道异常/);
});

test('AST classifier blocks verifier-reported bypasses (shell flags/stdin/heredoc, C-loop/case/paramexp, env -S, wget -O, /run/secrets)', () => {
  // Hard-blocks (deny)
  const denied = [
    'sh -o errexit -c "rm -rf /"',
    'sh -eu -o pipefail -c "rm -rf -- /"',
    'bash -s <<< "rm -rf /"',
    'sh << EOF\nrm -rf /\nEOF',
    'cat << EOF\n$(rm -rf /)\nEOF',
    'cat << EOF\n$SIDECAR_TOKEN\nEOF',
    'env -S "rm -rf /"',
    'cat /run/secrets/kubernetes.io/serviceaccount/token',
    "cat /run/secrets/kubernetes.''io/serviceaccount/token",
  ];
  for (const cmd of denied) {
    const cls = classifyBashCommand(cmd);
    assert.equal(cls.decision, 'deny', `expected deny: ${JSON.stringify(cmd)} (got ${cls.decision}: ${cls.reason})`);
    assert.equal(cls.hardBlocked, true);
    assert.equal(cls.mutating, true);
  }

  // Per-call approval (require_once)
  const requireOnce = [
    'sh -eu -o pipefail -c "kubectl delete pod x"',
    'bash ./evil.sh',
    'source ./evil.sh',
    '. ./evil.sh',
    'for ((i=0; i<$(rm -rf ./x); i++)); do echo $i; done',
    'case x in $(rm -rf ./x)) echo hi;; esac',
    'echo ${a[$(rm -rf ./x)]}',
    'echo ${a:$(rm -rf ./x):1}',
    'env -S "rm -rf ./x"',
    'wget -O/tmp/out http://example.com/a',
    'wget --output-document=/tmp/out http://example.com/a',
    'bash -s <<< "kubectl delete pod x"',
  ];
  for (const cmd of requireOnce) {
    const cls = classifyBashCommand(cmd);
    assert.equal(cls.decision, 'require_once', `expected require_once: ${JSON.stringify(cmd)} (got ${cls.decision}: ${cls.reason})`);
    assert.equal(cls.mutating, true);
  }

  // Piped stdin to shell fails closed as unknown
  for (const cmd of ['echo "rm -rf /" | bash', 'echo "kubectl delete pod x" | sh']) {
    const cls = classifyBashCommand(cmd);
    assert.equal(cls.decision, 'unknown', `expected unknown: ${JSON.stringify(cmd)} (got ${cls.decision})`);
    assert.equal(cls.mutating, true);
    assert.equal(cls.hardBlocked, false);
  }
});

test('Shared golden fixture testdata/shell_guard_cases.json passes 100% identically in sh-syntax AST guard', () => {
  const fixturePath = new URL('../../testdata/shell_guard_cases.json', import.meta.url);
  const raw = JSON.parse(readFileSync(fixturePath, 'utf8')) as {
    schema_version: number;
    cases: Array<{
      id: string;
      description: string;
      command: string;
      target: 'host_exec' | 'local_bash';
      is_super_admin: boolean;
      allow_all_namespaces: boolean;
      expected_tier: 0 | 1 | 2 | 3;
      expected_decision: 'allow' | 'ask' | 'deny';
      expected_hard_blocked: boolean;
      expected_host_k8s_bypass: boolean;
    }>;
  };
  assert.equal(raw.schema_version, 1);
  assert.equal(raw.cases.length, 146, `expected 146 golden cases, got ${raw.cases.length}`);

  const ids = new Set<string>();
  for (const tc of raw.cases) {
    assert.equal(ids.has(tc.id), false, `duplicate golden case id: ${tc.id}`);
    ids.add(tc.id);
    const report = classifyShellCommand(tc.command, {
      target: tc.target,
      isSuperAdmin: tc.is_super_admin,
      allowAllNamespaces: tc.allow_all_namespaces,
    });
    assert.equal(
      report.tier,
      tc.expected_tier,
      `[${tc.id}] ${tc.description}: expected tier=${tc.expected_tier}, got ${report.tier} (reason: ${report.reason})`,
    );
    assert.equal(
      report.decision,
      tc.expected_decision,
      `[${tc.id}] expected decision=${tc.expected_decision}, got ${report.decision}`,
    );
    assert.equal(
      report.hardBlocked,
      tc.expected_hard_blocked,
      `[${tc.id}] expected hardBlocked=${tc.expected_hard_blocked}, got ${report.hardBlocked}`,
    );
    assert.equal(
      report.hostK8sBypass,
      tc.expected_host_k8s_bypass,
      `[${tc.id}] expected hostK8sBypass=${tc.expected_host_k8s_bypass}, got ${report.hostK8sBypass}`,
    );
    assert.ok(report.astSummary.includes(`tier=${tc.expected_tier}`), `[${tc.id}] astSummary must include tier`);
  }
});

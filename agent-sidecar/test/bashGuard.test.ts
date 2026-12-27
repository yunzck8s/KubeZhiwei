import test from 'node:test';
import assert from 'node:assert/strict';
import {
  extractAllPartialJsonStrings,
  extractPartialWriteFields,
  isDestructiveOrMutatingBash,
} from '../src/bashGuard.ts';

test('isDestructiveOrMutatingBash allows readonly inspection commands', () => {
  const readonlyCmds = [
    '',
    'kubectl get pods -A',
    'kubectl -n prod get deploy api -o yaml',
    'kubectl rollout status deploy/app -n prod',
    'kubectl rollout history deploy/app -n prod',
    'crictl ps',
    'systemctl status kubelet',
    'iptables -L -n -v',
    'nft list ruleset',
    'cat /var/log/messages 2>/dev/null',
    'echo "a > b" | grep a',
    'grep "kubectl delete" audit.log',
    'echo "helm uninstall prod"',
  ];
  for (const cmd of readonlyCmds) {
    assert.equal(isDestructiveOrMutatingBash(cmd), false, `expected readonly allowed: ${cmd}`);
  }
});

test('isDestructiveOrMutatingBash blocks mutating or destructive commands', () => {
  const mutatingCmds = [
    'kubectl delete pod x -n prod',
    'kubectl rollout restart deploy/app -n prod',
    'helm upgrade rel ./chart',
    'docker rm -f c1',
    'systemctl restart containerd',
    'service nginx reload',
    'iptables -F',
    'nft add table inet filter',
    "sed -i 's/a/b/' /tmp/f",
    'sysctl -w net.ipv4.ip_forward=1',
    'sudo rm -rf /tmp/x',
    'echo hi > /tmp/out.txt',
    'git push origin main',
    'git reset --hard HEAD~1',
    'python3 -c "print(1 + 2)"',
  ];
  for (const cmd of mutatingCmds) {
    assert.equal(isDestructiveOrMutatingBash(cmd), true, `expected mutating blocked: ${cmd}`);
  }
});

test('extractPartialWriteFields parses incomplete and escaped streaming JSON tool arguments', () => {
  const incompleteWrite = '{"file_path": "/tmp/rep.md", "content": "# 诊断\\n\\u4e2d\\u6587';
  const parsedIncomplete = extractPartialWriteFields(incompleteWrite);
  assert.equal(parsedIncomplete.filePath, '/tmp/rep.md');
  assert.equal(parsedIncomplete.content, '# 诊断\n中文');

  const partialPath = '{"file_path": "/tmp/partial';
  assert.equal(extractPartialWriteFields(partialPath).filePath, undefined);

  const editStream = '{"file_path":"/a.ts","edits":[{"old_string":"a","new_string":"b"},{"old_string":"c","new_string":"d"}]}';
  const parsedEdit = extractPartialWriteFields(editStream);
  assert.equal(parsedEdit.filePath, '/a.ts');
  assert.equal(parsedEdit.oldString, 'a\n\n---\n\nc');
  assert.equal(parsedEdit.newString, 'b\n\n---\n\nd');

  assert.equal(extractAllPartialJsonStrings(editStream, 'old_string').length, 2);
});

import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';

test('Pi runtime has no Claude Agent SDK or bundled platform CLI in its dependency graph', () => {
  const lock = JSON.parse(readFileSync(new URL('../package-lock.json', import.meta.url), 'utf8'));
  const { packages } = lock;
  for (const path of Object.keys(packages)) {
    assert.doesNotMatch(path, /node_modules\/@anthropic-ai\/claude-agent-sdk(?:-|$)/);
  }
  for (const name of ['pi-agent-core', 'pi-ai', 'pi-schema']) {
    const id = '@earendil-works/' + name;
    assert.ok(packages[''].dependencies[id], id);
    assert.ok(packages['node_modules/' + id], id);
  }
  assert.ok(packages['node_modules/@anthropic-ai/sdk'], 'Pi Anthropic transport remains available');
});

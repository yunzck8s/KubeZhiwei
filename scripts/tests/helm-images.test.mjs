import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import {
  extractAllOfflineArchiveImages,
  extractAppArchiveImages,
  extractMiddlewareImages,
  extractMiddlewareMetadata,
  formatChartImage,
  parseImageFromChartValues,
} from '../helm-images.mjs';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, '..', '..');

test('extractMiddlewareImages reads pinned postgres, valkey, and rustfs subchart images', () => {
  const items = extractMiddlewareImages({ repoRoot });
  assert.deepEqual(
    items.map((x) => ({ chart: x.chart, source: x.source, target: x.target })),
    [
      { chart: 'postgresql', source: 'postgres:18-alpine', target: 'postgres:18-alpine' },
      { chart: 'valkey', source: 'valkey/valkey:9.1.4-alpine', target: 'valkey/valkey:9.1.4-alpine' },
      { chart: 'rustfs', source: 'rustfs/rustfs:1.0.6', target: 'rustfs/rustfs:1.0.6' },
    ],
  );
});

test('extractMiddlewareImages applies registry prefix matching subchart helper behavior', () => {
  const items = extractMiddlewareImages({ repoRoot, registry: 'ghcr.io/yunzck8s/' });
  assert.deepEqual(
    items.map((x) => x.target),
    [
      'ghcr.io/yunzck8s/postgres:18-alpine',
      'ghcr.io/yunzck8s/valkey/valkey:9.1.4-alpine',
      'ghcr.io/yunzck8s/rustfs/rustfs:1.0.6',
    ],
  );
});

test('subchart middleware image tags match deploy/docker-compose.ha.yaml', () => {
  const compose = fs.readFileSync(path.join(repoRoot, 'deploy', 'docker-compose.ha.yaml'), 'utf8');
  for (const item of extractMiddlewareImages({ repoRoot })) {
    assert.ok(compose.includes(`image: ${item.source}`), `docker-compose.ha.yaml must use ${item.source} for ${item.chart}`);
  }
});

test('parseImageFromChartValues handles optional registry and inline comments', () => {
  const parsed = parseImageFromChartValues(`
image:
  registry: "ghcr.io/"
  repository: "org/app" # repo comment
  tag: 1.2.3
`);
  assert.equal(formatChartImage(parsed), 'ghcr.io/org/app:1.2.3');
});


test('extractAppArchiveImages & extractAllOfflineArchiveImages stay locked to build-images scripts and Chart.yaml', () => {
  const app = extractAppArchiveImages({ repoRoot });
  assert.deepEqual(app, [
    { component: 'server', image: 'ghcr.io/yunzck8s/kubea:3.0.0' },
    { component: 'sidecar', image: 'ghcr.io/yunzck8s/kubea-agent-sidecar:3.0.0' },
  ]);

  const allCustom = extractAllOfflineArchiveImages({
    repoRoot,
    registry: 'registry.example.com:5000/ops/',
    tag: '3.0.0.9',
  });
  assert.deepEqual(allCustom, [
    'registry.example.com:5000/ops/kubea:3.0.0.9',
    'registry.example.com:5000/ops/kubea-agent-sidecar:3.0.0.9',
    'registry.example.com:5000/ops/postgres:18-alpine',
    'registry.example.com:5000/ops/valkey/valkey:9.1.4-alpine',
    'registry.example.com:5000/ops/rustfs/rustfs:1.0.6',
  ]);
});

test('extractMiddlewareMetadata returns structured chart, repository, tag, source, target fields', () => {
  const metaDefault = extractMiddlewareMetadata({ repoRoot });
  assert.deepEqual(metaDefault, [
    {
      chart: 'postgresql',
      repository: 'postgres',
      tag: '18-alpine',
      source: 'postgres:18-alpine',
      target: 'postgres:18-alpine',
    },
    {
      chart: 'valkey',
      repository: 'valkey/valkey',
      tag: '9.1.4-alpine',
      source: 'valkey/valkey:9.1.4-alpine',
      target: 'valkey/valkey:9.1.4-alpine',
    },
    {
      chart: 'rustfs',
      repository: 'rustfs/rustfs',
      tag: '1.0.6',
      source: 'rustfs/rustfs:1.0.6',
      target: 'rustfs/rustfs:1.0.6',
    },
  ]);

  const metaWithReg = extractMiddlewareMetadata({ repoRoot, registry: 'ghcr.io/yunzck8s/' });
  assert.deepEqual(metaWithReg, [
    {
      chart: 'postgresql',
      repository: 'postgres',
      tag: '18-alpine',
      source: 'postgres:18-alpine',
      target: 'ghcr.io/yunzck8s/postgres:18-alpine',
    },
    {
      chart: 'valkey',
      repository: 'valkey/valkey',
      tag: '9.1.4-alpine',
      source: 'valkey/valkey:9.1.4-alpine',
      target: 'ghcr.io/yunzck8s/valkey/valkey:9.1.4-alpine',
    },
    {
      chart: 'rustfs',
      repository: 'rustfs/rustfs',
      tag: '1.0.6',
      source: 'rustfs/rustfs:1.0.6',
      target: 'ghcr.io/yunzck8s/rustfs/rustfs:1.0.6',
    },
  ]);
});

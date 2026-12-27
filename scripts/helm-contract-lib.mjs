import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
export const repoRoot = path.resolve(__dirname, '..');
export const chartDir = 'deploy/helm/kubea';
export const standaloneFile = `${chartDir}/examples/values-standalone.yaml`;

const require = createRequire(import.meta.url);
let cachedJsYaml = null;
let jsYamlChecked = false;
const renderedYamlChunks = [];

function getJsYaml() {
  if (!jsYamlChecked) {
    jsYamlChecked = true;
    try {
      cachedJsYaml = require(path.join(repoRoot, 'web', 'node_modules', 'js-yaml', 'dist', 'js-yaml.cjs.js'));
    } catch {
      cachedJsYaml = null;
    }
  }
  return cachedJsYaml;
}

export function renderHelm(extraArgs = [], releaseName = 'kubea') {
  const hasNs = extraArgs.some((a) => a === '-n' || a === '--namespace' || a.startsWith('--namespace='));
  const nsArgs = hasNs ? [] : ['-n', 'default'];
  const yamlText = execFileSync('helm', ['template', releaseName, chartDir, ...nsArgs, ...extraArgs], {
    cwd: repoRoot,
    encoding: 'utf8',
    maxBuffer: 12 * 1024 * 1024,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  renderedYamlChunks.push(yamlText);
  return yamlText;
}

function parseObjsViaGoFallback(yamlText) {
  const jsonOut = execFileSync('go', ['run', './scripts/helmschema', '--dump-json'], {
    cwd: repoRoot,
    input: yamlText,
    encoding: 'utf8',
    maxBuffer: 24 * 1024 * 1024,
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  const parsed = JSON.parse(jsonOut);
  return Array.isArray(parsed) ? parsed : [];
}

export function parseDocs(yamlText) {
  const jsYaml = getJsYaml();
  const rawDocs = yamlText
    .split(/^---\s*$/m)
    .map((raw) => raw.trim())
    .filter((raw) => raw.length > 0 && /^kind:\s*\S+/m.test(raw));

  let fallbackObjs = null;
  if (!jsYaml) {
    fallbackObjs = parseObjsViaGoFallback(yamlText);
  }

  return rawDocs.map((raw, idx) => {
    const obj = jsYaml ? jsYaml.load(raw) : fallbackObjs[idx] || {};
    const kind = typeof obj?.kind === 'string' ? obj.kind : (raw.match(/^kind:\s*([^\s#]+)/m)?.[1] ?? '');
    const metaName = typeof obj?.metadata?.name === 'string' ? obj.metadata.name : '';
    const nameMatch = raw.match(/^metadata:\r?\n(?:[ \t]+.*\r?\n)*?[ \t]+name:\s*([^\s#]+)/m);
    const name = metaName || (nameMatch ? nameMatch[1].replace(/^["']|["']$/g, '') : '');
    return { kind, name, raw, obj };
  });
}

export function findDoc(docs, kind, name) {
  return docs.find((d) => d.kind === kind && (name === undefined || d.name === name));
}

export function findAllDocs(docs, kind) {
  return docs.filter((d) => d.kind === kind);
}

export function extractSecretDataMap(secretRaw) {
  const m = secretRaw.match(/^data:\r?\n([\s\S]*)$/m);
  if (!m) return {};
  const out = {};
  for (const line of m[1].split(/\r?\n/)) {
    const kv = line.match(/^  ([A-Za-z0-9_.-]+):\s*(.+)$/);
    if (kv) {
      out[kv[1]] = Buffer.from(kv[2].trim().replace(/^["']|["']$/g, ''), 'base64').toString('utf8');
    }
  }
  return out;
}

export function extractConfigSection(configMapRaw, key) {
  const marker = new RegExp(`^  ${key}: \\|\\r?\\n`, 'm');
  const match = marker.exec(configMapRaw);
  assert.ok(match, `ConfigMap missing key ${key}`);
  const start = match.index + match[0].length;
  const rest = configMapRaw.slice(start);
  const nextKey = rest.search(/^  [a-zA-Z0-9_.-]+:\s*\|/m);
  return nextKey === -1 ? rest : rest.slice(0, nextKey);
}

export function extractContainerNames(deployRaw) {
  const match = deployRaw.match(/^      containers:\r?\n([\s\S]*?)^      volumes:/m);
  assert.ok(match, 'Workload missing containers/volumes block');
  return [...match[1].matchAll(/^        - name:\s*(\S+)/gm)].map((m) => m[1]);
}

export function extractEnvBlock(raw, envName) {
  const re = new RegExp(
    `- name:\\s*${envName}\\r?\\n(?:\\s+.*\\r?\\n)*?(?=\\s+- name:|\\s+(?:envFrom|ports|lifecycle|livenessProbe|readinessProbe|volumeMounts):)`,
    'm',
  );
  const m = raw.match(re);
  return m ? m[0] : '';
}

function assertLabelSelectorShape(selector, contextLabel) {
  assert.ok(selector && typeof selector === 'object' && !Array.isArray(selector), `${contextLabel}: labelSelector must be an object`);
  const keys = Object.keys(selector);
  for (const k of keys) {
    assert.ok(k === 'matchLabels' || k === 'matchExpressions', `${contextLabel}: unexpected labelSelector key '${k}'`);
  }
  const hasMatchLabels = selector.matchLabels && typeof selector.matchLabels === 'object' && Object.keys(selector.matchLabels).length > 0;
  const hasMatchExprs = Array.isArray(selector.matchExpressions) && selector.matchExpressions.length > 0;
  assert.ok(hasMatchLabels || hasMatchExprs, `${contextLabel}: labelSelector must define non-empty matchLabels or matchExpressions`);
}

function checkExecCmdValkeyCli(execObj, contextLabel) {
  const cmd = execObj?.command;
  if (!Array.isArray(cmd)) return;
  const joined = cmd.map((x) => String(x)).join(' ');
  if (!joined.includes('valkey-cli')) return;
  const hasFlag = cmd.some((part) => String(part) === '-e') || /\bvalkey-cli\b[^\n]*\s-e(?:\s|$)/.test(joined);
  assert.ok(hasFlag, `${contextLabel}: valkey-cli invocation must pass -e so server errors exit non-zero`);
}

export function assertUniversalManifestInvariants(docs, label = 'render') {
  const seen = new Set();
  for (const doc of docs) {
    assert.ok(doc.kind && doc.name, `[${label}] Resource missing kind or metadata.name`);
    assert.ok(doc.name.length <= 63, `[${label}] ${doc.kind}/${doc.name} exceeds 63 chars (${doc.name.length})`);
    if (doc.kind === 'StatefulSet') {
      assert.ok(doc.name.length <= 59, `[${label}] StatefulSet/${doc.name} exceeds 59 chars (${doc.name.length})`);
    }
    const key = `${doc.kind}/${doc.name}`;
    assert.equal(seen.has(key), false, `[${label}] Duplicate resource name: ${key}`);
    seen.add(key);

    const labels = doc.obj?.metadata?.labels || {};
    assert.equal(labels['app.kubernetes.io/part-of'], 'kubea', `[${label}] ${key} missing app.kubernetes.io/part-of=kubea`);

    const appLabelName = labels['app.kubernetes.io/name'];
    const isSubchart =
      /(?:-postgresql|-valkey|-rustfs)(?:-|$)/.test(doc.name) ||
      appLabelName === 'postgresql' ||
      appLabelName === 'valkey' ||
      appLabelName === 'rustfs';
    if (isSubchart) {
      assert.notEqual(labels.app, 'kubea', `[${label}] Subchart ${key} must not set app=kubea`);
      assert.notEqual(appLabelName, 'kubea', `[${label}] Subchart ${key} must not set app.kubernetes.io/name=kubea`);
    }

    const podSpec = doc.obj?.spec?.template?.spec;
    if (podSpec) {
      const anti = podSpec?.affinity?.podAntiAffinity;
      if (anti) {
        for (const pref of anti.preferredDuringSchedulingIgnoredDuringExecution || []) {
          assertLabelSelectorShape(pref?.podAffinityTerm?.labelSelector, `[${label}] ${key} preferred podAntiAffinity`);
        }
        for (const req of anti.requiredDuringSchedulingIgnoredDuringExecution || []) {
          assertLabelSelectorShape(req?.labelSelector, `[${label}] ${key} required podAntiAffinity`);
        }
      }
      for (const c of podSpec.containers || []) {
        for (const probeKey of ['livenessProbe', 'readinessProbe', 'startupProbe']) {
          checkExecCmdValkeyCli(c?.[probeKey]?.exec, `[${label}] ${key}/${c.name}.${probeKey}`);
        }
        checkExecCmdValkeyCli(c?.lifecycle?.preStop?.exec, `[${label}] ${key}/${c.name}.preStop`);
      }
    }
  }
}

export function validateAllRenderedSchemas() {
  if (renderedYamlChunks.length === 0) return;
  const combined = renderedYamlChunks.join('\n---\n');
  const out = execFileSync('go', ['run', './scripts/helmschema'], {
    cwd: repoRoot,
    input: combined,
    encoding: 'utf8',
    maxBuffer: 48 * 1024 * 1024,
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  process.stdout.write(`  ${out.trim()}\n`);
}

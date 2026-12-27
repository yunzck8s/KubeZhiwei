#!/usr/bin/env node
/**
 * Extract pinned middleware image references from deploy/helm/kubea/charts/{postgresql,valkey,rustfs}/values.yaml
 * so offline packaging scripts stay locked to the Helm subcharts.
 */
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const SUBCHARTS = ['postgresql', 'valkey', 'rustfs'];

function stripYamlScalar(raw) {
  let val = String(raw || '').trim();
  const quoteMatch = val.match(/^(["'])(.*)\1(?:\s+#.*)?$/);
  if (quoteMatch) {
    return quoteMatch[2];
  }
  const commentIdx = val.indexOf(' #');
  if (commentIdx !== -1) {
    val = val.slice(0, commentIdx).trim();
  }
  return val;
}

export function parseImageFromChartValues(yamlText) {
  const blockMatch = yamlText.match(/^image:\s*\r?\n((?:[ \t]+.*\r?\n?)*)/m);
  if (!blockMatch) {
    throw new Error('Missing top-level image block in chart values.yaml');
  }
  const fields = { registry: '', repository: '', tag: '' };
  for (const line of blockMatch[1].split(/\r?\n/)) {
    const kv = line.match(/^[ \t]+(registry|repository|tag):\s*(.*)$/);
    if (kv) {
      fields[kv[1]] = stripYamlScalar(kv[2]);
    }
  }
  if (!fields.repository || !fields.tag) {
    throw new Error(`Incomplete image definition (repository=${fields.repository}, tag=${fields.tag})`);
  }
  return fields;
}

export function formatChartImage({ registry = '', repository, tag }) {
  const cleanReg = String(registry || '').trim().replace(/\/+$/, '');
  return cleanReg ? `${cleanReg}/${repository}:${tag}` : `${repository}:${tag}`;
}

export function extractMiddlewareMetadata({ repoRoot, registry = '' } = {}) {
  const root = repoRoot || path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
  const cleanTargetReg = String(registry || '').trim().replace(/\/+$/, '');
  const seen = new Set();
  const items = [];

  for (const chart of SUBCHARTS) {
    const valuesPath = path.join(root, 'deploy', 'helm', 'kubea', 'charts', chart, 'values.yaml');
    const content = fs.readFileSync(valuesPath, 'utf8');
    const img = parseImageFromChartValues(content);
    const source = formatChartImage(img);
    if (seen.has(source)) continue;
    seen.add(source);
    const target = cleanTargetReg ? formatChartImage({ registry: cleanTargetReg, repository: img.repository, tag: img.tag }) : source;
    items.push({
      chart,
      repository: img.repository,
      tag: img.tag,
      source,
      target,
    });
  }
  return items;
}

export function extractMiddlewareImages({ repoRoot, registry = '' } = {}) {
  return extractMiddlewareMetadata({ repoRoot, registry }).map(({ chart, source, target }) => ({
    chart,
    source,
    target,
  }));
}

export function readChartAppVersion(repoRoot) {
  const root = repoRoot || path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
  const chartYaml = fs.readFileSync(path.join(root, 'deploy', 'helm', 'kubea', 'Chart.yaml'), 'utf8');
  const match = chartYaml.match(/^appVersion:\s*(.+)$/m);
  if (!match) {
    throw new Error('Missing appVersion in deploy/helm/kubea/Chart.yaml');
  }
  return stripYamlScalar(match[1]);
}

export function extractAppArchiveImages({ repoRoot, tag = '', registry = '' } = {}) {
  const root = repoRoot || path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
  const shText = fs.readFileSync(path.join(root, 'scripts', 'build-images.sh'), 'utf8');
  const batText = fs.readFileSync(path.join(root, 'scripts', 'build-images.bat'), 'utf8');

  const shRegMatch = shText.match(/^REGISTRY="\$\{IMAGE_REGISTRY:-([^"}]+)\}"/m);
  if (!shRegMatch) {
    throw new Error('scripts/build-images.sh missing REGISTRY="${IMAGE_REGISTRY:-...}"');
  }
  const batRegMatch = batText.match(/^if not defined IMAGE_REGISTRY set "IMAGE_REGISTRY=([^"]+)"/m);
  if (!batRegMatch || batRegMatch[1] !== shRegMatch[1]) {
    throw new Error('scripts/build-images.bat default IMAGE_REGISTRY must match scripts/build-images.sh');
  }
  if (!shText.includes('SERVER_IMG="$REGISTRY/kubea:$TAG"') || !shText.includes('SIDECAR_IMG="$REGISTRY/kubea-agent-sidecar:$TAG"')) {
    throw new Error('scripts/build-images.sh image naming pattern changed unexpectedly');
  }
  if (!batText.includes('SERVER_IMG=%REGISTRY%/kubea:%TAG%') || !batText.includes('SIDECAR_IMG=%REGISTRY%/kubea-agent-sidecar:%TAG%')) {
    throw new Error('scripts/build-images.bat image naming pattern changed unexpectedly');
  }

  const effectiveReg = String(registry || shRegMatch[1]).trim().replace(/\/+$/, '');
  const effectiveTag = String(tag || readChartAppVersion(root)).trim();
  return [
    { component: 'server', image: `${effectiveReg}/kubea:${effectiveTag}` },
    { component: 'sidecar', image: `${effectiveReg}/kubea-agent-sidecar:${effectiveTag}` },
  ];
}

export function extractAllOfflineArchiveImages({ repoRoot, tag = '', registry = '' } = {}) {
  const root = repoRoot || path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
  const effectiveReg = String(registry || 'ghcr.io/yunzck8s').trim().replace(/\/+$/, '');
  const appImages = extractAppArchiveImages({ repoRoot: root, tag, registry: effectiveReg }).map((x) => x.image);
  const mwImages = extractMiddlewareImages({ repoRoot: root, registry: effectiveReg }).map((x) => x.target);
  return [...new Set([...appImages, ...mwImages])];
}

function parseArgs(argv) {
  const opts = { registry: '', format: 'list' };
  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === '--upstream') {
      opts.registry = '';
    } else if (arg === '--registry') {
      if (i + 1 >= argv.length) throw new Error('--registry requires a value');
      opts.registry = argv[i + 1];
      i += 1;
    } else if (arg.startsWith('--registry=')) {
      opts.registry = arg.slice('--registry='.length);
    } else if (arg === '--format') {
      if (i + 1 >= argv.length) throw new Error('--format requires a value');
      opts.format = argv[i + 1];
      i += 1;
    } else if (arg.startsWith('--format=')) {
      opts.format = arg.slice('--format='.length);
    } else {
      throw new Error(`Unknown flag: ${arg}`);
    }
  }
  return opts;
}

const isMain = process.argv[1] && path.resolve(process.argv[1]).toLowerCase() === path.resolve(fileURLToPath(import.meta.url)).toLowerCase();
if (isMain) {
  const opts = parseArgs(process.argv.slice(2));
  if (opts.format === 'metadata') {
    const meta = extractMiddlewareMetadata({ registry: opts.registry });
    process.stdout.write(`${JSON.stringify(meta, null, 2)}\n`);
  } else {
    const items = extractMiddlewareImages({ registry: opts.registry });
    if (opts.format === 'json') {
      process.stdout.write(`${JSON.stringify(items, null, 2)}\n`);
    } else if (opts.format === 'tsv') {
      for (const item of items) {
        process.stdout.write(`${item.chart}\t${item.source}\t${item.target}\n`);
      }
    } else if (opts.format === 'list') {
      for (const item of items) {
        process.stdout.write(`${item.target}\n`);
      }
    } else {
      throw new Error(`Unsupported format: ${opts.format}`);
    }
  }
}

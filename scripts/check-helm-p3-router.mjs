#!/usr/bin/env node
import assert from 'node:assert/strict';
import { pathToFileURL } from 'node:url';
import {
  assertUniversalManifestInvariants,
  extractEnvBlock,
  findDoc,
  parseDocs,
  renderHelm,
  standaloneFile,
  validateAllRenderedSchemas,
} from './helm-contract-lib.mjs';

export function runP3RouterContractCases({ renderDocs, runCase }) {
  runCase('Case P3-1: Default single-replica HA omits KUBEA_AGENT_LLM_ROUTER_BASE_URL (auto PodIP fallback)', () => {
    const docs = renderDocs([], 'kubea', 'P3 default single replica');
    const serverDeploy = findDoc(docs, 'Deployment', 'kubea');
    assert.ok(serverDeploy, 'Deployment/kubea must exist');
    assert.doesNotMatch(
      serverDeploy.raw,
      /name:\s*KUBEA_AGENT_LLM_ROUTER_BASE_URL\b/,
      'Single replica without override should not inject KUBEA_AGENT_LLM_ROUTER_BASE_URL',
    );
  });

  runCase('Case P3-2: Multi-replica HA (replicaCount=2, sidecar.enabled=true) injects stable internal Service URL', () => {
    const docs = renderDocs(['--set', 'replicaCount=2'], 'kubea', 'P3 HA replicaCount=2');
    const serverDeploy = findDoc(docs, 'Deployment', 'kubea');
    assert.ok(serverDeploy, 'Deployment/kubea must exist');
    assert.match(
      extractEnvBlock(serverDeploy.raw, 'KUBEA_AGENT_LLM_ROUTER_BASE_URL'),
      /value:\s*"http:\/\/kubea:19090"/,
      'HA multi-replica must inject http://kubea:19090',
    );
  });

  runCase('Case P3-3: Custom fullnameOverride, empty service.name, and custom API port derive release Service URL', () => {
    const docs = renderDocs(
      [
        '--set', 'replicaCount=3',
        '--set', 'service.name=',
        '--set', 'global.fullnameOverride=ops-kubea',
        '--set', 'service.ports.api=19095',
      ],
      'myrel',
      'P3 HA custom service and port',
    );
    const serverDeploy = findDoc(docs, 'Deployment', 'ops-kubea');
    assert.ok(serverDeploy, 'Deployment/ops-kubea must exist');
    assert.match(
      extractEnvBlock(serverDeploy.raw, 'KUBEA_AGENT_LLM_ROUTER_BASE_URL'),
      /value:\s*"http:\/\/ops-kubea:19095"/,
      'Custom release Service name and API port must be reflected in KUBEA_AGENT_LLM_ROUTER_BASE_URL',
    );
  });

  runCase('Case P3-4: Explicit sidecar.llmRouterBaseUrl override works on single-replica and trims trailing slash', () => {
    const docs = renderDocs(
      ['--set', 'sidecar.llmRouterBaseUrl=http://kubea-router.kubea-system.svc:19090/'],
      'kubea',
      'P3 explicit override single replica',
    );
    const serverDeploy = findDoc(docs, 'Deployment', 'kubea');
    assert.ok(serverDeploy, 'Deployment/kubea must exist');
    assert.match(
      extractEnvBlock(serverDeploy.raw, 'KUBEA_AGENT_LLM_ROUTER_BASE_URL'),
      /value:\s*"http:\/\/kubea-router\.kubea-system\.svc:19090"/,
      'Explicit override must be injected with trailing slash stripped',
    );
  });

  runCase('Case P3-5: Explicit sidecar.llmRouterBaseUrl overrides auto Service URL in multi-replica HA', () => {
    const docs = renderDocs(
      [
        '--set', 'replicaCount=2',
        '--set', 'sidecar.llmRouterBaseUrl=http://custom-router:19090',
      ],
      'kubea',
      'P3 explicit override multi replica',
    );
    const serverDeploy = findDoc(docs, 'Deployment', 'kubea');
    assert.ok(serverDeploy, 'Deployment/kubea must exist');
    assert.match(
      extractEnvBlock(serverDeploy.raw, 'KUBEA_AGENT_LLM_ROUTER_BASE_URL'),
      /value:\s*"http:\/\/custom-router:19090"/,
      'Explicit override must win over auto-derived Service URL',
    );
  });

  runCase('Case P3-6: sidecar.enabled=false suppresses KUBEA_AGENT_LLM_ROUTER_BASE_URL even in multi-replica or with override', () => {
    const docs = renderDocs(
      [
        '--set', 'replicaCount=2',
        '--set', 'sidecar.enabled=false',
        '--set', 'sidecar.llmRouterBaseUrl=http://should-not-appear:19090',
      ],
      'kubea',
      'P3 sidecar disabled',
    );
    const serverDeploy = findDoc(docs, 'Deployment', 'kubea');
    assert.ok(serverDeploy, 'Deployment/kubea must exist');
    assert.doesNotMatch(
      serverDeploy.raw,
      /name:\s*KUBEA_AGENT_LLM_ROUTER_BASE_URL\b/,
      'Disabled sidecar must never inject KUBEA_AGENT_LLM_ROUTER_BASE_URL',
    );
  });

  runCase('Case P3-7: Standalone values file omits KUBEA_AGENT_LLM_ROUTER_BASE_URL', () => {
    const docs = renderDocs(['-f', standaloneFile], 'kubea', 'P3 standalone');
    const serverDeploy = findDoc(docs, 'Deployment', 'kubea');
    assert.ok(serverDeploy, 'Deployment/kubea must exist');
    assert.doesNotMatch(
      serverDeploy.raw,
      /name:\s*KUBEA_AGENT_LLM_ROUTER_BASE_URL\b/,
      'Standalone deployment should not inject KUBEA_AGENT_LLM_ROUTER_BASE_URL',
    );
  });
}

if (process.argv[1] && pathToFileURL(process.argv[1]).href === import.meta.url) {
  const renderDocs = (extraArgs = [], releaseName = 'kubea', label = '') => {
    const docs = parseDocs(renderHelm(extraArgs, releaseName));
    assertUniversalManifestInvariants(docs, label || extraArgs.join(' ') || releaseName);
    return docs;
  };
  const runCase = (label, fn) => {
    fn();
    console.log(`  [PASS] ${label}`);
  };
  console.log('Running Helm P3 LLM Router Base URL contract tests...');
  runP3RouterContractCases({ renderDocs, runCase });
  validateAllRenderedSchemas();
  console.log('Helm P3 LLM Router Base URL contract tests passed.');
}

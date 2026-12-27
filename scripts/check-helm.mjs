#!/usr/bin/env node
import assert from 'node:assert/strict';
import { extractAllOfflineArchiveImages } from './helm-images.mjs';
import {
  assertSidecarBaseExclusions,
  assertSidecarNoneLock,
  runSidecarHaContractCases,
} from './check-helm-sidecar-ha.mjs';
import { runP3RouterContractCases } from './check-helm-p3-router.mjs';
import { runNotesValuesContractCheck } from './check-helm-notes.mjs';
import {
  assertUniversalManifestInvariants,
  chartDir,
  extractConfigSection,
  extractContainerNames,
  extractEnvBlock,
  extractSecretDataMap,
  findAllDocs,
  findDoc,
  parseDocs,
  renderHelm,
  repoRoot,
  standaloneFile,
  validateAllRenderedSchemas,
} from './helm-contract-lib.mjs';

function renderDocs(extraArgs = [], releaseName = 'kubea', label = '') {
  const docs = parseDocs(renderHelm(extraArgs, releaseName));
  assertUniversalManifestInvariants(docs, label || extraArgs.join(' ') || releaseName);
  return docs;
}

function runCase(label, fn) {
  fn();
  console.log(`  [PASS] ${label}`);
}

const SIDECAR_FORBIDDEN_RE =
  /\b(?:secrets|serviceaccounts|roles|rolebindings|clusterroles|clusterrolebindings|customresourcedefinitions|mutatingwebhookconfigurations|validatingwebhookconfigurations)\b/;

console.log('Running Helm template contract matrix...');

// Case 1: Default HA + Embedded PostgreSQL / Valkey Standalone / RustFS
runCase('Case 1: Default HA (PostgreSQL 18 + Valkey 9.1 + RustFS 1.0.6, auto Secrets, label isolation)', () => {
  const docs = renderDocs();

  for (const kind of ['ServiceAccount', 'Secret', 'ConfigMap', 'PersistentVolumeClaim', 'ClusterRole', 'ClusterRoleBinding', 'Role', 'RoleBinding', 'Service', 'Deployment', 'StatefulSet']) {
    assert.ok(docs.some((d) => d.kind === kind), `Expected kind ${kind} to be rendered`);
  }

  for (const doc of docs) {
    assert.match(
      doc.raw,
      /^metadata:\r?\n(?:[ \t]+.*\r?\n)*?[ \t]+labels:\r?\n(?:[ \t]+.*\r?\n)*?[ \t]+app\.kubernetes\.io\/part-of:\s*kubea\b/m,
      `${doc.kind}/${doc.name} missing metadata.labels['app.kubernetes.io/part-of']=kubea`,
    );
    const isSubchart = doc.name.includes('-postgresql') || doc.name.includes('-valkey') || doc.name.includes('-rustfs');
    if (isSubchart) {
      assert.doesNotMatch(doc.raw, /^\s+app:\s*kubea\b/m, `Subchart ${doc.kind}/${doc.name} must not set app=kubea`);
      assert.doesNotMatch(doc.raw, /^\s+app\.kubernetes\.io\/name:\s*kubea\b/m, `Subchart ${doc.kind}/${doc.name} must not set app.kubernetes.io/name=kubea`);
    } else {
      assert.match(doc.raw, /^\s+app\.kubernetes\.io\/name:\s*kubea\b/m, `Parent ${doc.kind}/${doc.name} missing app.kubernetes.io/name=kubea`);
    }
  }

  const serverDeploy = findDoc(docs, 'Deployment', 'kubea');
  assert.ok(serverDeploy, 'Deployment/kubea must exist');
  assert.match(serverDeploy.raw, /strategy:\r?\n\s+type:\s*RollingUpdate\b/);
  assert.match(serverDeploy.raw, /initContainers:\r?\n\s+- name:\s*wait-for-deps\b/);
  assert.match(serverDeploy.raw, /kubea-postgresql:5432 kubea-valkey:6379/);
  assert.deepEqual(extractContainerNames(serverDeploy.raw), ['kubea']);
  assert.match(serverDeploy.raw, /image:\s*ghcr\.io\/yunzck8s\/kubea:3\.0\.0\b/);
  assert.match(serverDeploy.raw, /- name:\s*KUBEA_APP_NAMESPACE\r?\n\s+value:\s*"default"/);
  assert.match(serverDeploy.raw, /- name:\s*KUBEA_HA_ENABLED\r?\n\s+value:\s*"true"/);
  assert.match(serverDeploy.raw, /- name:\s*KUBEA_LEGACY_IMPORT_MODE\r?\n\s+value:\s*"skip"/);
  assert.doesNotMatch(serverDeploy.raw, /mountPath:\s*\/app\/data\b/, 'Default HA Deployment must not mount /app/data');
  for (const reqEnv of ['KUBEA_SECRET_KEY', 'KUBEA_PG_PASSWORD', 'KUBEA_VALKEY_PASSWORD', 'KUBEA_S3_ACCESS_KEY', 'KUBEA_S3_SECRET_KEY', 'KUBEA_AGENT_SIDECAR_TOKEN', 'KUBEA_AGENT_MCP_TOKEN']) {
    assert.match(extractEnvBlock(serverDeploy.raw, reqEnv), /optional:\s*false\b/, `${reqEnv} must be required in default HA`);
  }

  const pgSts = findDoc(docs, 'StatefulSet', 'kubea-postgresql');
  assert.ok(pgSts && findDoc(docs, 'Service', 'kubea-postgresql'));
  assert.match(pgSts.raw, /image:\s*"postgres:18-alpine"/);
  assert.match(pgSts.raw, /mountPath:\s*\/var\/lib\/postgresql\r?\n/);
  assert.doesNotMatch(pgSts.raw, /mountPath:\s*\/var\/lib\/postgresql\/data\b/);
  assert.match(pgSts.raw, /--locale-provider=builtin --locale=C\.UTF-8/);
  assert.match(pgSts.raw, /secretKeyRef:\r?\n\s+name:\s*kubea-secrets\r?\n\s+key:\s*"KUBEA_PG_PASSWORD"/);

  const valkeySts = findDoc(docs, 'StatefulSet', 'kubea-valkey');
  const valkeyCm = findDoc(docs, 'ConfigMap', 'kubea-valkey-config');
  assert.ok(valkeySts && valkeyCm && findDoc(docs, 'Service', 'kubea-valkey'));
  assert.match(valkeySts.raw, /image:\s*"valkey\/valkey:9\.1\.4-alpine"/);
  assert.match(valkeyCm.raw, /maxmemory-policy noeviction/);
  assert.match(valkeySts.raw, /secretKeyRef:\r?\n\s+name:\s*kubea-secrets\r?\n\s+key:\s*"KUBEA_VALKEY_PASSWORD"/);

  const rustfsSts = findDoc(docs, 'StatefulSet', 'kubea-rustfs');
  const rustfsSvc = findDoc(docs, 'Service', 'kubea-rustfs');
  assert.ok(rustfsSts && rustfsSvc);
  assert.match(rustfsSts.raw, /image:\s*"rustfs\/rustfs:1\.0\.6"/);
  assert.match(rustfsSts.raw, /runAsUser:\s*10001\b/);
  assert.match(rustfsSts.raw, /fsGroup:\s*10001\b/);
  assert.match(rustfsSts.raw, /readinessProbe:\r?\n\s+httpGet:\r?\n\s+path:\s*\/health\/ready\b/);
  assert.match(rustfsSvc.raw, /port:\s*9000\b/);
  assert.match(rustfsSvc.raw, /port:\s*9001\b/);
  assert.match(rustfsSts.raw, /key:\s*"KUBEA_S3_ACCESS_KEY"/);
  assert.match(rustfsSts.raw, /key:\s*"KUBEA_S3_SECRET_KEY"/);

  const sec = findDoc(docs, 'Secret', 'kubea-secrets');
  assert.ok(sec);
  const secData = extractSecretDataMap(sec.raw);
  assert.ok((secData.KUBEA_SECRET_KEY || '').length >= 16, 'Auto-generated KUBEA_SECRET_KEY must be >= 16 bytes');
  for (const k of ['KUBEA_ADMIN_PWD', 'KUBEA_PG_PASSWORD', 'KUBEA_VALKEY_PASSWORD', 'KUBEA_S3_ACCESS_KEY', 'KUBEA_S3_SECRET_KEY', 'KUBEA_AGENT_SIDECAR_TOKEN', 'KUBEA_AGENT_MCP_TOKEN']) {
    assert.ok((secData[k] || '').length > 0, `Auto-generated Secret missing ${k}`);
  }

  const cm = findDoc(docs, 'ConfigMap', 'kubea-config');
  assert.ok(cm);
  const mainCfg = extractConfigSection(cm.raw, 'config.yaml');
  assert.doesNotMatch(mainCfg, /^    mysql:/m, 'ConfigMap must not render legacy mysql block');
  assert.match(mainCfg, /^    postgres:\r?\n[\s\S]*?      host:\s*kubea-postgresql\b/m);
  assert.match(mainCfg, /^    valkey:\r?\n[\s\S]*?- kubea-valkey:6379\b/m);
  const dumpCfg = extractConfigSection(cm.raw, 'config-dump.yaml');
  assert.match(dumpCfg, /^\s+endpoint:\s*kubea-rustfs:9000\b/m);
  assert.match(dumpCfg, /^\s+region:\s*us-east-1\b/m);

  const pvcs = findAllDocs(docs, 'PersistentVolumeClaim');
  assert.equal(pvcs.length, 1, 'Default HA should create only sidecar PVC');
  assert.ok(findDoc(docs, 'PersistentVolumeClaim', 'kubea-sidecar-data'));

  const extSvc = findDoc(docs, 'Service', 'kubea-external');
  assert.ok(extSvc);
  assert.match(extSvc.raw, /nodePort:\s*30199\b/);
  assert.doesNotMatch(extSvc.raw, /port:\s*19191\b/);
  assert.doesNotMatch(extSvc.raw, /port:\s*19443\b/);
  const sidecarDeploy = findDoc(docs, 'Deployment', 'kubea-agent-sidecar');
  assert.ok(sidecarDeploy, 'Deployment/kubea-agent-sidecar must exist');
  assert.match(extractEnvBlock(sidecarDeploy.raw, 'K8S_MCP_ACCESS'), /value:\s*"readonly"/);
  assertSidecarNoneLock(docs, 'Case 1');

  assert.doesNotMatch(serverDeploy.raw, /KUBEA_HOST_ETC_HOSTS_PATH/, 'Default Deployment must not enable host /etc/hosts');
  assert.doesNotMatch(serverDeploy.raw, /host-etc-hosts/, 'Default Deployment must not mount host-etc-hosts');
  assert.doesNotMatch(serverDeploy.raw, /FileOrCreate/, 'Deployment must never use hostPath type FileOrCreate');
  assert.match(serverDeploy.raw, /- name:\s*KUBEA_MARKET_S3_BUCKET\r?\n\s+value:\s*"kubea-app-market"/);
  assert.match(serverDeploy.raw, /- name:\s*KUBEA_MARKET_IMAGE_RETENTION_DAYS\r?\n\s+value:\s*"7"/);
  assert.match(serverDeploy.raw, /sizeLimit:\s*"16Gi"/);
  assert.equal(serverDeploy.obj?.spec?.template?.spec?.hostAliases, undefined, 'Default Deployment must not set hostAliases');

  const fullCrud = ['get', 'list', 'watch', 'create', 'update', 'patch', 'delete'];
  const serverCR = findDoc(docs, 'ClusterRole', 'default-kubea');
  assert.ok(serverCR, 'Server ClusterRole/default-kubea must exist');
  const expectedMarketResources = [
    ['', 'serviceaccounts'],
    ['rbac.authorization.k8s.io', 'roles'],
    ['rbac.authorization.k8s.io', 'rolebindings'],
    ['policy', 'poddisruptionbudgets'],
    ['apps', 'daemonsets'],
    ['apps', 'deployments'],
    ['apps', 'statefulsets'],
    ['', 'services'],
    ['', 'configmaps'],
    ['', 'secrets'],
    ['networking.k8s.io', 'ingresses'],
    ['networking.k8s.io', 'networkpolicies'],
  ];
  for (const [group, resource] of expectedMarketResources) {
    const matched = (serverCR.obj?.rules || []).some(
      (r) =>
        Array.isArray(r.apiGroups) &&
        r.apiGroups.includes(group) &&
        Array.isArray(r.resources) &&
        r.resources.includes(resource) &&
        Array.isArray(r.verbs) &&
        fullCrud.every((v) => r.verbs.includes(v)),
    );
    assert.ok(matched, `Server ClusterRole missing full CRUD for ${group || 'core'}/${resource}`);
  }
  const hasClusterRbacWrite = (serverCR.obj?.rules || []).some(
    (r) =>
      Array.isArray(r.apiGroups) &&
      r.apiGroups.includes('rbac.authorization.k8s.io') &&
      Array.isArray(r.resources) &&
      (r.resources.includes('clusterroles') || r.resources.includes('clusterrolebindings')),
  );
  assert.equal(hasClusterRbacWrite, false, 'Default Server ClusterRole must not grant clusterroles/clusterrolebindings');
  const crdRule = (serverCR.obj?.rules || []).find(
    (r) => Array.isArray(r.resources) && r.resources.includes('customresourcedefinitions'),
  );
  assert.ok(crdRule, 'Default Server ClusterRole must include read-only CRD discovery');
  assert.deepEqual(crdRule.verbs, ['get', 'list', 'watch']);
});

// Case 2: Standalone stateless single-container
runCase('Case 2: Standalone stateless single-container (no subcharts, no sidecar, emptyDir)', () => {
  const docs = renderDocs(['-f', standaloneFile, '--set', 'sidecar.enabled=false', '--set', 'persistence.enabled=false']);

  assert.equal(findAllDocs(docs, 'StatefulSet').length, 0);
  assert.equal(findAllDocs(docs, 'PersistentVolumeClaim').length, 0);
  assert.equal(findDoc(docs, 'Deployment', 'kubea-agent-sidecar'), undefined);

  const deploy = findDoc(docs, 'Deployment', 'kubea');
  assert.ok(deploy);
  assert.match(deploy.raw, /strategy:\r?\n\s+type:\s*RollingUpdate\b/);
  assert.doesNotMatch(deploy.raw, /initContainers:/);
  assert.deepEqual(extractContainerNames(deploy.raw), ['kubea']);
  assert.match(deploy.raw, /- name:\s*KUBEA_HA_ENABLED\r?\n\s+value:\s*"false"/);
  assert.match(deploy.raw, /- name:\s*KUBEA_AGENT_ENABLED\r?\n\s+value:\s*"false"/);
  assert.match(deploy.raw, /- name:\s*data\r?\n\s+emptyDir:\s*\{\}/);
});

// Case 3: Existing secret & private registry (standalone compat)
runCase('Case 3: standalone + existing Secret (no Secret, no subcharts, private registry, external S3, allowWildcardCRs)', () => {
  const docs = renderDocs([
    '-f', standaloneFile,
    '--set', 'secrets.create=false',
    '--set', 'secrets.existingSecret=shared-kubea-secrets',
    '--set', 'global.imageRegistry=registry.example.com/kubea',
    '--set', 'integrations.minio.endpoint=s3.example.com:9000',
    '--set', 'sidecar.rbac.mode=readonly',
    '--set', 'sidecar.settings.k8sMcpEnabled=true',
    '--set', 'sidecar.settings.k8sMcpAccess=full',
    '--set', 'rbac.allowWildcardCRs=true',
  ]);

  assert.equal(docs.some((d) => d.kind === 'Secret'), false);
  assert.equal(docs.some((d) => d.kind === 'StatefulSet'), false);

  for (const deployName of ['kubea', 'kubea-agent-sidecar']) {
    const deploy = findDoc(docs, 'Deployment', deployName);
    assert.ok(deploy, `Deployment/${deployName} must exist`);
    const images = [...deploy.raw.matchAll(/^\s+image:\s*(\S+)/gm)].map((m) => m[1]);
    assert.equal(images.length, 1);
    assert.ok(images[0].startsWith('registry.example.com/kubea/'), `${deployName} image ${images[0]} missing private registry`);
    const secretRefs = [...deploy.raw.matchAll(/secretKeyRef:\r?\n\s+name:\s*(\S+)/g)].map((m) => m[1]);
    assert.ok(secretRefs.length > 0);
    for (const refName of secretRefs) {
      assert.equal(refName, 'shared-kubea-secrets');
    }
  }

  const cm = findDoc(docs, 'ConfigMap', 'kubea-config');
  assert.ok(cm);
  assert.match(extractConfigSection(cm.raw, 'config-dump.yaml'), /^\s+endpoint:\s*s3\.example\.com:9000\b/m);
  const sidecar = findDoc(docs, 'Deployment', 'kubea-agent-sidecar');
  assert.match(extractEnvBlock(sidecar.raw, 'K8S_MCP_ACCESS'), /value:\s*"full"/);
  const serverCR = findDoc(docs, 'ClusterRole', 'default-kubea');
  assert.ok((serverCR.obj?.rules || []).some((r) => r.apiGroups?.includes('*') && r.resources?.includes('*') && r.verbs?.includes('*')), 'allowWildcardCRs must grant */*/* for Operator RBAC escalation');
  assert.ok((serverCR.obj?.rules || []).some((r) => r.nonResourceURLs?.includes('*') && r.verbs?.includes('*')), 'allowWildcardCRs must grant nonResourceURLs:*');
  const sidecarCR = findDoc(docs, 'ClusterRole', 'default-kubea-sidecar-readonly');
  assert.equal(SIDECAR_FORBIDDEN_RE.test(sidecarCR.raw), false, 'allowWildcardCRs must never widen Sidecar ClusterRole');
});

// Case 4: Prod HA external middlewares + Ingress + RBAC lockdown
runCase('Case 4: values-prod.yaml (HA replicas=2, external PG/Valkey/S3, global.existingSecret, Ingress)', () => {
  const docs = renderDocs(['-f', `${chartDir}/examples/values-prod.yaml`]);

  assert.equal(findAllDocs(docs, 'Secret').length, 0);
  assert.equal(findAllDocs(docs, 'StatefulSet').length, 0);

  const serverDeploy = findDoc(docs, 'Deployment', 'kubea');
  assert.ok(serverDeploy);
  assert.match(serverDeploy.raw, /replicas:\s*2\b/);
  assert.match(serverDeploy.raw, /strategy:\r?\n\s+type:\s*RollingUpdate\b/);
  assert.match(serverDeploy.raw, /- name:\s*KUBEA_HA_ENABLED\r?\n\s+value:\s*"true"/);
  assert.match(serverDeploy.raw, /- name:\s*KUBEA_LEGACY_IMPORT_MODE\r?\n\s+value:\s*"skip"/);
  assert.doesNotMatch(serverDeploy.raw, /persistentVolumeClaim:/);
  assert.doesNotMatch(serverDeploy.raw, /mountPath:\s*\/app\/data\b/);
  assert.match(extractEnvBlock(serverDeploy.raw, 'KUBEA_SECRET_KEY'), /optional:\s*false\b/);

  const cm = findDoc(docs, 'ConfigMap', 'kubea-config');
  assert.ok(cm);
  const mainCfg = extractConfigSection(cm.raw, 'config.yaml');
  assert.match(mainCfg, /postgres\.example\.com/);
  assert.match(mainCfg, /ssl_mode:\s*require\b/);
  assert.match(mainCfg, /sentinel_auth:\s*true\b/);
  const dumpCfg = extractConfigSection(cm.raw, 'config-dump.yaml');
  assert.match(dumpCfg, /endpoint:\s*s3\.example\.com:9000\b/);
  assert.match(dumpCfg, /external_endpoint:\s*https:\/\/s3-public\.example\.com\b/);

  assert.ok(findDoc(docs, 'Ingress', 'kubea'));
  assert.equal(findDoc(docs, 'Service', 'kubea-external'), undefined);
  assertSidecarNoneLock(docs, 'values-prod.yaml');
  assert.match(extractEnvBlock(findDoc(docs, 'Deployment', 'kubea-agent-sidecar').raw, 'K8S_MCP_ACCESS'), /value:\s*"readonly"/);
});

// Case 5: Valkey Sentinel + global.storageClass & global.imageRegistry
runCase('Case 5: Sentinel mode (3+3 quorum, SENTINEL FAILOVER COORDINATED, global.storageClass & registry)', () => {
  const docs = renderDocs(
    ['--set', 'global.imageRegistry=registry.example.com/kubea', '--set', 'valkey.mode=sentinel', '--set', 'global.storageClass=openebs-lv'],
    'kubea',
    'Case 5',
  );

  for (const kind of ['Deployment', 'StatefulSet']) {
    for (const doc of findAllDocs(docs, kind)) {
      const images = [...doc.raw.matchAll(/^\s+image:\s*"?([^\s"]+)"?/gm)].map((m) => m[1]);
      for (const img of images) {
        assert.ok(img.startsWith('registry.example.com/kubea/'), `${doc.kind}/${doc.name} image ${img} missing global registry`);
      }
      if (doc.kind === 'StatefulSet' && /volumeClaimTemplates:/.test(doc.raw)) {
        assert.match(doc.raw, /storageClassName:\s*"openebs-lv"/, `${doc.name} VCT must inherit global.storageClass`);
      }
    }
  }

  const valkeyDataSts = findDoc(docs, 'StatefulSet', 'kubea-valkey');
  const sentinelSts = findDoc(docs, 'StatefulSet', 'kubea-valkey-sentinel');
  assert.ok(valkeyDataSts && sentinelSts);
  assert.match(valkeyDataSts.raw, /replicas:\s*3\b/);
  assert.match(valkeyDataSts.raw, /valkey-cli -e -h "\$\{SENTINEL_HOST\}" -p "\$\{SENTINEL_PORT\}" SENTINEL FAILOVER "\$\{SENTINEL_MASTER\}" COORDINATED/);
  assert.match(valkeyDataSts.raw, /\|\| valkey-cli -e -h "\$\{SENTINEL_HOST\}" -p "\$\{SENTINEL_PORT\}" SENTINEL FAILOVER "\$\{SENTINEL_MASTER\}"/);
  assert.match(sentinelSts.raw, /replicas:\s*3\b/);
  assert.match(sentinelSts.raw, /CONF_FILE="\/data\/sentinel\.conf"/);
  assert.match(sentinelSts.raw, /if \[ ! -s "\$CONF_FILE" \]; then/);
  assert.match(sentinelSts.raw, /dir \/data/);
  assert.match(sentinelSts.raw, /volumeClaimTemplates:/);
  assert.ok(findDoc(docs, 'Service', 'kubea-valkey-headless'));
  assert.ok(findDoc(docs, 'Service', 'kubea-valkey-sentinel'));
  assert.ok(findDoc(docs, 'Service', 'kubea-valkey-sentinel-headless'));

  const cm = findDoc(docs, 'ConfigMap', 'kubea-config');
  assert.ok(cm);
  const mainCfg = extractConfigSection(cm.raw, 'config.yaml');
  assert.match(mainCfg, /mode:\s*sentinel\b/);
  assert.match(mainCfg, /master_name:\s*mymaster\b/);
  assert.match(mainCfg, /kubea-valkey-sentinel-2\.kubea-valkey-sentinel-headless\.default\.svc\.cluster\.local:26379/);
});

// Case 6: Custom Namespace & Service Name isolation
runCase('Case 6: Custom namespace & service.name propagate to ClusterRoles, config-dump.yaml, Sentinel FQDNs, and sidecar URLs', () => {
  const docs = renderDocs(['-n', 'custom-ops', '--set', 'service.name=my-kubea-svc', '--set', 'valkey.mode=sentinel', '--set', 'sidecar.rbac.mode=readonly']);

  assert.ok(findDoc(docs, 'ClusterRole', 'custom-ops-kubea'));
  assert.ok(findDoc(docs, 'ClusterRole', 'custom-ops-kubea-sidecar-readonly'));

  const cm = findDoc(docs, 'ConfigMap', 'kubea-config');
  assert.ok(cm);
  const mainCfg = extractConfigSection(cm.raw, 'config.yaml');
  assert.match(mainCfg, /kubea-valkey-sentinel-0\.kubea-valkey-sentinel-headless\.custom-ops\.svc\.cluster\.local:26379/);
  const dumpCfg = extractConfigSection(cm.raw, 'config-dump.yaml');
  assert.match(dumpCfg, /^\s+callback_url:\s*http:\/\/my-kubea-svc\.custom-ops\.svc:19191\/oom-hook\b/m);
  assert.match(dumpCfg, /^\s+webhook_config_name:\s*zz-custom-ops-kubea-oom-injector\b/m);

  const sidecarDeploy = findDoc(docs, 'Deployment', 'kubea-agent-sidecar');
  assert.ok(sidecarDeploy);
  assert.match(sidecarDeploy.raw, /- name:\s*KUBEA_MCP_URL\r?\n\s+value:\s*"http:\/\/my-kubea-svc:19090\/api\/agent\/mcp"/);
});

// Case 7: configOverrides deep merge
runCase('Case 7: configOverrides.monitor.nginx_alert.sustain_cycles=5 deep-merges without dropping siblings', () => {
  const docs = renderDocs(['--set', 'configOverrides.monitor.nginx_alert.sustain_cycles=5']);
  const cm = findDoc(docs, 'ConfigMap', 'kubea-config');
  assert.ok(cm);
  const monitorCfg = extractConfigSection(cm.raw, 'config-monitor.yaml');
  const nginxAlertMatch = monitorCfg.match(/^    nginx_alert:\r?\n((?:      .*\r?\n)+)/m);
  assert.ok(nginxAlertMatch);
  assert.match(nginxAlertMatch[1], /^      sustain_cycles:\s*5\b/m);
  assert.match(nginxAlertMatch[1], /^      check_interval:\s*60\b/m);
});

// Case 8: Guardrails & global override alignment
runCase('Case 8: Template guardrails reject mismatched fullnameOverride/existingSecret and align global overrides', () => {
  for (const [label, args, pattern] of [
    ['replicaCount>1 without HA', ['--set', 'replicaCount=2', '--set', 'ha.enabled=false'], /ha\.enabled=true/],
    ['secrets.create=false without existingSecret', ['--set', 'secrets.create=false'], /secrets\.create=false requires global\.existingSecret/],
    ['top-level nameOverride with subcharts', ['--set', 'nameOverride=custom-kubea'], /nameOverride is unsupported/],
    ['top-level fullnameOverride with subcharts', ['--set', 'fullnameOverride=custom-kubea'], /global\.fullnameOverride/],
    ['secrets.existingSecret with subcharts', ['--set', 'secrets.existingSecret=legacy-sec'], /global\.existingSecret/],
    ['subchart postgresql.auth.existingSecret', ['--set', 'postgresql.auth.existingSecret=sub-sec'], /auth\.existingSecret/],
    ['external secret with inline adminPassword', ['--set', 'secrets.create=false', '--set', 'global.existingSecret=ext-sec', '--set', 'secrets.data.adminPassword=pw'], /secrets\.data\.adminPassword/],
  ]) {
    let threw = false;
    let stderr = '';
    try {
      renderHelm(args);
    } catch (err) {
      threw = true;
      stderr = String(err?.stderr || err?.message || '');
    }
    assert.equal(threw, true, `Expected guardrail failure for ${label}`);
    assert.match(stderr, pattern);
  }

  const pgBoolToggleDocs = renderDocs(['--set', 'postgresql.pool.autoMigrate=false', '--set', 'postgresql.external.sslMode=require']);
  const pgMainCfg = extractConfigSection(findDoc(pgBoolToggleDocs, 'ConfigMap', 'kubea-config').raw, 'config.yaml');
  assert.match(pgMainCfg, /^\s+auto_migrate:\s*false\b/m, 'postgresql.pool.autoMigrate=false must preserve boolean false');
  assert.match(pgMainCfg, /^\s+ssl_mode:\s*disable\b/m, 'embedded postgresql must stay ssl_mode=disable regardless of external.sslMode');

  const aligned = renderDocs(['--set', 'global.fullnameOverride=mykubea', '--set', 'secrets.create=false', '--set', 'global.existingSecret=shared-sec']);
  assert.ok(findDoc(aligned, 'Deployment', 'mykubea'));
  assert.ok(findDoc(aligned, 'StatefulSet', 'mykubea-postgresql'));
  assert.ok(findDoc(aligned, 'StatefulSet', 'mykubea-valkey'));
  assert.ok(findDoc(aligned, 'StatefulSet', 'mykubea-rustfs'));
  assert.match(findDoc(aligned, 'StatefulSet', 'mykubea-postgresql').raw, /name:\s*shared-sec\b/);
  assert.match(findDoc(aligned, 'StatefulSet', 'mykubea-valkey').raw, /name:\s*shared-sec\b/);
  assert.match(findDoc(aligned, 'StatefulSet', 'mykubea-rustfs').raw, /name:\s*shared-sec\b/);

  const noValkeyAuth = renderDocs(['--set', 'valkey.auth.enabled=false']);
  const noValkeySec = extractSecretDataMap(findDoc(noValkeyAuth, 'Secret', 'kubea-secrets').raw);
  assert.equal(noValkeySec.KUBEA_VALKEY_PASSWORD, undefined, 'valkey.auth.enabled=false must not auto-generate KUBEA_VALKEY_PASSWORD');

  const extPgDocs = renderDocs(['--set', 'postgresql.enabled=false', '--set', 'postgresql.external.host=pg.ext']);
  const extPgSec = extractSecretDataMap(findDoc(extPgDocs, 'Secret', 'kubea-secrets').raw);
  assert.equal(extPgSec.KUBEA_PG_PASSWORD, undefined, 'postgresql.enabled=false must not auto-generate KUBEA_PG_PASSWORD');
});

// Case 9: Legacy migration Job rendering & mandatory existingClaim guardrail
runCase('Case 9: legacyMigration.enabled=true requires legacyMigration.existingClaim and renders PG wait initContainer', () => {
  for (const extra of [[], ['--set', 'persistence.enabled=false']]) {
    let threw = false;
    let stderr = '';
    try {
      renderHelm(['-f', `${chartDir}/examples/values-prod.yaml`, '--set', 'legacyMigration.enabled=true', ...extra]);
    } catch (err) {
      threw = true;
      stderr = String(err?.stderr || err?.message || '');
    }
    assert.equal(threw, true);
    assert.match(stderr, /legacyMigration\.existingClaim/);
  }

  const extJobDocs = renderDocs(['-f', `${chartDir}/examples/values-prod.yaml`, '--set', 'legacyMigration.enabled=true', '--set', 'legacyMigration.existingClaim=legacy-kubea-data']);
  const extJob = findDoc(extJobDocs, 'Job', 'kubea-legacy-import');
  assert.ok(extJob);
  assert.match(extJob.raw, /"--migrate-legacy"/);
  assert.match(extJob.raw, /"--require-legacy-dir"/);
  assert.match(extJob.raw, /name:\s*wait-for-pg\b/);
  assert.match(extractEnvBlock(extJob.raw, 'KUBEA_PG_PASSWORD'), /optional:\s*true\b/);
  assert.match(extractEnvBlock(extJob.raw, 'KUBEA_PG_DSN'), /optional:\s*true\b/);
  assert.match(extJob.raw, /claimName:\s*"?legacy-kubea-data"?\r?\n\s+readOnly:\s*true\b/);

  const embeddedJobDocs = renderDocs(['--set', 'legacyMigration.enabled=true', '--set', 'legacyMigration.existingClaim=legacy-kubea-data']);
  const embeddedJob = findDoc(embeddedJobDocs, 'Job', 'kubea-legacy-import');
  assert.ok(embeddedJob);
  assert.match(extractEnvBlock(embeddedJob.raw, 'KUBEA_PG_PASSWORD'), /optional:\s*false\b/);
  assert.match(extractEnvBlock(embeddedJob.raw, 'KUBEA_PG_DSN'), /optional:\s*true\b/);
});

// Case 10: Long namespace & release names keep ClusterRoles, Bindings and OOM Webhook <= 63 chars
runCase('Case 10: Long namespace and release names do not collide on <=63-char truncation', () => {
  const docs = renderDocs(['-n', 'very-long-enterprise-namespace-prod', '--set', 'sidecar.rbac.mode=readonly'], 'long-release-name-for-kubea-testing');
  const clusterRoles = findAllDocs(docs, 'ClusterRole');
  assert.equal(clusterRoles.length, 2);
  assert.notEqual(clusterRoles[0].name, clusterRoles[1].name);
  for (const cr of clusterRoles) {
    assert.ok(cr.name.length <= 63);
  }
  const sidecarCR = clusterRoles.find((cr) => cr.name.endsWith('-sidecar-readonly'));
  assert.ok(sidecarCR);
  assert.equal(/\bsecrets\b/.test(sidecarCR.raw), false);

  const defaultLongDocs = renderDocs(['-n', 'very-long-enterprise-namespace-prod'], 'long-release-name-for-kubea-testing');
  assert.equal(findAllDocs(defaultLongDocs, 'ClusterRole').length, 1);
  assertSidecarNoneLock(defaultLongDocs, 'Case 10 default none');
});

// Case 11: Zero credential leakage into ConfigMap
runCase('Case 11: Inline secrets.data.pgDsn & webhookUrls route to Secret only and are forbidden in external secret mode', () => {
  const testDsn = 'postgres://kubea:secretpass@pg.example.com:5432/kubea?sslmode=disable';
  const testWebhook = 'https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=my-secret-key';
  const docs = renderDocs(['--set', `secrets.data.pgDsn=${testDsn}`, '--set', `integrations.notifiers.wechat.webhookUrls[0]=${testWebhook}`]);

  const cm = findDoc(docs, 'ConfigMap', 'kubea-config');
  assert.ok(cm);
  assert.doesNotMatch(cm.raw, /secretpass/);
  assert.doesNotMatch(cm.raw, /my-secret-key/);

  const sec = findDoc(docs, 'Secret', 'kubea-secrets');
  assert.ok(sec);
  const secData = extractSecretDataMap(sec.raw);
  assert.equal(secData.KUBEA_PG_DSN, testDsn);
  assert.equal(secData.WECHAT_WEBHOOK_URL, testWebhook);

  for (const badArgs of [
    ['--set', 'secrets.create=false', '--set', 'global.existingSecret=ext-sec', '--set', `secrets.data.pgDsn=${testDsn}`],
    ['--set', 'secrets.create=false', '--set', 'global.existingSecret=ext-sec', '--set', `integrations.notifiers.wechat.webhookUrls[0]=${testWebhook}`],
  ]) {
    let threw = false;
    try {
      renderHelm(badArgs);
    } catch {
      threw = true;
    }
    assert.equal(threw, true);
  }
});

// Case 12: Standalone existing PVC takeover and RWX shared rolling upgrade
runCase('Case 12: Standalone existingClaim takeover & RWX shared PVC rolling upgrade', () => {
  const takeoverDocs = renderDocs(['-f', standaloneFile, '--set', 'persistence.existingClaim=old-kubea-data']);
  const takeoverServer = findDoc(takeoverDocs, 'Deployment', 'kubea');
  const takeoverSidecar = findDoc(takeoverDocs, 'Deployment', 'kubea-agent-sidecar');
  assert.ok(takeoverServer && takeoverSidecar);
  assert.match(takeoverServer.raw, /strategy:\r?\n\s+type:\s*Recreate\b/);
  assert.match(takeoverServer.raw, /claimName:\s*old-kubea-data\b/);
  assert.match(takeoverSidecar.raw, /claimName:\s*kubea-sidecar-data\b/);

  const rwxDocs = renderDocs(['-f', standaloneFile, '--set', 'persistence.accessModes[0]=ReadWriteMany']);
  const rwxPvcs = findAllDocs(rwxDocs, 'PersistentVolumeClaim');
  assert.equal(rwxPvcs.length, 1);
  assert.equal(rwxPvcs[0].name, 'kubea-data');
  assert.match(findDoc(rwxDocs, 'Deployment', 'kubea').raw, /strategy:\r?\n\s+type:\s*RollingUpdate\b/);
});

// Case 13: Custom clusterName & service.ports.webhook propagation
runCase('Case 13: Custom clusterName & service.ports.webhook propagate across Deployment and ConfigMap', () => {
  const docs = renderDocs(['--set', 'clusterName=PROD-1', '--set', 'service.ports.webhook=29191']);
  const serverDeploy = findDoc(docs, 'Deployment', 'kubea');
  assert.ok(serverDeploy);
  assert.match(serverDeploy.raw, /- name:\s*KUBEA_CLUSTER_NAME\r?\n\s+value:\s*"PROD-1"/);
  assert.match(serverDeploy.raw, /- name:\s*KUBEA_WEBHOOK_PORT\r?\n\s+value:\s*"0\.0\.0\.0:29191"/);

  const cm = findDoc(docs, 'ConfigMap', 'kubea-config');
  assert.ok(cm);
  assert.match(extractConfigSection(cm.raw, 'config-dump.yaml'), /^\s+default_cluster:\s*PROD-1\b/m);
  assert.match(extractConfigSection(cm.raw, 'config-dump.yaml'), /^\s+callback_url:\s*http:\/\/kubea\.default\.svc:29191\/oom-hook\b/m);
});

// Case 14: legacyMigration.migrateOnly phase omits server/sidecar/services/NodePort/ingress & validates flag coupling
runCase('Case 14: legacyMigration.migrateOnly=true renders only dependencies + migration Job (no NodePort, Ingress or server)', () => {
  let threw = false;
  let stderr = '';
  try {
    renderHelm(['--set', 'legacyMigration.migrateOnly=true']);
  } catch (err) {
    threw = true;
    stderr = String(err?.stderr || err?.message || '');
  }
  assert.equal(threw, true, 'migrateOnly=true without legacyMigration.enabled=true must fail');
  assert.match(stderr, /legacyMigration\.migrateOnly=true requires legacyMigration\.enabled=true/);

  const docs = renderDocs(
    [
      '--set',
      'service.name=kubea-service',
      '--set',
      'externalService.apiNodePort=30099',
      '--set',
      'ingress.enabled=true',
      '--set',
      'legacyMigration.enabled=true',
      '--set',
      'legacyMigration.migrateOnly=true',
      '--set',
      'legacyMigration.existingClaim=legacy-kubea-data',
    ],
    'kubea',
    'Case 14',
  );
  assert.equal(findAllDocs(docs, 'Deployment').length, 0, 'migrateOnly must not render server or sidecar Deployment');
  assert.equal(findDoc(docs, 'Service', 'kubea-service-external'), undefined, 'migrateOnly must not bind NodePort 30099');
  assert.equal(findDoc(docs, 'Service', 'kubea-service'), undefined, 'migrateOnly must not render ClusterIP kubea-service');
  assert.equal(findDoc(docs, 'Service', 'kubea-external'), undefined, 'migrateOnly must not render kubea-external');
  assert.equal(findDoc(docs, 'Service', 'kubea'), undefined, 'migrateOnly must not render ClusterIP kubea');
  assert.equal(findAllDocs(docs, 'Ingress').length, 0, 'migrateOnly must not render Ingress');
  assert.ok(findDoc(docs, 'Job', 'kubea-legacy-import'), 'migrateOnly must render legacy-import Job');
  assert.ok(findDoc(docs, 'StatefulSet', 'kubea-postgresql'), 'migrateOnly must keep embedded PostgreSQL');
  assert.ok(findDoc(docs, 'StatefulSet', 'kubea-valkey'), 'migrateOnly must keep embedded Valkey');
  assert.ok(findDoc(docs, 'StatefulSet', 'kubea-rustfs'), 'migrateOnly must keep embedded RustFS');
  assert.ok(findDoc(docs, 'ConfigMap', 'kubea-config'), 'migrateOnly must keep ConfigMap');
});

// Case 15: Offline archive images match values-offline.yaml rendered workloads (app + middleware)
runCase('Case 15: Offline archive images match values-offline.yaml and custom registry/tag overrides', () => {
  const collectImages = (docs) => {
    const out = new Set();
    for (const kind of ['Deployment', 'StatefulSet', 'Job']) {
      for (const doc of findAllDocs(docs, kind)) {
        for (const m of doc.raw.matchAll(/^\s+image:\s*"?([^\s"]+)"?/gm)) {
          out.add(m[1]);
        }
      }
    }
    return [...out].toSorted();
  };

  const defaultDocs = renderDocs(['-f', `${chartDir}/examples/values-offline.yaml`, '--set', 'valkey.mode=sentinel']);
  const defaultExpected = extractAllOfflineArchiveImages({ repoRoot }).toSorted();
  assert.deepEqual(collectImages(defaultDocs), defaultExpected);

  const customDocs = renderDocs([
      '-f',
      `${chartDir}/examples/values-offline.yaml`,
      '--set',
      'valkey.mode=sentinel',
      '--set',
      'global.imageRegistry=registry.example.com:5000/ops',
      '--set',
      'server.image.tag=3.0.0.9',
      '--set',
      'sidecar.image.tag=3.0.0.9',
    ]);
  const customExpected = extractAllOfflineArchiveImages({
    repoRoot,
    registry: 'registry.example.com:5000/ops',
    tag: '3.0.0.9',
  }).toSorted();
  assert.deepEqual(collectImages(customDocs), customExpected);
});

// Case 16: 53-char Helm release names never collide across Services/StatefulSets/Roles and parent matches subcharts
runCase('Case 16: 53-char release names stay <=63 (<=59 for StatefulSets) with zero collisions and parent/subchart alignment', () => {
  for (const relName of ['a'.repeat(53), `kubea-${'b'.repeat(47)}`]) {
    const docs = renderDocs(
      ['--set', 'valkey.mode=sentinel', '--set', 'legacyMigration.enabled=true', '--set', 'legacyMigration.existingClaim=old-pvc'],
      relName,
      `Case 16 ${relName.slice(0, 12)}`,
    );
    const seen = new Set();
    for (const doc of docs) {
      assert.ok(doc.name.length <= 63, `${doc.kind}/${doc.name} exceeds 63 chars (${doc.name.length})`);
      if (doc.kind === 'StatefulSet') {
        assert.ok(doc.name.length <= 59, `StatefulSet/${doc.name} exceeds 59 chars (${doc.name.length})`);
      }
      const key = `${doc.kind}/${doc.name}`;
      assert.equal(seen.has(key), false, `Duplicate resource name detected: ${key}`);
      seen.add(key);
    }

    const svcNames = new Set(findAllDocs(docs, 'Service').map((d) => d.name));
    const stsDocs = findAllDocs(docs, 'StatefulSet');
    const stsNames = new Set(stsDocs.map((d) => d.name));
    const secret = findAllDocs(docs, 'Secret')[0];
    assert.ok(secret);
    for (const sts of stsDocs) {
      assert.match(sts.raw, new RegExp(`name:\\s*${secret.name}\\b`), `StatefulSet/${sts.name} must reference parent Secret/${secret.name}`);
    }

    const cm = findAllDocs(docs, 'ConfigMap').find((d) => d.name.endsWith('-config') && !d.name.endsWith('-valkey-config'));
    assert.ok(cm, 'Parent ConfigMap must exist');
    const mainCfg = extractConfigSection(cm.raw, 'config.yaml');
    const dumpCfg = extractConfigSection(cm.raw, 'config-dump.yaml');

    const pgHost = mainCfg.match(/^\s+host:\s*(\S+)/m)?.[1];
    assert.ok(pgHost && svcNames.has(pgHost) && stsNames.has(pgHost), `PostgreSQL host ${pgHost} must match rendered Service/StatefulSet`);

    const rustfsEndpoint = dumpCfg.match(/^\s+endpoint:\s*([^:\s]+):9000\b/m)?.[1];
    assert.ok(rustfsEndpoint && svcNames.has(rustfsEndpoint) && stsNames.has(rustfsEndpoint), `RustFS endpoint ${rustfsEndpoint} must match rendered Service/StatefulSet`);

    const sentinelAddrs = [...mainCfg.matchAll(/^\s+-\s+([^:\s]+):26379\b/gm)].map((m) => m[1]);
    assert.equal(sentinelAddrs.length, 3);
    for (const fqdn of sentinelAddrs) {
      const [podName, headlessSvc] = fqdn.split('.');
      assert.ok(svcNames.has(headlessSvc), `Sentinel headless service ${headlessSvc} must exist`);
      assert.ok(stsNames.has(podName.replace(/-\d+$/, '')), `Sentinel pod ${podName} must belong to rendered StatefulSet`);
    }

    const serverDeploy = findAllDocs(docs, 'Deployment').find((d) => !d.name.endsWith('-agent-sidecar'));
    assert.ok(serverDeploy);
    const waitLine = serverDeploy.raw.match(/for target in ([^\r\n;]+); do/)?.[1] || '';
    for (const target of waitLine.trim().split(/\s+/)) {
      const host = target.split(':')[0];
      assert.ok(svcNames.has(host), `wait-for-deps target ${host} must match rendered Service`);
    }
  }
});

// Case 17: Middleware baseline tuning parameters, overrides, /dev/shm, Valkey Sentinel anti-affinity & RustFS env
runCase('Case 17: Middleware baseline tuning defaults, overrides, /dev/shm, Sentinel podAntiAffinity, and schema guardrails', () => {
  const defaultDocs = renderDocs([], 'kubea', 'Case 17 default');

  const pgSts = findDoc(defaultDocs, 'StatefulSet', 'kubea-postgresql');
  assert.ok(pgSts);
  assert.match(pgSts.raw, /terminationGracePeriodSeconds:\s*60\b/);
  assert.match(pgSts.raw, /mountPath:\s*\/dev\/shm\b/);
  assert.match(pgSts.raw, /medium:\s*Memory\b/);
  assert.match(pgSts.raw, /sizeLimit:\s*"256Mi"/);
  assert.match(pgSts.raw, /memory:\s*512Mi\b/);
  for (const guc of [
    'autovacuum_analyze_scale_factor=0.05',
    'autovacuum_vacuum_scale_factor=0.1',
    'checkpoint_completion_target=0.9',
    'effective_cache_size=1536MB',
    'effective_io_concurrency=200',
    'idle_in_transaction_session_timeout=60000',
    'log_min_duration_statement=1000',
    'maintenance_work_mem=128MB',
    'max_connections=200',
    'max_wal_size=1GB',
    'min_wal_size=256MB',
    'random_page_cost=1.1',
    'shared_buffers=512MB',
    'wal_buffers=16MB',
    'work_mem=8MB',
  ]) {
    assert.ok(pgSts.raw.includes(guc), `PostgreSQL default args missing ${guc}`);
  }

  const pgOverrideDocs = renderDocs([
      '--set',
      'postgresql.config.shared_buffers=1GB',
      '--set',
      'postgresql.config.log_min_duration_statement=0',
      '--set',
      'postgresql.config.random_page_cost=null',
      '--set',
      'postgresql.shmVolume.enabled=false',
      '--set',
      'postgresql.extraArgs[0]=-c',
      '--set',
      'postgresql.extraArgs[1]=max_connections=300',
    ]);
  const pgOverrideSts = findDoc(pgOverrideDocs, 'StatefulSet', 'kubea-postgresql');
  assert.ok(pgOverrideSts);
  assert.match(pgOverrideSts.raw, /shared_buffers=1GB/);
  assert.match(pgOverrideSts.raw, /log_min_duration_statement=0/);
  assert.match(pgOverrideSts.raw, /work_mem=8MB/);
  assert.doesNotMatch(pgOverrideSts.raw, /random_page_cost=/);
  assert.doesNotMatch(pgOverrideSts.raw, /mountPath:\s*\/dev\/shm\b/);
  assert.ok(
    pgOverrideSts.raw.indexOf('max_connections=300') > pgOverrideSts.raw.indexOf('work_mem=8MB'),
    'postgresql.extraArgs must append after postgresql.config',
  );

  const valkeyCm = findDoc(defaultDocs, 'ConfigMap', 'kubea-valkey-config');
  assert.ok(valkeyCm);
  for (const line of [
    'maxmemory 768mb',
    'maxmemory-policy noeviction',
    'save ""',
    'appendonly yes',
    'appendfsync everysec',
    'no-appendfsync-on-rewrite yes',
    'auto-aof-rewrite-percentage 100',
    'auto-aof-rewrite-min-size 64mb',
    'aof-use-rdb-preamble yes',
    'activedefrag yes',
    'lazyfree-lazy-expire yes',
    'lazyfree-lazy-server-del yes',
    'replica-lazy-flush yes',
    'tcp-keepalive 60',
    'timeout 0',
    'repl-backlog-size 16mb',
    'client-output-buffer-limit replica 256mb 64mb 60',
    'slowlog-log-slower-than 10000',
    'slowlog-max-len 128',
  ]) {
    assert.ok(valkeyCm.raw.includes(line), `Valkey default config missing: ${line}`);
  }

  const valkeyOverrideDocs = renderDocs(['--set', 'valkey.config.maxmemory=0', '--set', 'valkey.config.save[0]=900 1']);
  const valkeyOverrideCm = findDoc(valkeyOverrideDocs, 'ConfigMap', 'kubea-valkey-config');
  assert.ok(valkeyOverrideCm);
  assert.doesNotMatch(valkeyOverrideCm.raw, /^\s+maxmemory\s/m);
  assert.match(valkeyOverrideCm.raw, /^\s+save 900 1\b/m);

  const sentinelSoft = renderDocs(['--set', 'valkey.mode=sentinel'], 'kubea', 'Case 17 sentinel soft');
  const softAffinityPattern = /podAffinityTerm:\r?\n\s+labelSelector:\r?\n\s+matchLabels:\r?\n\s+app\.kubernetes\.io\/name:/;
  for (const stsName of ['kubea-valkey', 'kubea-valkey-sentinel']) {
    const stsDoc = findDoc(sentinelSoft, 'StatefulSet', stsName);
    assert.match(stsDoc.raw, softAffinityPattern);
    const terms = stsDoc.obj?.spec?.template?.spec?.affinity?.podAntiAffinity?.preferredDuringSchedulingIgnoredDuringExecution || [];
    assert.equal(terms.length, 1, `${stsName} must render 1 preferred podAntiAffinity term`);
    assert.ok(Object.keys(terms[0]?.podAffinityTerm?.labelSelector?.matchLabels || {}).length > 0, `${stsName} soft podAntiAffinity missing matchLabels`);
  }
  const sentinelHard = renderDocs(['--set', 'valkey.mode=sentinel', '--set', 'valkey.podAntiAffinity=hard'], 'kubea', 'Case 17 sentinel hard');
  const hardAffinityPattern = /requiredDuringSchedulingIgnoredDuringExecution:\r?\n\s+- labelSelector:\r?\n\s+matchLabels:\r?\n\s+app\.kubernetes\.io\/name:/;
  for (const stsName of ['kubea-valkey', 'kubea-valkey-sentinel']) {
    const stsDoc = findDoc(sentinelHard, 'StatefulSet', stsName);
    assert.match(stsDoc.raw, hardAffinityPattern);
    const terms = stsDoc.obj?.spec?.template?.spec?.affinity?.podAntiAffinity?.requiredDuringSchedulingIgnoredDuringExecution || [];
    assert.equal(terms.length, 1, `${stsName} must render 1 required podAntiAffinity term`);
    assert.ok(Object.keys(terms[0]?.labelSelector?.matchLabels || {}).length > 0, `${stsName} hard podAntiAffinity missing matchLabels`);
  }
  const sentinelOff = renderDocs(['--set', 'valkey.mode=sentinel', '--set', 'valkey.podAntiAffinity=off'], 'kubea', 'Case 17 sentinel off');
  assert.doesNotMatch(findDoc(sentinelOff, 'StatefulSet', 'kubea-valkey').raw, /podAntiAffinity:/);
  assert.doesNotMatch(findDoc(sentinelOff, 'StatefulSet', 'kubea-valkey-sentinel').raw, /podAntiAffinity:/);

  const rustfsSts = findDoc(defaultDocs, 'StatefulSet', 'kubea-rustfs');
  assert.ok(rustfsSts);
  assert.match(rustfsSts.raw, /terminationGracePeriodSeconds:\s*60\b/);
  for (const [envName, envVal] of [
    ['RUSTFS_BUFFER_PROFILE', 'GeneralPurpose'],
    ['RUSTFS_ALLOCATOR_RECLAIM_ENABLED', 'true'],
    ['RUSTFS_ALLOCATOR_RECLAIM_INTERVAL_SECS', '30'],
    ['RUSTFS_ALLOCATOR_RECLAIM_IDLE_INTERVALS', '3'],
    ['RUSTFS_ALLOCATOR_RECLAIM_FORCE', 'true'],
    ['RUSTFS_OBS_ENVIRONMENT', 'production'],
    ['RUSTFS_OBS_LOGGER_LEVEL', 'warn'],
  ]) {
    assert.match(extractEnvBlock(rustfsSts.raw, envName), new RegExp(`value:\\s*"${envVal}"`));
  }

  const rustfsOverrideDocs = renderDocs(['--set', 'rustfs.config.bufferProfile=DataAnalytics', '--set', 'rustfs.config.allocatorReclaimEnabled=false']);
  const rustfsOverrideSts = findDoc(rustfsOverrideDocs, 'StatefulSet', 'kubea-rustfs');
  assert.match(extractEnvBlock(rustfsOverrideSts.raw, 'RUSTFS_BUFFER_PROFILE'), /value:\s*"DataAnalytics"/);
  assert.match(extractEnvBlock(rustfsOverrideSts.raw, 'RUSTFS_ALLOCATOR_RECLAIM_ENABLED'), /value:\s*"false"/);

  let schemaRejected = false;
  try {
    renderHelm(['--set', 'rustfs.config.bufferProfile=InvalidProfile']);
  } catch {
    schemaRejected = true;
  }
  assert.equal(schemaRejected, true, 'Invalid rustfs.config.bufferProfile must be rejected by values.schema.json');
});

// Case 18: App Market opt-in host /etc/hosts (File), custom S3 bucket, image retention, optional hostAliases, and schema guardrails
runCase('Case 18: App Market opt-in host /etc/hosts (type File), KUBEA_MARKET_S3_BUCKET, KUBEA_MARKET_IMAGE_RETENTION_DAYS, server.hostAliases, and schema guardrails', () => {
  const docs = renderDocs([
    '--set',
    'server.mountHostEtcHosts=true',
    '--set',
    'integrations.market.bucketName=custom-market-bucket',
    '--set',
    'server.market.imageRetentionDays=0',
    '--set',
    'server.hostAliases[0].ip=192.0.2.10',
    '--set',
    'server.hostAliases[0].hostnames[0]=registry.example.com',
  ]);
  const deploy = findDoc(docs, 'Deployment', 'kubea');
  assert.ok(deploy);
  assert.match(deploy.raw, /- name:\s*KUBEA_HOST_ETC_HOSTS_PATH\r?\n\s+value:\s*"\/etc\/kubea-host-hosts"/);
  assert.match(deploy.raw, /mountPath:\s*\/etc\/kubea-host-hosts\r?\n\s+readOnly:\s*true\b/);
  assert.match(deploy.raw, /hostPath:\r?\n\s+path:\s*\/etc\/hosts\r?\n\s+type:\s*File\b/);
  assert.doesNotMatch(deploy.raw, /FileOrCreate/);
  assert.match(deploy.raw, /- name:\s*KUBEA_MARKET_S3_BUCKET\r?\n\s+value:\s*"custom-market-bucket"/);
  assert.match(deploy.raw, /- name:\s*KUBEA_MARKET_IMAGE_RETENTION_DAYS\r?\n\s+value:\s*"0"/);
  assert.deepEqual(deploy.obj?.spec?.template?.spec?.hostAliases, [
    { ip: '192.0.2.10', hostnames: ['registry.example.com'] },
  ]);

  const customDaysDocs = renderDocs(['--set', 'server.market.imageRetentionDays=30']);
  const customDaysDeploy = findDoc(customDaysDocs, 'Deployment', 'kubea');
  assert.ok(customDaysDeploy);
  assert.match(customDaysDeploy.raw, /- name:\s*KUBEA_MARKET_IMAGE_RETENTION_DAYS\r?\n\s+value:\s*"30"/);

  for (const badArgs of [
    ['--set', 'integrations.market.bucketName='],
    ['--set-string', 'server.mountHostEtcHosts=notabool'],
    ['--set', 'server.market.imageRetentionDays=-1'],
    ['--set', 'server.market.imageRetentionDays=3651'],
    ['--set', 'server.market.unknownKey=1'],
    ['--set', 'server.hostAliases[0].ip=', '--set', 'server.hostAliases[0].hostnames[0]=registry.example.com'],
  ]) {
    let rejected = false;
    try {
      renderHelm(badArgs);
    } catch {
      rejected = true;
    }
    assert.equal(rejected, true, `values.schema.json must reject ${badArgs.join(' ')}`);
  }
});

// Case 19: kubea-system install isolates self resources while business settings stay on the app namespace
runCase('Case 19: kubea-system install isolates self resources (Service/kubea, :30199) and targets the app namespace, not the release namespace', () => {
  const docs = renderDocs(['-n', 'kubea-system'], 'kubea', 'Case 19 kubea-system');

  const svc = findDoc(docs, 'Service', 'kubea');
  const extSvc = findDoc(docs, 'Service', 'kubea-external');
  assert.ok(svc && extSvc, 'kubea-system must render Service/kubea and Service/kubea-external');
  assert.match(extSvc.raw, /nodePort:\s*30199\b/);
  assert.doesNotMatch(extSvc.raw, /nodePort:\s*30099\b/);
  assert.doesNotMatch(extSvc.raw, /port:\s*19191\b/);

  assert.ok(findDoc(docs, 'ClusterRole', 'kubea-system-kubea'));
  assertSidecarNoneLock(docs, 'Case 19 kubea-system');

  const serverDeploy = findDoc(docs, 'Deployment', 'kubea');
  assert.match(extractEnvBlock(serverDeploy.raw, 'KUBEA_APP_NAMESPACE'), /value:\s*"default"/);

  const cm = findDoc(docs, 'ConfigMap', 'kubea-config');
  assert.ok(cm);
  const dumpCfg = extractConfigSection(cm.raw, 'config-dump.yaml');
  assert.match(dumpCfg, /^\s+service_namespace:\s*kubea-system\b/m);
  assert.match(dumpCfg, /^\s+service_name:\s*kubea\b/m);
  assert.match(dumpCfg, /^\s+webhook_config_name:\s*zz-kubea-system-kubea-oom-injector\b/m);
  assert.match(dumpCfg, /^\s+callback_url:\s*http:\/\/kubea\.kubea-system\.svc:19191\/oom-hook\b/m);
  assert.match(dumpCfg, /^\s+target_namespaces:\r?\n\s+- default\b/m);

  // An empty targetNamespaces list falls back to server.appNamespace rather than .Release.Namespace
  const emptyTargetDocs = renderDocs(
    [
      '-n', 'kubea-system',
      '--set', 'server.appNamespace=business-apps',
      '--set', 'features.oomAutoDump.query.targetNamespaces={}',
    ],
    'kubea',
    'Case 19 empty fallback',
  );
  assert.match(extractEnvBlock(findDoc(emptyTargetDocs, 'Deployment', 'kubea').raw, 'KUBEA_APP_NAMESPACE'), /value:\s*"business-apps"/);
  const emptyCm = findDoc(emptyTargetDocs, 'ConfigMap', 'kubea-config');
  assert.match(extractConfigSection(emptyCm.raw, 'config-dump.yaml'), /^\s+target_namespaces:\r?\n\s+- business-apps\b/m);
});

// Case 20: PVC retainOnUninstall adds helm.sh/resource-policy=keep by default and omits when explicitly false
runCase('Case 20: PVC retainOnUninstall injects helm.sh/resource-policy=keep across sidecar & subcharts and preserves explicit false', () => {
  const keepDocs = renderDocs(['-n', 'kubea-system', '--set', 'valkey.mode=sentinel'], 'kubea', 'Case 20 retainOnUninstall=true');
  const sidecarPvc = findDoc(keepDocs, 'PersistentVolumeClaim', 'kubea-sidecar-data');
  assert.ok(sidecarPvc);
  assert.equal(sidecarPvc.obj?.metadata?.annotations?.['helm.sh/resource-policy'], 'keep');
  for (const stsName of ['kubea-postgresql', 'kubea-valkey', 'kubea-valkey-sentinel', 'kubea-rustfs']) {
    const sts = findDoc(keepDocs, 'StatefulSet', stsName);
    assert.ok(sts);
    assert.equal(sts.obj?.spec?.volumeClaimTemplates?.[0]?.metadata?.annotations?.['helm.sh/resource-policy'], 'keep', `${stsName} VCT must retain on uninstall`);
  }

  const noRetainDocs = renderDocs(
    [
      '-n', 'kubea-system',
      '--set', 'valkey.mode=sentinel',
      '--set', 'sidecar.persistence.retainOnUninstall=false',
      '--set', 'postgresql.persistence.retainOnUninstall=false',
      '--set', 'valkey.persistence.retainOnUninstall=false',
      '--set', 'valkey.sentinel.persistence.retainOnUninstall=false',
      '--set', 'rustfs.persistence.retainOnUninstall=false',
    ],
    'kubea',
    'Case 20 retainOnUninstall=false',
  );
  const noSidecarPvc = findDoc(noRetainDocs, 'PersistentVolumeClaim', 'kubea-sidecar-data');
  assert.equal(noSidecarPvc.obj?.metadata?.annotations?.['helm.sh/resource-policy'], undefined);
  for (const stsName of ['kubea-postgresql', 'kubea-valkey', 'kubea-valkey-sentinel', 'kubea-rustfs']) {
    const sts = findDoc(noRetainDocs, 'StatefulSet', stsName);
    assert.ok(sts);
    const vctAnnotations = sts.obj?.spec?.volumeClaimTemplates?.[0]?.metadata?.annotations || {};
    assert.equal(vctAnnotations['helm.sh/resource-policy'], undefined, `${stsName} with retainOnUninstall=false must omit helm.sh/resource-policy`);
  }
});

// Case 21: ConfigMap-only legacyMigration omits /app/data PVC & --require-legacy-dir while enforcing strict guardrails
runCase('Case 21: ConfigMap-only legacyMigration omits /app/data PVC & --require-legacy-dir while enforcing strict guardrails', () => {
  const cmMigDocs = renderDocs(
    ['-n', 'kubea-system', '--set', 'legacyMigration.enabled=true', '--set', 'legacyMigration.migrateOnly=true', '--set', 'legacyMigration.requireLegacyDir=false', '--set', 'legacyMigration.existingClaim='],
    'kubea',
    'Case 21 cmOnlyMigration',
  );
  const job = findDoc(cmMigDocs, 'Job', 'kubea-legacy-import');
  assert.ok(job, 'Job/kubea-legacy-import must render in ConfigMap-only migration mode');
  assert.match(job.raw, /"--migrate-legacy"/);
  assert.doesNotMatch(job.raw, /"--require-legacy-dir"/);
  assert.doesNotMatch(job.raw, /mountPath:\s*\/app\/data\b/);
  assert.doesNotMatch(job.raw, /persistentVolumeClaim:/);
  assert.match(job.raw, /name:\s*wait-for-pg\b/);
  assert.match(job.raw, /value:\s*"kubea-postgresql"/);

  let strictRejected = false;
  let strictStderr = '';
  try {
    renderHelm(['--set', 'legacyMigration.enabled=true', '--set', 'legacyMigration.requireLegacyDir=true', '--set', 'legacyMigration.existingClaim=']);
  } catch (err) {
    strictRejected = true;
    strictStderr = String(err?.stderr || err?.message || '');
  }
  assert.equal(strictRejected, true, 'requireLegacyDir=true with empty existingClaim must still fail');
  assert.match(strictStderr, /legacyMigration\.existingClaim/);
});

runSidecarHaContractCases({ renderDocs, runCase });
runP3RouterContractCases({ renderDocs, runCase });
runCase('NOTES.txt references match values.yaml paths', () => {
  runNotesValuesContractCheck();
});

validateAllRenderedSchemas();
console.log('All Helm contract cases passed.');

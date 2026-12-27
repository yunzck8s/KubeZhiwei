import assert from 'node:assert/strict';
import {
  extractEnvBlock,
  findAllDocs,
  findDoc,
  renderHelm,
} from './helm-contract-lib.mjs';

const SIDECAR_FORBIDDEN_RE =
  /\b(?:secrets|serviceaccounts|roles|rolebindings|clusterroles|clusterrolebindings|customresourcedefinitions|mutatingwebhookconfigurations|validatingwebhookconfigurations)\b/;

export function assertSidecarBaseExclusions(sidecarCR, label) {
  assert.ok(sidecarCR, `${label}: Sidecar ClusterRole must exist`);
  assert.equal(SIDECAR_FORBIDDEN_RE.test(sidecarCR.raw), false, `${label}: Sidecar ClusterRole must exclude secrets/RBAC/CRD/webhooks`);
  for (const r of sidecarCR.obj?.rules || []) {
    if (Array.isArray(r.resources) && r.resources.includes('nodes')) {
      for (const w of ['create', 'update', 'patch', 'delete']) {
        assert.equal(r.verbs.includes(w), false, `${label}: Sidecar ClusterRole must never grant ${w} on nodes`);
      }
    }
  }
}

export function assertSidecarNoneLock(docs, label) {
  const deploy = findAllDocs(docs, 'Deployment').find((d) => d.name.endsWith('-agent-sidecar'));
  assert.ok(deploy, `${label}: Deployment/*-agent-sidecar must exist`);
  assert.equal(deploy.obj?.spec?.template?.spec?.automountServiceAccountToken, false, `${label}: none mode must set automountServiceAccountToken=false`);
  assert.match(extractEnvBlock(deploy.raw, 'K8S_MCP_ENABLED'), /value:\s*"false"/);
  assert.equal(findAllDocs(docs, 'ClusterRole').some((cr) => cr.name.endsWith('-sidecar-readonly')), false, `${label}: none mode must omit Sidecar ClusterRole`);
  assert.equal(findAllDocs(docs, 'ClusterRoleBinding').some((crb) => crb.name.endsWith('-sidecar-readonly-binding') || crb.name.endsWith('-sidecar-ro-binding')), false, `${label}: none mode must omit Sidecar ClusterRoleBinding`);
}

function assertSidecarReadonlyLock(docs, label) {
  const deploy = findDoc(docs, 'Deployment', 'kubea-agent-sidecar');
  assert.ok(deploy, `${label}: Deployment/kubea-agent-sidecar must exist`);
  assert.notEqual(deploy.obj?.spec?.template?.spec?.automountServiceAccountToken, false, `${label}: readonly mode must mount SA token`);
  assert.match(extractEnvBlock(deploy.raw, 'K8S_MCP_ACCESS'), /value:\s*"readonly"/);
  const sidecarCR = findDoc(docs, 'ClusterRole', 'default-kubea-sidecar-readonly');
  assertSidecarBaseExclusions(sidecarCR, label);
  assert.equal(/pods\/exec/.test(sidecarCR.raw), false, `${label}: readonly mode must exclude pods/exec`);
  for (const w of ['create', 'update', 'patch', 'delete']) {
    assert.equal(new RegExp(`"${w}"`).test(sidecarCR.raw), false, `${label}: readonly mode must deny ${w}`);
  }
}

function assertSidecarRecoveryRules(docs, label) {
  const deploy = findDoc(docs, 'Deployment', 'kubea-agent-sidecar');
  assert.ok(deploy, `${label}: Deployment/kubea-agent-sidecar must exist`);
  assert.notEqual(deploy.obj?.spec?.template?.spec?.automountServiceAccountToken, false, `${label}: recovery mode must mount SA token`);
  const sidecarCR = findDoc(docs, 'ClusterRole', 'default-kubea-sidecar-readonly');
  assertSidecarBaseExclusions(sidecarCR, label);
  const sidecarRules = sidecarCR.obj?.rules || [];
  const fullCrud = ['get', 'list', 'watch', 'create', 'update', 'patch', 'delete'];
  const recoveryTargets = [
    ['', 'pods'], ['', 'configmaps'], ['', 'services'], ['', 'persistentvolumeclaims'],
    ['apps', 'deployments'], ['apps', 'statefulsets'], ['apps', 'daemonsets'], ['apps', 'replicasets'],
    ['batch', 'jobs'], ['batch', 'cronjobs'], ['networking.k8s.io', 'ingresses'], ['networking.k8s.io', 'networkpolicies'],
    ['autoscaling', 'horizontalpodautoscalers'], ['policy', 'poddisruptionbudgets'],
    ['velero.io', 'schedules'], ['velero.io', 'backups'], ['velero.io', 'restores'],
  ];
  for (const [group, resource] of recoveryTargets) {
    const matched = sidecarRules.some(
      (r) => r.apiGroups?.includes(group) && r.resources?.includes(resource) && fullCrud.every((v) => r.verbs?.includes(v)),
    );
    assert.ok(matched, `${label}: Sidecar recovery ClusterRole missing full CRUD for ${group || 'core'}/${resource}`);
  }
  const execRule = sidecarRules.find((r) => r.resources?.includes('pods/exec'));
  assert.ok(execRule && ['get', 'create'].every((v) => execRule.verbs.includes(v)), `${label}: Sidecar recovery ClusterRole must allow pods/exec get+create`);
  const scaleRule = sidecarRules.find((r) => r.resources?.includes('deployments/scale') && r.resources?.includes('statefulsets/scale'));
  assert.ok(scaleRule && ['get', 'update', 'patch'].every((v) => scaleRule.verbs.includes(v)), `${label}: Sidecar recovery ClusterRole must allow scale get/update/patch`);
}

export function runSidecarHaContractCases({ renderDocs, runCase }) {
  // Case 22: sidecar.rbac.mode matrix (none default, readonly, recovery) & schema guardrails
  runCase('Case 22: sidecar.rbac.mode matrix (none default, readonly, recovery) enforces zero-RBAC default, strict exclusions, and rejects invalid mode', () => {
    const noneDefaultDocs = renderDocs([], 'kubea', 'Case 22 none default');
    assertSidecarNoneLock(noneDefaultDocs, 'Case 22 none default');

    const noneOverrideDocs = renderDocs(['--set', 'sidecar.rbac.mode=none', '--set', 'sidecar.settings.k8sMcpEnabled=true'], 'kubea', 'Case 22 none forces K8S_MCP_ENABLED=false');
    assertSidecarNoneLock(noneOverrideDocs, 'Case 22 none override');

    const roDocs = renderDocs(['--set', 'sidecar.rbac.mode=readonly', '--set', 'sidecar.settings.k8sMcpAccess=readonly', '--set', 'sidecar.settings.k8sMcpEnabled=true'], 'kubea', 'Case 22 readonly');
    assertSidecarReadonlyLock(roDocs, 'Case 22 readonly');
    assert.match(extractEnvBlock(findDoc(roDocs, 'Deployment', 'kubea-agent-sidecar').raw, 'K8S_MCP_ENABLED'), /value:\s*"true"/);

    const recDocs = renderDocs(['--set', 'sidecar.rbac.mode=recovery', '--set', 'sidecar.settings.k8sMcpAccess=full', '--set', 'sidecar.settings.k8sMcpEnabled=true'], 'kubea', 'Case 22 recovery');
    assertSidecarRecoveryRules(recDocs, 'Case 22 recovery');
    assert.match(extractEnvBlock(findDoc(recDocs, 'Deployment', 'kubea-agent-sidecar').raw, 'K8S_MCP_ENABLED'), /value:\s*"true"/);

    let rejected = false;
    try {
      renderHelm(['--set', 'sidecar.rbac.mode=admin']);
    } catch {
      rejected = true;
    }
    assert.equal(rejected, true, 'values.schema.json must reject invalid sidecar.rbac.mode');
  });

  // Case 23: Shared workspace + remote Pi sessions, HA+HPA matrix, and negative guardrails
  runCase('Case 23: Sidecar HA & Pi Harness defaults, multi-replica/HPA/anti-affinity/preStop matrix, and guardrails', () => {
    // Default values (sidecar.ha.enabled=false) preserve legacy single-replica RWO PVC Recreate behavior
    const defaultDocs = renderDocs([], 'kubea', 'Case 23 default');
    const defaultSidecar = findDoc(defaultDocs, 'Deployment', 'kubea-agent-sidecar');
    assert.ok(defaultSidecar, 'Default sidecar Deployment must exist');
    assert.equal(defaultSidecar.obj?.spec?.replicas, 1);
    assert.equal(defaultSidecar.obj?.spec?.strategy?.type, 'Recreate');
    assert.ok(findDoc(defaultDocs, 'PersistentVolumeClaim', 'kubea-sidecar-data'), 'Default sidecar PVC must be created');
    assert.equal(defaultSidecar.obj?.spec?.template?.spec?.volumes?.[0]?.persistentVolumeClaim?.claimName, 'kubea-sidecar-data');
    assert.doesNotMatch(defaultSidecar.raw, /name:\s*AGENT_HARNESS/);
    assert.match(extractEnvBlock(defaultSidecar.raw, 'SIDECAR_SESSION_STORAGE'), /value:\s*"remote"/);
    const localDocs = renderDocs(['--set', 'ha.enabled=false', '--set', 'replicaCount=1'], 'kubea', 'Case 23 non-HA local history');
    const localSidecar = findDoc(localDocs, 'Deployment', 'kubea-agent-sidecar');
    assert.match(extractEnvBlock(localSidecar.raw, 'SIDECAR_SESSION_STORAGE'), /value:\s*"local"/);
    assert.match(extractEnvBlock(defaultSidecar.raw, 'POD_NAME'), /fieldPath:\s*metadata\.name/);
    assert.match(extractEnvBlock(defaultSidecar.raw, 'POD_IP'), /fieldPath:\s*status\.podIP/);
    assert.match(extractEnvBlock(defaultSidecar.raw, 'SIDECAR_ADVERTISE_URL'), /value:\s*"http:\/\/\$\(POD_IP\):19192"/);
    assert.ok(
      defaultSidecar.raw.indexOf('- name: POD_IP') < defaultSidecar.raw.indexOf('- name: SIDECAR_ADVERTISE_URL'),
      'POD_IP must be defined before SIDECAR_ADVERTISE_URL for K8s env expansion',
    );
    const defaultContainer = defaultSidecar.obj?.spec?.template?.spec?.containers?.[0];
    assert.equal(defaultContainer?.livenessProbe?.httpGet?.path, '/healthz');
    assert.equal(defaultContainer?.readinessProbe?.httpGet?.path, '/healthz');
    assert.equal(defaultContainer?.lifecycle, undefined, 'Default single-replica sidecar must not inject HA preStop');
    assert.equal(defaultSidecar.obj?.spec?.template?.spec?.affinity, undefined, 'Default single-replica sidecar must not inject HA podAntiAffinity');
    assert.equal(findDoc(defaultDocs, 'HorizontalPodAutoscaler', 'kubea-agent-sidecar'), undefined, 'Default values must not render Sidecar HPA');
    assert.equal(defaultSidecar.obj?.metadata?.labels?.['app.kubernetes.io/name'], 'kubea');
    assert.equal(defaultSidecar.obj?.metadata?.labels?.['app.kubernetes.io/part-of'], 'kubea');

    const sharedHa = [
      '--set', 'sidecar.ha.enabled=true',
      '--set', 'sidecar.persistence.existingClaim=sidecar-shared',
      '--set', 'sidecar.persistence.accessModes[0]=ReadWriteMany',
    ];
    const assertSharedData = (sidecar) => {
      const pod = sidecar.obj.spec.template.spec;
      assert.deepEqual(pod.volumes.find(v => v.name === 'data'), {
        name: 'data', persistentVolumeClaim: { claimName: 'sidecar-shared' },
      });
      assert.ok(pod.containers[0].volumeMounts.some(v => v.name === 'data' && v.mountPath === '/app/data'));
      assert.match(extractEnvBlock(sidecar.raw, 'SIDECAR_SESSION_STORAGE'), /value:\s*"remote"/);
    };
    const haDocs = renderDocs(
      [
        ...sharedHa,
        '--set', 'sidecar.replicaCount=2',
        '--set', 'sidecar.harness.defaultEngine=unknown',
        '--set', 'sidecar.autoscaling.enabled=true',
      ],
      'kubea',
      'Case 23 sidecar HA + HPA',
    );
    const haSidecar = findDoc(haDocs, 'Deployment', 'kubea-agent-sidecar');
    assert.ok(haSidecar, 'HA sidecar Deployment must exist');
    assert.equal(haSidecar.obj?.spec?.replicas, undefined, 'spec.replicas must be omitted when HPA owns scaling');
    assert.equal(haSidecar.obj?.spec?.strategy?.type, 'RollingUpdate');
    assert.equal(haSidecar.obj?.spec?.strategy?.rollingUpdate?.maxUnavailable, 0);
    assert.equal(haSidecar.obj?.spec?.strategy?.rollingUpdate?.maxSurge, 1);
    assert.equal(findDoc(haDocs, 'PersistentVolumeClaim', 'kubea-sidecar-data'), undefined, 'HA sidecar must not create unused RWO PVC');
    assertSharedData(haSidecar);
    assert.doesNotMatch(haSidecar.raw, /name:\s*AGENT_HARNESS/);
    assert.match(extractEnvBlock(haSidecar.raw, 'POD_NAME'), /fieldPath:\s*metadata\.name/);
    assert.match(extractEnvBlock(haSidecar.raw, 'POD_IP'), /fieldPath:\s*status\.podIP/);
    assert.match(extractEnvBlock(haSidecar.raw, 'SIDECAR_ADVERTISE_URL'), /value:\s*"http:\/\/\$\(POD_IP\):19192"/);
    const haContainer = haSidecar.obj?.spec?.template?.spec?.containers?.[0];
    assert.equal(haContainer?.livenessProbe?.httpGet?.path, '/healthz');
    assert.equal(haContainer?.readinessProbe?.httpGet?.path, '/readyz');
    assert.deepEqual(haContainer?.lifecycle?.preStop?.exec?.command, ['/bin/sh', '-c', 'sleep 5']);
    const prefTerms = haSidecar.obj?.spec?.template?.spec?.affinity?.podAntiAffinity?.preferredDuringSchedulingIgnoredDuringExecution || [];
    assert.equal(prefTerms.length, 1, 'HA sidecar default podAntiAffinity=preferred must render 1 term');
    assert.deepEqual(prefTerms[0]?.podAffinityTerm?.labelSelector?.matchLabels, {
      app: 'kubea-agent-sidecar',
      'app.kubernetes.io/instance': 'kubea',
      'app.kubernetes.io/component': 'agent-sidecar',
    });
    assert.equal(haSidecar.obj?.metadata?.labels?.['app.kubernetes.io/name'], 'kubea');
    assert.equal(haSidecar.obj?.metadata?.labels?.['app.kubernetes.io/part-of'], 'kubea');
    assert.equal(findDoc(haDocs, 'ClusterRole', 'default-kubea-sidecar-readonly'), undefined, 'Default zero-RBAC sidecar mode must omit ClusterRole');
    const haReadonlyDocs = renderDocs([...sharedHa, '--set', 'sidecar.rbac.mode=readonly'], 'kubea', 'Case 23 sidecar HA readonly RBAC name stability');
    assert.ok(findDoc(haReadonlyDocs, 'ClusterRole', 'default-kubea-sidecar-readonly'), 'Sidecar ClusterRole name must stay stable when explicitly enabled');

    const hpa = findDoc(haDocs, 'HorizontalPodAutoscaler', 'kubea-agent-sidecar');
    assert.ok(hpa, 'HorizontalPodAutoscaler/kubea-agent-sidecar must be rendered when sidecar HA + autoscaling enabled');
    assert.equal(hpa.obj?.apiVersion, 'autoscaling/v2');
    assert.equal(hpa.obj?.spec?.scaleTargetRef?.kind, 'Deployment');
    assert.equal(hpa.obj?.spec?.scaleTargetRef?.name, 'kubea-agent-sidecar');
    assert.equal(hpa.obj?.spec?.minReplicas, 2);
    assert.equal(hpa.obj?.spec?.maxReplicas, 6);
    assert.equal(hpa.obj?.spec?.metrics?.length, 2);
    assert.equal(hpa.obj?.spec?.metrics?.[0]?.resource?.name, 'cpu');
    assert.equal(hpa.obj?.spec?.metrics?.[0]?.resource?.target?.averageUtilization, 75);
    assert.equal(hpa.obj?.spec?.metrics?.[1]?.resource?.name, 'memory');
    assert.equal(hpa.obj?.spec?.metrics?.[1]?.resource?.target?.averageUtilization, 80);

    // Explicit replicaCount without autoscaling, required anti-affinity, drainSleepSeconds=0, and none anti-affinity
    const fixedHaDocs = renderDocs(
      [
        ...sharedHa,
        '--set', 'sidecar.replicaCount=3',
        '--set', 'sidecar.podAntiAffinity=required',
        '--set', 'sidecar.drainSleepSeconds=0',
        '--set', 'sidecar.updateStrategy.type=Recreate',
      ],
      'kubea',
      'Case 23 fixed HA',
    );
    const fixedHaSidecar = findDoc(fixedHaDocs, 'Deployment', 'kubea-agent-sidecar');
    assert.ok(fixedHaSidecar);
    assertSharedData(fixedHaSidecar);
    assert.doesNotMatch(fixedHaSidecar.raw, /name:\s*AGENT_HARNESS/);

    // Existing Helm values are accepted, but cannot select an engine.
    const rollbackDocs = renderDocs(
      [...sharedHa, '--set', 'sidecar.harness.defaultEngine=claude'],
      'kubea',
      'Case 23 legacy claude rollback override',
    );
    assert.doesNotMatch(findDoc(rollbackDocs, 'Deployment', 'kubea-agent-sidecar').raw, /name:\s*AGENT_HARNESS/);
    assert.equal(fixedHaSidecar.obj?.spec?.replicas, 3);
    assert.equal(fixedHaSidecar.obj?.spec?.strategy?.type, 'RollingUpdate', 'HA mode must force RollingUpdate even if updateStrategy.type=Recreate');
    assert.equal(fixedHaSidecar.obj?.spec?.template?.spec?.containers?.[0]?.lifecycle, undefined, 'drainSleepSeconds=0 must omit preStop');
    const reqTerms = fixedHaSidecar.obj?.spec?.template?.spec?.affinity?.podAntiAffinity?.requiredDuringSchedulingIgnoredDuringExecution || [];
    assert.equal(reqTerms.length, 1);
    assert.equal(reqTerms[0]?.labelSelector?.matchLabels?.app, 'kubea-agent-sidecar');
    assert.equal(findDoc(fixedHaDocs, 'HorizontalPodAutoscaler', 'kubea-agent-sidecar'), undefined);

    const noAffinityDocs = renderDocs([...sharedHa, '--set', 'sidecar.podAntiAffinity=none'], 'kubea', 'Case 23 no anti-affinity');
    assert.equal(findDoc(noAffinityDocs, 'Deployment', 'kubea-agent-sidecar').obj?.spec?.template?.spec?.affinity, undefined);

    // Migration-only phase must suppress HPA
    const migDocs = renderDocs(
      [
        ...sharedHa,
        '--set', 'sidecar.autoscaling.enabled=true',
        '--set', 'legacyMigration.enabled=true',
        '--set', 'legacyMigration.migrateOnly=true',
        '--set', 'legacyMigration.existingClaim=legacy-kubea-data',
      ],
      'kubea',
      'Case 23 migrateOnly',
    );
    assert.equal(findDoc(migDocs, 'HorizontalPodAutoscaler', 'kubea-agent-sidecar'), undefined, 'migrateOnly must not render Sidecar HPA');

    // Negative validation & schema guardrails
    for (const [label, args, pattern] of [
      ['sidecar.ha.enabled=true without ha.enabled', ['--set', 'sidecar.ha.enabled=true', '--set', 'ha.enabled=false'], /sidecar\.ha\.enabled=true requires ha\.enabled=true/],
      ['sidecar.replicaCount=2 without sidecar.ha.enabled', ['--set', 'sidecar.replicaCount=2'], /requires sidecar\.ha\.enabled=true/],
      ['sidecar.autoscaling.enabled=true without sidecar.ha.enabled', ['--set', 'sidecar.autoscaling.enabled=true'], /requires sidecar\.ha\.enabled=true/],
      ['HA without explicit claim', ['--set', 'sidecar.ha.enabled=true'], /sidecar\.persistence\.existingClaim/],
      ['HA with emptyDir', [...sharedHa, '--set', 'sidecar.persistence.enabled=false'], /sidecar\.persistence\.enabled=true/],
      ['HA with RWO', [...sharedHa, '--set', 'sidecar.persistence.accessModes[0]=ReadWriteOnce'], /requires ReadWriteMany/],
      ['minReplicas > maxReplicas', [...sharedHa, '--set', 'sidecar.autoscaling.enabled=true', '--set', 'sidecar.autoscaling.minReplicas=5', '--set', 'sidecar.autoscaling.maxReplicas=3'], /minReplicas.*must not exceed maxReplicas/],
      ['invalid podAntiAffinity', ['--set', 'sidecar.podAntiAffinity=soft'], /podAntiAffinity|enum/i],
      ['negative drainSleepSeconds', ['--set', 'sidecar.drainSleepSeconds=-1'], /drainSleepSeconds|minimum|greater/i],
    ]) {
      let threw = false;
      let stderr = '';
      try {
        renderHelm(args);
      } catch (err) {
        threw = true;
        stderr = String(err?.stderr || err?.message || '');
      }
      assert.equal(threw, true, `Expected validation failure for ${label}`);
      assert.match(stderr, pattern);
    }
  });
}

# deploy/helm/kubea/AGENTS.md

Directory-scoped guide for editing KubeZhiwei's Helm Chart (`deploy/helm/kubea/`) and embedded subcharts (`charts/{postgresql,valkey,rustfs}/`).

## 1. 5-Way Sync Coupling Map
Any subchart parameter, image tag, or middleware setting change must stay synchronized across:
1. `charts/{postgresql,valkey,rustfs}/values.yaml` (subchart defaults & pinned image tags)
2. `values.yaml` (parent overrides, comments & `global.*` defaults)
3. `values.schema.json` (JSON Schema types, enums & constraints)
4. [`../../docker-compose.ha.yaml`](../../docker-compose.ha.yaml) (local HA integration parity)
5. [`../../../scripts/helm-images.mjs`](../../../scripts/helm-images.mjs) & [`../../../scripts/check-helm.mjs`](../../../scripts/check-helm.mjs) (offline image extraction & contract matrix)

## 2. Naming, Labels & Secret Contract
- **Unified parent overrides**: When any subchart is enabled, `templates/_helpers.tpl` (`kubea.validateConfig`) rejects top-level `nameOverride`, subchart `fullnameOverride`, or subchart `auth.existingSecret`; set `global.fullnameOverride` and `global.existingSecret` instead.
- **Label isolation**: All parent & subchart manifests carry `app.kubernetes.io/part-of: kubea`; subcharts must never set `app: kubea` or `app.kubernetes.io/name: kubea`.
- **Unified Secret keys**: `KUBEA_SECRET_KEY`, `KUBEA_ADMIN_PWD`, `KUBEA_PG_PASSWORD`, `KUBEA_VALKEY_PASSWORD`, `KUBEA_S3_ACCESS_KEY`, `KUBEA_S3_SECRET_KEY`, `KUBEA_AGENT_SIDECAR_TOKEN`, `KUBEA_AGENT_MCP_TOKEN` (`global.existingSecret` or `lookup`-reused `kubea-secrets`).
- **Zero-RBAC Sidecar default**: `sidecar.rbac.mode` defaults to `"none"` (Go-MCP-only sidecar: omits sidecar `ClusterRole`/`ClusterRoleBinding`, sets `automountServiceAccountToken: false` on the Sidecar pod spec, and forces `K8S_MCP_ENABLED="false"`). Explicit `"readonly"` and `"recovery"` modes keep `$sidecarClusterRoleName` stable and strictly exclude secrets, serviceaccounts, RBAC, CRDs, webhooks, and node writes.
- **Explicit `false`/`0` & strict schemas**: Guard optional booleans/numbers in templates with `kindIs "invalid"` so explicit `false` or `0` is preserved; keep `podAntiAffinity` `labelSelector.matchLabels` valid against Kubernetes `v1.PodAffinityTerm`.

## 3. Verification Commands
```powershell
helm lint deploy/helm/kubea --with-subcharts
go test -count=1 ./scripts/helmschema/...
node scripts/check-helm.mjs
```

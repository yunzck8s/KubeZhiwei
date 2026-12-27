---
name: crd-platform-troubleshooting
description: CRD 与平台基础设施组件排查手册（VictoriaMetrics / cert-manager / Velero / Cilium / ArgoCD 等自定义资源与 Operator）
---

## Goal

排查由 CRD 与 Operator 驱动的平台底座问题（监控告警规则未生效、TLS 证书签发/续期失败、Velero 备份异常、Cilium/Istio 策略异常），并严格遵守 KubeZhiwei 凭据脱敏边界。

## Workflow

1. **发现 CRD 生态与实例分布**：
   - 调用 `list_crds`（按 `group` 如 `victoriametrics.com`、`cert-manager.io`、`velero.io`、`cilium.io` 及 `only_with_instances=true` 过滤），确认集群实际安装的 CRD 全名（如 `vmrules.operator.victoriametrics.com`）与实例数量。
2. **只读核查 CR 实例状态与条件**：
   - 调用 `get_custom_resource(crd=..., namespace=...)` 列出实例摘要，再传入 `name` 查看脱敏后的 `status`、`conditions` 与 `cleanYAML`。
   - **注意脱敏边界**：平台工具已对注解及常见凭据字段做 `***REDACTED***` 脱敏（保留 `secretKeyRef.key` 引用键名），切勿尝试绕过读取明文凭据；若发现 `secretKeyRef` 引用的键名或 Secret 名拼写异常可直接指出。
3. **按生态定位 Operator 现场**：
   - **VictoriaMetrics（`VMRule` / `VMAlert` / `VMAgent` / `VMSelect`）**：检查 CR `status.conditions` 是否报 PromQL 语法错误或配置重载失败；用 `get_pod_logs_k8s` / `query_logs` 查看 `vmalert` / `vmagent` / `operator` 容器日志与 `get_events`。
   - **cert-manager（`Certificate` / `CertificateRequest` / `Order` / `Challenge`）**：逐级查看 `Ready` Condition 失败原因（DNS/HTTP01 校验不通、Issuer 未就绪或到期未续签），并结合 `get_k8s_resource(kind="ingress")` 核对域名与 TLS 引用的 `secretName`。
   - **Velero（`Backup` / `Schedule` / `BackupStorageLocation`）**：核对 `BackupStorageLocation` 是否 `Available`、`Backup` 的 `Phase`（`Failed` / `PartiallyFailed`）与失败原因；也可在需要全貌时辅以 `get_inspection_snapshot(domains=["backup_hosts"])`。
   - **Cilium / 网络或策略 CRD**：检查 CR `status` 与对应控制器 Pod 日志和 `get_events`。

## Synthesize Findings

- 将结论锚定在具体的 CR 对象（`<crd>/<ns>/<name>`）、`conditions` 报错原因及对应的 Operator 控制器日志上。
- 严格区分「已确认事实」「推断」「受限未验证」。

## Recommended Remediation Steps

- **规则/CR 配置语法或字段错误**：输出精确的 CR 字段修正建议（保留人工变更审批），不尝试绕过 CRD 权限边界。
- **底座基础设施异常**：对 20 个受保护系统命名空间（如 `vmks`、`monitoring`、`cert-manager`、`velero`、`argocd`）严禁执行任何自动自愈，统一给出人工核查与修复步骤。

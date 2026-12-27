---
name: workload-troubleshooting
description: K8s 工作负载故障排查手册（CrashLoopBackOff / ImagePullBackOff / Pending / 探针 Unhealthy / 配置与 PVC / Native Sidecar 异常）
---

## Goal

定位 Pod 或控制器（Deployment / StatefulSet / DaemonSet / Job / CronJob）无法稳定 `Running/Ready` 的直接诱因与底层配置根因。

## Workflow

1. **对齐状态与退出码语义**：
   - 调用 `get_pod_detail` 查看 `phase`、`conditions`、容器与 Native Sidecar（`isInit=true` 且 `isSidecar=true`）的 `state`、`restartCount` 与 `lastTerminated`（`reason`、`exitCode`）：
     - `Exit 137` + `OOMKilled` → 立即加载 `oom-troubleshooting` 手册。
     - `Exit 143`（`SIGTERM`）：若主容器已 `Completed` 而 Native Sidecar 收到 143 属正常收尾；若业务容器被提前杀，核对 `terminationGracePeriodSeconds` 与 Nacos/preStop 优雅下线。
     - `Exit 1` / `139` / `2`：应用启动报错、配置缺失、panic 或段错误，立刻读取前一次容器日志。
     - `Exit 126` / `127`：镜像权限或启动命令/entrypoint 不存在。
     - `Waiting`: `ImagePullBackOff` / `CreateContainerConfigError` / `CrashLoopBackOff` / `Pending`。
2. **抓取事件与崩溃前日志**：
   - 调用 `get_events` 查看同命名空间 `FailedScheduling`、`FailedMount`、`Failed`、`Unhealthy`、`BackOff`、`FailedCreate` 事件。
   - 对重启或刚退出的 Pod 调用 `get_pod_logs_k8s(namespace, pod, previous=true, tail_lines=150)` 获取崩溃前标准输出；补充 `query_logs` 查看历史时间窗上下文。
3. **下钻控制器、配置与存储依赖**：
   - 调用 `get_k8s_resource(kind="deployment", namespace=..., name=...)` 检查最近 5 个 `ReplicaSet` 版本历史、镜像标签变更、环境变量（`secretKeyRef`/`configMapKeyRef`）与健康检查探针配置。
   - 依事件线索按需下钻：
     - `CreateContainerConfigError` / 启动缺配置 → `get_k8s_resource(kind="configmap", ...)` 核对键名与脱敏配置内容（Secret 仅核对引用键名是否存在）。
     - `CreateContainerError` / 权限拒绝 / 只读文件系统报错（PSS Restricted）→ 核对 Pod/容器 `securityContext`（`runAsNonRoot`、`runAsUser`、`readOnlyRootFilesystem`、`allowPrivilegeEscalation`、`capabilities.drop`、`seccompProfile`）、可写挂载卷（如 `emptyDir`）及命名空间 `pod-security.kubernetes.io/*` 标签。
     - `FailedScheduling` → `get_k8s_resource(kind="node")` + `get_node_metrics` 核对节点资源余量、污点（含 `kubea.io/retired=true:NoSchedule`）、`nodeSelector`/亲和性。
     - `FailedMount` / `Pending` → `get_k8s_resource(kind="pvc", ...)` 核对 PVC 绑定与 StorageClass。
     - `Unhealthy`（就绪/存活探针失败）或服务调用超时 → 核对探针路径/端口与 `initialDelaySeconds` 是否短于冷启动时长；同步调用 `get_k8s_resource(kind="networkpolicy", namespace=...)` 排查 `podSelector`、`ingress`/`egress`（含 DNS 53/UDP+TCP 与探针来源）是否阻断连通性，必要时用 `http_probe_readonly` 只读核验可达性。
   - **OTel 遥测关联与长日志归档召回**：排查慢请求或跨服务报错时，结合 `query_logs` 中的 `trace_id` / `traceId` / `otel.trace_id` 与工作负载 `OTEL_*` 注入配置（严禁改动带 `ValueFrom` 的变量引用）对齐时间窗；若日志或工具返回因 L0 压缩被裁剪并附带 `ref_id`，调用 `recall_archived_output` 按 `ref_id`、`keyword`、`offset`、`limit`（单次上限 `8192` 字节）分段回查原文，不得凭摘要臆测截断部分。
   - **完整日志导出指引**：`query_logs` 与 `get_pod_logs_k8s` 仅用于 ≤ 8 KiB 诊断预览。当用户要求下载/导出完整日志时，直接调用一次 `export_logs`（`source="unified"` 或 `source="k8s_pod"`，支持 `txt|log|csv|jsonl`、单文件上限 `32 MiB` / `100,000` 行）并引导用户点击下载卡片，切勿循环分页查询或把截断文本写入工作区。
   - **多 Pod 结构化批处理关联**：同控制器多个副本同时异常时，按统一时间窗与命名空间并行核对各副本 `lastTerminated`、重启增量、所在节点与 `ReplicaSet` 镜像版本，区分「单节点/存储局部故障」与「版本/配置/策略全量故障」，并明确标注已核查副本数与未覆盖范围。
   - 需要查看跨控制器全貌时调用 `get_workload_topology`。

## Synthesize Findings

- 必须回答清楚「为什么」（例如：`Pending` 是因为 PVC 未绑定还是节点 CPU 不足或污点不匹配；`CrashLoopBackOff` 是因为哪条启动报错、缺哪个 ConfigMap 键还是探针误杀）。
- 严格区分「已确认事实」「推断」「受限未验证」。

## Recommended Remediation Steps

- **单无状态副本偶发卡死 / 探针卡死**：建议重建该 Pod（分诊开放自愈且非隔离取证 Pod 时可用 `remediate_delete_pod`）。
- **无状态 Deployment 连接池僵死 / 配置热加载未生效**：可滚动重启（`remediate_rollout_restart`）。
- **近期发版（ReplicaSet 镜像/参数变更）立刻引发 CrashLoop**：建议回滚至上一稳定 ReplicaSet（`remediate_rollback_deployment`，L2 待批）。
- **配置缺失 / 镜像不存在 / PVC 异常 / StatefulSet 故障**：严禁盲目自动自愈，应先补齐 ConfigMap/Secret/镜像标签或存储配置。

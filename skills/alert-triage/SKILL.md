---
name: alert-triage
description: 通用告警分诊总控手册（按告警类型分流至专项手册、穷尽只读工具证伪假说并收敛根因）
---

## Goal

从一条 firing 告警出发，按领域分流并穷尽只读证据证伪假说，给出可验证的根因判断、影响面评估与分级处置建议。

## Workflow

1. **首查聚合上下文（按告警类型切入）**：
   - **K8s 负载/Pod/节点告警**：调用 `get_alert_context` 获取告警详情、命名空间事件、Pod 状态与近 1 小时错误日志计数。
   - **网关 / SLA / Nginx 告警**（常无 `namespace`/`pod` 标签）：先读取告警 `labels` 与 `annotations`（`service`、`instance`、`path`、`interface_url`、`entrances`、`release_summary`），再调用 `get_sla_error_details` 查看 HTTP 状态码分布、Top Referer、Top UA、Top Client IP 与最新原始请求样本（避免 `get_alert_context` 在缺命名空间时拉取全集群无关事件）。
   - **告警描述模糊或查无上下文**：调用 `list_active_alerts` 核对精确 `fingerprint` 与同时间窗伴随告警（识别级联故障）。

2. **按根因域分流（通过 `Skill` 按名加载对应专项手册）**：
   - **4xx 路由/URL 拼接异常/客户端调用错误/异常大流量/Nginx 网关或 TLS 证书** → `gateway-routing-4xx-troubleshooting`
   - **网关接口变慢 / P95 延迟波动 / 5xx 上游故障 / 499 客户端取消率** → `slow-api-troubleshooting`
   - **Pod OOMKilled / Java 内存溢出 / 内存持续增长** → `oom-troubleshooting`
   - **CrashLoopBackOff / ImagePullBackOff / Pending / Unhealthy 探针 / 配置或 PVC 异常 / Native Sidecar 退出** → `workload-troubleshooting`
   - **NodeNotReady / 磁盘与内存压力 / kubelet / 纳管宿主机资源或服务异常** → `node-host-troubleshooting`
   - **VMRule / VMAlert / cert-manager / Velero / Cilium 等 CRD 平台组件异常** → `crd-platform-troubleshooting`

3. **根因收敛闭环（Stop Criteria，禁止停留在表象）**：
   - 「Pod Pending」「接口 404」「服务慢」只是现象，必须提出具体假说并用只读工具证伪，直到定位到具体配置项、代码/页面、资源瓶颈或下游故障：
     - **无关键字上下文关联日志**：当已拿到底层日志中的 `client_ip`、`trace_id`、`Referer` 或设备标识时，去掉 `keyword` 过滤对同一 `client_ip` 或目标 Pod 在告警时刻 **±30s** 内用 `query_logs` 或 `get_sla_error_details(only_errors=false, client_ip=...)` 拉取相邻请求，捕获前置/降级调用链（如先请求 `/form-api/smartList` 再降级 `/bn/smart`）。
     - **静态页与前端配置实证**：当告警线索指向前端页面、JS 文件或集群内入口 URL 时，使用 `http_probe_readonly(url, search=...)` 检索具体页面或公共组件 JS 中的接口拼接与控件配置。
     - **K8s 配置与发版变更实证**：用 `get_k8s_resource` 核对 `Deployment`（含最近 5 个 `ReplicaSet` 镜像与版本）、`Ingress`、`Service`/`Endpoints`、`ConfigMap`（已脱敏）；对刚重启或崩溃容器用 `get_pod_logs_k8s(previous=true)` 抓上次终止前日志。
     - **全景与主机辅助**：必要时用 `get_inspection_snapshot` 补充 APM 应用健康与 Velero 备份线索，或用 `list_hosts` / `probe_host` 核验关联节点水位。
   - **KubeZhiwei 领域陷阱必查**：
     - Service SLA 在 Nacos/Gateway/Ingress 均未匹配时，会按 URL 路径段回退提取服务名（如 `/mainApi//bn/smart` 被归为 `smart`）；若自动化运维接口返回未找到该服务，须先用 `get_k8s_resource` 核验该微服务是否真实存在，切勿把路径分段当作宕机微服务。
     - 宿主机 Nginx 空域名流量在 SLA 工具中用 `domain="__EMPTY__"` 精确查询，`domain=""` 代表全入口聚合。
     - 带有 `kubea.io/oom-dump=quarantined` 标签的 Pod 为隔离抓包取证副本，正在等待 `jmap` 转储，严禁视为异常副本删除。

4. **噪声判定**：若为已知可忽略静态探测/偶发瞬时抖动且无真实业务设备受影响，说明具体依据；否则按真实业务故障收口。

## Synthesize Findings

- 每条结论必须严格标注归属：
  - **「已确认事实」**：直接来自工具返回的原始指标、状态码、日志、K8s 对象或静态配置。
  - **「推断」**：基于多条事实的合理因果推导，需写明逻辑链与待证点。
  - **「受限未验证」**：仅因当前只读/白名单/工具权限边界无法读取某配置或源码时使用——禁止笼统说「不确定」，必须列出转入「深入追问」后可直接核验的精确 URL、K8s 资源或宿主机命令。
- 明确评估影响面：受影响入口（域名/直连 IP）、单 Pod / 单服务 / 单功能 / 全集群、是否波及真实终端设备或跨副本复现。

## Recommended Remediation Steps

- 给出止血动作在前、长期加固在后的分级建议，按风险从低到高排列。
- **默认保持纯只读建议态**；仅当本次分诊显式开放了受控自愈工具、根因证据确凿、且非外部依赖/客户端 4xx/已知噪声/系统命名空间/有状态负载时，方可**最多调用 1 次**最匹配工具：
  - `remediate_delete_pod`（L1）：仅限单无状态副本异常卡死或探针持续失败，严禁用于隔离取证 Pod（`kubea.io/oom-dump=quarantined`）。
  - `remediate_rollout_restart`（L1）：仅限无状态 Deployment 因热加载失效或连接池僵死需平滑轮换副本。
  - `remediate_scale_deployment`（L2 待批）：仅限高并发积压且节点资源充足时的受限扩容（单次最多 +2）。
  - `remediate_rollback_deployment`（L2 待批）：仅限 `ReplicaSet` 变更时间线与异常窗口精确吻合的近期发版回归。
  - **严禁自愈**：客户端 4xx 拼错路径、中间件/外部依赖故障、StatefulSet/PVC 有状态负载、20 个受保护系统命名空间，以及证据尚属「推断/受限未验证」的场景。

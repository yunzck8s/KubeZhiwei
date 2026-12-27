---
name: slow-api-troubleshooting
description: 接口变慢 / P95 延迟波动 / 5xx 上游错误 / 499 取消率升高排查手册（SLA 概览与错误明细 → 上游/中间件/发版 → 根因收敛）
---

## Goal

定位 KubeZhiwei 网关监控中「接口或服务 SLA 劣化（延迟升高 / 5xx / 499 取消率）」的真实根因，区分应用自身、近期发版、下游中间件、节点资源与客户端行为。

## Workflow

1. **对齐入口与错误分布（先看量纲再定方向）**：
   - 调用 `get_slo_status` 查看目标域名（宿主机空域名入口传 `domain="__EMPTY__"`，全入口聚合传 `""`）的可用率、P95 与 Top 慢/错误接口；对比 `1h` / `24h` / `7d` 区分突发与渐变。
   - **必须调用** `get_sla_error_details`（`domain`、`path`、`time_range="1h"`）：
     - 若失败几乎全为低延迟 **404 / 405 / 401 / 403**（平均耗时数十毫秒且 `upstream_time` 极低），立即通过 `Skill` 加载并转入 `gateway-routing-4xx-troubleshooting`，停止按资源瓶颈排查。
     - 若以 **499** 为主：核对耗时是 `<100ms` 瞬时切换取消还是 `>=1s` 慢取消（客户端因网关/后端响应过慢主动断连，根因仍在后端慢）。
     - 若以 **502 / 503 / 504** 为主：重点核对 `top_upstreams` 是否集中在个别后端实例，以及滚动发布期间优雅上下线（`preStop` 与 Nacos 注销延迟）问题。
     - 若以 **500** 为主：提取 `recent_samples` 中的 `trace_id`、`client_ip` 与 `upstream_host` 下钻应用日志。

2. **关联日志与相邻调用链**：
   - 用 `query_logs` 按 `trace_id` 或告警时间窗检索业务容器与网关日志（关键字 `timeout|deadline exceeded|connection refused|Reset|Exception|ERROR`）。
   - 需要还原调用前因时，去掉 `keyword` 限制按 `client_ip` 或目标 Pod 做 **±30s** 上下文查询，或用 `get_sla_error_details(only_errors=false, client_ip=...)` 还原相邻请求序列。

3. **核查后端服务拓扑、发版变更与 APM**：
   - 先用 `get_k8s_resource`（`kind="deployment"` 或 `kind="ingress"` / `kind="endpoints"`）核对目标服务是否真实存在、最近 5 个 `ReplicaSet` 是否刚发生镜像变更、以及 `Endpoints` 是否存在 `not_ready` 地址（警惕 Service SLA 路径回退产生的假服务名，如 `/mainApi//bn/smart` 提取出 `smart`）。
   - 若定位到具体 Release 或控制器，可用 `get_workload_topology` 查看全量 Pod 分布与健康度。
   - 调用 `get_inspection_snapshot(domains=["sla_apm"])` 补充原生 APM 应用健康审计与异常应用线索。

4. **核查下游中间件与资源饱和度**：
   - 用 `query_logs` 按超时/连接拒绝关键字核查下游 MySQL / Redis / RabbitMQ 等依赖；集群内中间件按普通工作负载排查。
   - 用 `query_metrics` 检查上游 Pod 与所在节点的 CPU 节流（`container_cpu_cfs_throttled_periods_total`）、工作集内存与网络丢包；单 Pod 或单节点异常会表现为特定 `upstream_host` 劣化，资源/中间件瓶颈则会表现为全接口同步劣化。

## Synthesize Findings

- 明确区分：**单接口劣化**（代码慢查询/特定上游/路由） vs **单上游实例劣化**（个别 Pod/节点） vs **全面劣化**（中间件/数据库锁表/集群节点饱和）。
- 量化业务影响：当前可用率 vs 平台 SLO 目标、域名入口 vs 直连 IP 入口受影响范围、5xx 与 499 各自占比。
- 严格区分「已确认事实」、「推断」与「受限未验证」。

## Recommended Remediation Steps

- **近期发版引入（ReplicaSet 时间线吻合）**：低风险建议灰度切流或使用 `remediate_rollback_deployment`（L2 待批）回滚上一版本。
- **下游中间件瓶颈**：优先恢复中间件连接/慢查询/主从状态，不盲目重启无辜业务网关。
- **单个僵死副本（单 upstream_host 持续报错）**：可建议重建该 Pod 或 `remediate_delete_pod`（L1）。
- **纯算力饱和（CPU 节流且副本健康）**：建议水平扩容（或 `remediate_scale_deployment` L2 待批）。

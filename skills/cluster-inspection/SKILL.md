---
name: cluster-inspection
description: 全集群与业务五域全景巡检手册（单次全景快照 + 定向深查 + 单一源巡检报告规范）
---

## Goal

在有限轮次内完成集群基础设施（节点/资源/备份/纳管主机）与上层业务（工作负载/活跃告警/网关 SLA 与 APM）的全景健康巡检，输出可机读健康等级、纯文本摘要与分优先级处置建议。

## Workflow

1. **全景快照（必选首步，仅调 1 次）**：
   - 调用 `get_inspection_snapshot`（默认 `window="24h"`，留空 `domains` 一次并发采集 `cluster`、`workloads`、`alerts`、`sla_apm`、`backup_hosts` 五大领域）。
   - 询问当前、刷新或复查时，本轮须重新调用一次快照工具，禁止沿用旧会话快照判断现况。报告标注 `generated_at` 和 `window`，快照生成时间不代表各源采集时间。按源时间核实关键异常，刷新失败时注明无法确认现况。
   - 若某些域返回 `available: false` 或具体错误信息（如未连接 ClickHouse、未安装 Velero/metrics-server），如实记录为「数据不可用/未接入」，绝不臆测健康或编造指标。
2. **定向深查（最多 50 次只读工具调用）**：
   - **先看统计，再看样本**。按列表对应的 `*_coverage` 核对 `total/shown/omitted/is_complete/selection`。遇到 `is_complete=false`、截断或 Top N（含 PromQL `topk`），列出样本覆盖范围，不得推断未展示对象的日期或原因。总数或未展示数为 null 时写未知。即使看到的 APM、Warning、慢接口或 Dump 样本有相同特征，也只作举例。
   - **高重启 Pod 按全量统计报告**。引用 `workloads.pods.high_restart` 的 `total`、`window` 和窗口内、较早、未知的 Pod 数（`recent/older/unknown`）。北京时间日期分布只引用 `last_termination_date_distribution`，按每个 Pod 最近可核实的终止时间计算，缺失时不推算。`partial_timestamp_pods` 表示有日期但部分容器缺记录的 Pod 数，已计入分布。不得把 `unhealthy_sample` 当作高重启全集，也不得把窗口内终止的 Pod 数当作重启次数。
   - **证据边界**。PromQL 返回空数组、缺少时间序列或工具报错时，必须写「无数据，无法判定」，不得解读为零、未部署或无新增。某个容器的查询结果只适用于该容器。上游异常仅按 `critical_upstreams` 或实际拓扑证据列举依赖名称和错误率，缺失则写「具体上游待核实」。禁止从其他域的故障猜测依赖关系，尤其不能从网关 SLA 未接入推断应用依赖 ClickHouse。
   - **先核对近期终止**。Pod 的 `restarts` 是累计值。逐项查看 `recent_termination` 和 `last_termination`，即使已经 Ready，窗口内的 OOMKilled 也必须单列，注明容器、退出码、时间和恢复情况。对近期 OOM 或原因不明的高重启，必须用 `get_pod_detail` 核对；用 `query_metrics` 即时查询 `increase(kube_pod_container_status_restarts_total{namespace="实际命名空间",pod="实际Pod",container="实际容器"}[24h])`，将 24h 换成实际窗口。区分累计、窗口增量和最后一次终止。指标缺失时标记增量未知，不得笼统归为历史噪声。Dump 记录与容器终止分别统计，不能互相替代。
   - **逐项解释 APM Critical**。按 `abnormal_apps[].triggers` 列出达到 critical 的指标名称、数值和等级，区分延迟、上游、内存等不同触发项。触发指标不等于根因。摘要缺项或抽样不足时注明未核实数量，按需查指标。禁止凭错误率为零、实例就绪或流量未知断言误报、无流量或建议屏蔽告警。
   - 仅针对 `get_inspection_snapshot` 暴露的真实异常信号做按需下钻，单次巡检追加只读工具调用**不超过 50 次**，对 Critical 告警、CrashLoopBackOff / 高重启 Pod 及 SLA/APM 异常接口应尽可能补齐退出码、状态码分布或首条关键报错摘要：
     - 节点/磁盘高水位或 NotReady → `get_node_metrics` / `list_hosts`。纳管主机是平台资产，以探测时间为准，过期或未探测仅报未知，不沿用历史水位。仅明确授权时用 `probe_host`。
     - 异常 Pod / CrashLoop / Warning 事件 → `get_pod_detail` / `get_pod_logs_k8s(previous=true)` / `get_events` / `query_logs` / `get_k8s_resource`
     - **多 Pod 结构化批处理关联**：同一控制器多副本并发异常或告警成批触发时，按统一 `namespace`、标签选择器与时间窗并行收集副本状态、`last_termination`、所在节点及关键报错摘要，输出时按「共性故障模式」与「个体/节点差异」分组汇总，不将单个副本样本推广至未核验副本。
     - **安全基线（PSS Restricted / `securityContext`）与 `NetworkPolicy` 核查**：对出现启动拒绝、权限错误或服务间连通异常的工作负载，调用 `get_k8s_resource` 检查 Pod/容器 `securityContext`（`runAsNonRoot`、`readOnlyRootFilesystem`、`allowPrivilegeEscalation`、`capabilities.drop`、`seccompProfile`）、命名空间 `pod-security.kubernetes.io/*` 标签，以及同命名空间 `NetworkPolicy` 的 `ingress`/`egress` 规则（重点核对 DNS 53 端口与探针放行）。
     - **OTel 遥测与日志/指标关联**：核对慢接口或链路异常时，对照 `get_slo_status`、`get_sla_error_details` 与 `query_logs` 中的 `trace_id` / `traceId` / `otel.trace_id` 字段，以及目标工作负载 `OTEL_*` 注入环境变量（保留含 `ValueFrom` 的配置引用）做交叉核验；缺失链路证据时标注「具体上游待核实」。
     - **长输出截断与受管归档召回**：当工具结果被 L0 压缩裁剪并附带 `ref_id` 时，调用 `recall_archived_output` 传入 `ref_id`、`keyword`、`offset`、`limit`（单次上限 `8192` 字节）分段回查原文，禁止凭截断预览推断未展示日志或字段内容。
     - **完整日志导出**：`query_logs` / `get_pod_logs_k8s` 仅返回 8 KiB 诊断预览；若用户明确要求下载/导出完整日志，调用一次 `export_logs`（支持 `unified`/`k8s_pod`、上限 `32 MiB`/`100,000` 行）并引导用户点击下载卡片，禁止分页拉取或把截断文本写入工作区。
     - 活跃告警 → `get_alert_context`（P1/P2 优先）或 `list_oom_dumps`
     - 网关 SLA 劣化/错误飙升 → 先看 `get_inspection_snapshot` 中 `sla` 的 `overview.server_5xx_availability_pct`、`overview.err_5xx_rate_pct`、`status_breakdown`、`top_5xx_paths`、`alert_policy`（含 `client_4xx_ignore_404`）与 `v2_alert_eval`，再按需调用 `get_sla_error_details` / `http_probe_readonly`（当 4xx `Referer` 指向静态页或前端 JS 时核验实际请求路径拼接） / `get_slo_status` / `query_metrics`。注意：`get_slo_status` 的 `interface_slos[].error_rate` 覆盖全部非 2xx/3xx（含 404/499）；`get_sla_error_details` 返回 `(未采集/本地直响)` 与 `upstream_time=0` 时，可能是 Nginx 日志未采集 `$upstream_addr`，不能单凭该字段断定请求未到达后端网关，需结合同入口正常 200 样本或网关 Pod 日志交叉核验。
3. **通知与安全红线**：
   - **禁止双重推送企微**：当运行上下文处于 `auto_report`（自动生成报告并投递）或未授权 `send_wecom_notification` 时，严禁调用 `send_wecom_notification`（否则会造成重复群通知）。仅在明确处于 `agent_tool` 模式且已获授权限时，方可按需调用 `list_wecom_targets` / `send_wecom_notification`。
   - **严禁伪造写审批卡**：不得输出或伪造 `McpToolDecisionCard` 或 `RemediationActionCard`；所有高危处置只给只读建议或工单指引。

## Synthesize Findings

- **首行硬性格式**：报告第一行必须严格输出以下三者之一，不得夹杂其他前缀：
  - `健康等级：健康`（五域无未决 critical/warning、节点正常、无近期失败备份）
  - `健康等级：需关注`（存在局部 warning、非阻断亚健康实例、少量重启、资源接近高水位或部分数据源未接入）
  - `健康等级：异常`（存在 NotReady 节点、Critical 告警、关键服务副本不可用、服务端 5xx 导致的 SLA 明显违约或近期备份失败）
- **SLA 5xx 与客户端 404/499 噪声分离判级**：严禁仅因全口径非 2xx/3xx 可用率或 30d 错误预算被高频 `404`/`499` 拉低就将健康等级判为「异常」或标为 P0 服务端故障。当 `server_5xx_availability_pct >= 99.9%`（或 `err_5xx_rate_pct < 0.1%`）且 `v2_alert_eval.total_triggered == 0` 时，说明业务服务端 5xx 健康；此时持续的 `404`/`499`（尤其在 `client_4xx_ignore_404=true` 下已由告警策略忽略）应如实报告为客户端/废弃接口路由噪声并归入 **P1/P2 治理或建议配置 `ignored_paths`**。
- **纯文本摘要自洽**：企微摘要卡与无图环境会自动剥离代码块，因此各域结论的纯文本段落必须完整可读。
- **严格区分「已确认事实」与「推断」**：每条异常结论必须附带来自快照或下钻工具的具体指标/对象名/状态码作为证据；对仅根据相关现象推导出的原因明确标注「推断」，证据不足直接写明「需进一步人工排查」。

## Recommended Remediation Steps

按风险与优先级分段给出建议：
- **P0 立即止血**：针对影响业务可用性或 Critical 告警的明确故障（如故障 Pod 定位、紧急扩容/回滚指引）。
- **P1 近期治理**：针对亚健康项、高水位磁盘/内存、频繁重启副本、Velero 备份失败或主机离线问题的排查与优化。
- **P2 长期加固**：针对资源配额（requests/limits）、监控覆盖盲区或 SLA 错误预算消耗趋势的架构改进。

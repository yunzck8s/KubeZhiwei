# KubeZhiwei Domain Context

知微（KubeZhiwei，代码内沿用 `kubea` 标识）是一个面向多 Kubernetes 集群与业务网关的可观测、运维编排与 AI 根因诊断平台（Go/Gin 单体后端内嵌 React 控制台 + Node `agent-sidecar`）。

---

## Language & Domain Invariants

### 1. 网关监控与 SLA（ClickHouse `nginxlogs`）

**Entrance（流量入口）**:
接入层网关进入集群的访问域名或宿主机 IP（ClickHouse `nginx_access.domain` 列）。IP 形态标为 `entrance=internal`，域名形态标为 `entrance=external`，空字符串标为 `entrance=default`。

**Host-Nginx Empty Domain（宿主机空域名入口 `domain = ''`）**:
生产环境可能存在宿主机 Nginx / Vector 未注入 Host 头的真实业务流量，其 `domain` 列合法为 `''`。
- **不变量**：仅“枚举命名入口下拉列表”类查询允许过滤 `domain != ''`；一切概览、趋势、分桶与 SLO 统计默认包含 `domain = ''` 以保持请求总数守恒。
- **精确空域名哨兵（`EmptyDomainSentinel = "__EMPTY__"`）**：API 与前端交互中，`domain = ""`（或前端 `ALL_DOMAINS_KEY`）表示**跨全部入口聚合**；需要精确筛选宿主机空域名入口单行明细时，必须传递 `"__EMPTY__"`，防止抽屉泄漏全站流量。

**Interface SLA vs Service SLA（接口级与服务级 SLA）**:
原始统计与看板成功率以 HTTP `2xx` 与标准重定向/缓存协商 `3xx`（`301`/`302`/`303`/`304`/`307`/`308`）计为成功请求，全链路经 `MonitorSLASettings.BuildExcludeSQL` 统一排除 WebSocket（`ignore_websocket` + `websocket_paths` + `status != 101`）与独立自定义忽略路径（`ignored_paths`，如 `/ossProxy/*`）；`computeTop`、接口级规则与定时巡检在此基础上额外复用 `IsStaticOrNoisePath` 自动排除静态资源与扫描器探测路径（显式指定单 `path` 精确查询除外）。周期 SLA 告警采用 v2 四规则均衡模型（`rule_schema_version = 2`，默认 `eval_window_minutes = 10`、`long_window_minutes = 60`、`yesterday_pad_minutes = 15`、`min_requests = 50`、`long_window_min_requests = 100`）：
- **v2 四条核心评估规则**：
  1. **`error_5xx`（服务端 5xx 错误率，P1/P2）**：从有效请求中剔除客户端提前断开的 `499`，在最近 `eval_window_minutes`（默认 `10m`）同时满足总请求 `>= min_requests`（`50`）、`5xx` 计数 `>= error_5xx_min_count`（`5`）且错误率超 `error_5xx_rate_p2`（`1%`）触发 P2、超 `error_5xx_rate_p1`（`5%`）触发 P1，不与 `4xx` 混算且与 P3 规则相互独立。
  2. **`latency_p95`（P95 延迟劣化，P1/P2）**：单次合并查询 `nginx_access_agg_1m` 对比当前 `eval_window_minutes`（`10m`）与基线窗口（前 `50m` 分位基线及昨日同时段 `±yesterday_pad_minutes` 容差窗）P95 耗时，仅在当前 P95 `>= latency_min_p95_ms`（`3000ms`）且绝对增量 `>= latency_min_delta_ms`（`2000ms`）时评估，相对增幅超 `latency_increase_p2`（`100%`）触发 P2、超 `latency_increase_p1`（`200%`）或绝对 P95 达 `latency_p1_floor_ms`（`10000ms`，`0` 禁用绝对兜底升级）触发 P1；命中 `latency_exempt_paths`（默认 `["*oss*", "*upload*", "*download*", "*export*"]`）的请求通过接口级跳过与服务级 SQL `quantilesMergeIf`（`BuildLatencyExemptCondSQL`）从延迟统计中豁免，不影响错误率与取消率评估。
     - 仅服务聚合相对 P1、无接口独立命中时，`serviceLatencyMix` 限时 2 秒批量核验原始日志。唯一慢接口按入口与路径区分，当前、前窗及昨日均要求该接口和其余流量各至少 `max(min_requests, 50)` 个非豁免样本，三窗总数须与分钟聚合一致。该接口贡献当前全部慢请求，且与两组历史分别交换流量占比后能解释慢请求比例跨过 5%，才考虑降为 P2。耗时和慢率增长保护见 `latencyMixSample.explain` 与 `latencyMixGroup.stableAgainst`。
     - 按当前流量占比，两组历史中目标接口耗时超过完整服务 P1 门槛的请求都须占服务延迟样本的 5% 以上。绝对兜底、伴发 5xx 或慢取消、近期发布、发布未核实、核验不完整、P2 被配置排除时保留原等级。
     - 连续累积或活动中的 P1 不降级。真实劣化出现时接续此前由流量占比降级的连续轮数。降级 P2 的 `latency_mix_at` 和 `latency_mix_cycles` 注解记录实际评估窗口结束时间及连续降级次数，供主备切换后接续相邻轮次，不参与指纹。通知与规则样本说明降级原因。
  3. **`slow_cancel`（客户端慢取消，P3）**：直查 `nginx_access` 当前评估窗统计 `status = 499 AND responsetime >= slow_cancel_min_seconds`（默认 `3.0s`），同时满足慢取消次数 `>= slow_cancel_min_count`（`5`）且慢取消率超 `slow_cancel_rate_p3`（`3%`）时触发 P3，过滤瞬时主动断连。
  4. **`client_4xx`（客户端 4xx 异常，P3）**：独立统计业务 `4xx`（默认 `client_4xx_ignore_404 = true` 剔除 `404` 及 `499` 并跳过 `IsStaticOrNoisePath` 静态噪声），同时满足有效 `4xx` 计数 `>= client_4xx_min_count`（`10`）且异常率超 `client_4xx_rate_p3`（`10%`）时触发 P3；`slow_cancel` 与 `client_4xx` P3 告警不被 `error_5xx`/`latency_p95` 的 P1/P2 抑制，同一目标同类规则从 P2 升级至 P1 时由管道静默压制低等级虚假恢复。
- **Interface -> Service 自动收敛与发布关联**：接口按 `(domain, path)` 评估并经四级路由解析器（Nacos 实例 IP 反查 K8s Pod → Spring Cloud Gateway 路由配置 → K8s Ingress → URL 首段前缀，通用前缀 `mainApi`/`api`/版本段不作为业务服务名）映射后端微服务；同一微服务在同规则下命中 `>= 2` 个接口时自动收敛为 1 条服务级告警（附 Top 3 受影响接口并抑制单接口告警），仅命中 `1` 个接口时仅保留单接口告警；服务级延迟告警在多接口聚合收敛时额外要求当前服务 `P95 >= max(latency_min_p95_ms, 3000ms)`。P1 触发时自动关联近 24h 发布/操作记录（直连 `http://<master1-IP>:18880/service/recentOperations`，`200` 直接采信，异常或 `url: "off"` 时自动降级 K8s ReplicaSet 近 24h 变更兜底且绝不阻塞投递）。
- **配置持久化、v1 自动迁移与滞回状态机**：`MonitorSLASettings` 以集群 `ConfigMap/kubea-runtime-state` 为唯一事实源、本地 JSON 为恢复缓存（集群写失败返回 `500` 且回滚不触发 `OnChange`，本地缓存降级通过 `persistence_warning` 显式反馈）；加载或 HA 重载 `rule_schema_version < 2` 的存量配置时自动迁移为 v2 均衡阈值并保留既有开关、窗口、忽略路径、域名白名单与服务映射。周期 SLA 告警通过统一滞回状态机 `reconcileCycleAlerts` 协调触发与恢复（重启或主备切换后的首个评估周期从 `AlertPipeline.CycleAlerts("nginx")` 预热存量活跃告警及原始 `StartsAt`；已 firing 告警重回候选直接清零缺失计数并维持 firing，不重过 `sustain_cycles`；15m 内复发自动退避提高门槛；默认 `sustain_cycles = 5` / `resolve_cycles = 5` / `yesterday_pad_minutes = 15`）。
- **Nginx 流量分析原生大盘（`NginxAnalyticsService`）**：`/api/k8s/monitor/nginx-analytics/{options,overview,upstreams,uris,clients}` 5 个纯 `GET` 只读接口对齐 Grafana `nginx-starsl` 全量 65 面板与 7 模板变量语义，直连 `nginxlogs.nginx_access`（全量 `?` 参数化占位符防注入、单次扫描 `quantilesTDigest` 聚合、严格遵守 `EmptyDomainSentinel` 与 `DomainAllowlist` 不变量；ClickHouse 未初始化时统一返回 HTTP 200 + `connected: false` 且切片非 `nil`）。
_Avoid_: Google SRE 4-window burn-rate alerts（旧版燃烧率告警规则已退役，仅保留看板历史兼容常量）。

---

### 2. 告警管道与 AI 分诊（Alert Pipeline & Triage）

**Alert Pipeline（统一告警管道）**:
Alertmanager Webhook 转发、SLA 告警与 ClickHouse 大流量告警共享的唯一状态机（静默 `SilenceStore` → 抑制 `InhibitRules` → 指纹去重/周期重发（默认 `4h`）/恢复通知 → 多渠道扇出与 PulseHub 上报）；前置内置 7 条抑制规则（`defaultBuiltinInhibitRules`：2 条 `nginx_performance` 阶梯抑制 + 1 条通用 `category` 抑制 + 4 条 K8s/vmagent 级联抑制，均隔离集群维度）。
- **AM 恢复收敛不变量**：Alertmanager 原生 resolved 或对账兜底 resolved 一经状态机受理，活动告警即收敛且绝不因外部通知全部/部分失败而回写 firing；`recentlyResolved` 独立保存恢复通知重试，对账重试间隔至少 1m、自恢复时刻起最长保留 1h，持久化与 HA 快照仅保存 `am:` 待重试记录，重试不重复触发恢复钩子，同指纹新 firing 取消旧恢复重试且迟到投递结果不得清除新活动告警。
- **升级防误报恢复不变量**：同一接口/服务在互斥等级间升级（如 `P3 -> P2 -> P1`）导致低等级 `alertKey` 消失时，管道必须静默压制低等级的 `✅ 已恢复` 通知。
- **内置 SLA 过滤边界**：`AppConfig.ShouldSendSLAAlert` 独立放行全部 4 类（12 项）内置 SLA 规则及兼容取消常量（含 `severity=info` 的 P3），不受外部 Prometheus Webhook `filter.alert_name.include` 白名单拦截（仅遵守显式 `alert_name.exclude`）。

**Three-Consumer Alert Contract（告警三端联动契约）**:
任何告警 `labels`、`annotations` 或 `alert_type` 的新增/变更，必须同时对齐三个消费端：
1. `service/alert_pipeline.go`（`alertKey` 稳定性与抑制匹配器）
2. `utils/alertmanager_format.go`（企微/钉钉/飞书三渠道独立渲染模板）
3. `web/src/views/alerts/`（`alertModel.ts` 的 `extractAlertEntity` 实体归一化 + `AlertInspector.tsx` 的 `/sla` 与 `/logs` 深链跳转）

**Alert AI Triage & Guarded Auto-Remediation（告警自动分诊与受控自愈）**:
管道首次实际通知触发的无人值守根因诊断（`permission_mode=dontAsk`，拒绝一切未知写工具），创建 `system:investigate` 溯源系统会话并绑定告警集群与命名空间，按**同名冷却窗**（`investigate_name_cooldown`，默认 2h）去重并累加发生次数，仅针对 P1/P2（跳过 `info`/P3）产出 Markdown 报告与经 `reportSummary` 剥离代码块围栏的多渠道摘要推送（防止历史围栏代码块或 JSON 污染 IM 卡片）；静默/抑制告警恢复时额外经 `AlertPipeline.onUnnotifiedResolved` 内部钩子标记报告已恢复并使待批卡失效（不发外部恢复通知）。自愈开关按三档渐进策略（`off` 仅分诊 / `approval` 拟定待批 / `auto` 受控自愈）管控，通过 Go `AgentInvestigator` 签发一次性运行令牌并经 `X-Kubea-Remediation-Run` 请求头限域解锁 4 项受控 MCP 动作（L1：`remediate_delete_pod`、`remediate_rollout_restart`；L2 固定转人工待批：`remediate_scale_deployment` 单次最多 +2 上限 20、`remediate_rollback_deployment`），按报告 `Labels["cluster"]` 解析目标集群（默认回退当前默认集群）并硬拦截系统/监控/存储/基础设施命名空间（含 `argocd`、`harbor`、`longhorn-system`、`rook-ceph`、`istio-system`、`kyverno`、`gatekeeper-system`、`kubea-system` 等 21 项及独立运行 `POD_NAMESPACE` 动态自保，静态禁区双端同步）、KubeZhiwei 自身组件（`isProtectedKubeaLabels`）、StatefulSet/Job/挂载 PVC 有状态负载、Paused Deployment 与 OOM 隔离取证 Pod（`kubea.io/oom-dump=quarantined`）；受独立持久化 `auto_execution_log`（25h 滚动清理，不随报告删除/重分诊重置）驱动的单负载冷却窗（默认 60m）与集群小时上限（默认 5 次/h）双重熔断保护，HA 模式下经 `TryReserveRemediationQuota` 原子占位（异常时 Fail-Closed 回退待批）及 `UpdateReportTx`（`SELECT ... FOR UPDATE`）强制状态机单向流转（执行前先占位 `executing` 并释放 `remediateMu`，执行后复核 45s Pod/Workload 就绪含 `InitContainerStatuses`），审批接口在执行前先读取真实报告所属集群校验 `alert.remediate.approve`；控制台手动分析与缺 `namespace` 告警恒降级为待批，待批动作卡 2h 或告警恢复即惰性过期；`Approve` 阶段再次强制校验开关非 `off` 与显式白名单。

---

### 3. 工作负载治理、日志与节点退役

**Quarantined OOM Auto-Dump（隔离式 OOM 自动抓包）**:
集群内 `OOMInjector`（`:19443` MutatingWebhook）向业务容器 `JAVA_TOOL_OPTIONS` 注入 `-XX:OnOutOfMemoryError` 回调 `:19191/oom-hook/<container>` 并打标 `kubea.io/oom-hook=injected`（已注入 Pod 跳过日志扫描；存量未注入 Pod 回退至日志扫描）。触发后不修改 Deployment `replicas`，而是通过改写 `pod-template-hash` + 打标 `kubea.io/oom-dump=quarantined` 使 ReplicaSet 释放故障 Pod 并自动拉起替补副本，随后执行优雅 `DOWN` → `jmap` 流式上传至 S3 兼容对象存储（`RustFS 1.0.6` / `MinIO` / 外部 S3，`minio-go/v7`，支持离线 SigV4 `ExternalEndpoint` 预签名地址替换、启动期非致命后台重试建桶与 HA Leader 每日 `runDailyObjectStorageRetention` 过期清理兜底）→ 清理隔离 Pod。按 Deployment 实施 **24h 空窗期（Dump Window）**（镜像变更即重置）；对象键采用集群维度前缀 `clusters/<cluster>/<namespace>/<service>/<pod>/<ts>_<file>`（`GetObjectNameWithCluster` / `ParseDumpObjectKey`），下载/删除/状态接口优先按 DB 记录与对象键还原真实 `(cluster, namespace)` 并对无集群归属历史对象仅限超级管理员访问，Leader 每 30s 周期调用 `ReclaimStaleOOMRecords` 与 `ReconcileQuarantinedOnce` 回收失联记录并清理孤儿隔离 Pod。

**Service-Based Log, Metrics/Alertmanager & Grafana Discovery（服务探测式日志、指标、Alertmanager 与 Grafana 自动识别）**:
- **日志后端（`service/log_backend_resolver.go`）**：通用日志查询（`/api/k8s/logs/query`）与 OOM 日志回退通过并发探测集群内固定 Service（`prometheus/loki:3100`、`prometheus/loki-distributed-gateway:80`、`vmks/vlc-victoria-logs-cluster-vlselect:9471`）唯一确定日志后端并缓存 10 分钟（`LOG_BACKEND_FORCE` 可强制覆盖）。
- **指标与 Alertmanager 后端（`service/metrics_backend_resolver.go`）**：节点/Pod 指标（`service/vm.go`）、AI `query_metrics`（`service/agent_tools.go`）与告警对账（`service/alert_reconcile.go`）按集群自动探测固定 Service（原生 Prometheus `prometheus/prom-kube-prometheus-stack-prometheus:9090` + Alertmanager `9093`、VM `prometheus/vmselect-victoria-metrics-k8s-stack:8481` + VMAlertmanager `9093`、`ms` VM `vmks/vmselect-vmks-victoria-metrics-k8s-stack:8481` + VMAlertmanager `9093`），支持 `METRICS_BACKEND_FORCE` 与显式 `VMSELECT_ENDPOINT` / `ALERTMANAGER_API_URL` 覆盖（`ALERTMANAGER_API_URL="off"` 显式关闭对账）。
- **Grafana 监控大盘后端（`service/grafana_backend_resolver.go`、`service/grafana_normalizer.go`、`service/grafana_query_service.go`）**：并发探测固定三候选 Service（`devtest` `prometheus/prom-grafana:80` v9.4.7、`qatest` `prometheus/vm-grafana:80` v11.1.5 且显式排除 `deepflow/deepflow-grafana`、`ms` `vmks/vmks-grafana:80` v13.0.1），In-Cluster 直连 Service DNS、非 In-Cluster 自动回退 `Ready` 节点 `InternalIP + NodePort (30090)`，遇 `401/403` 自动读取同命名空间同名 Secret 的 `admin-user` / `admin-password`（仅驻留服务端私有内存，严禁外泄至 JSON/日志，也不走剥离 `Authorization` 头的 K8s Service Proxy）。跨版本不变量：Grafana 13 已移除 `/api/datasources/proxy/:id/...` 路由且 `unified_storage` 目录 ID 超出 `int32`，全链路强制统一走 **`/api/datasources/proxy/uid/:uid/...`** 并使用 `int64` 解析全部 ID，同时归一化 `schemaVersion 13~42`（含顶层 `rows[]` + 12 列 `span*2`、扁平/折叠 `row`、脏数据源 UID 与旧插件别名按类型自愈）。
- **原生 APM 应用拓扑、健康审计、双通道链路与 eBPF 火焰图引擎（`service/apm_datasource_store.go`、`service/apm_clickhouse_resolver.go`、`service/apm_metrics_resolver.go`、`service/apm_world_builder.go`、`service/apm_auditor.go`、`service/apm_traces_ch.go`、`service/apm_trace_ingester.go`、`service/apm_profile_ingester.go`、`service/apm_profiling_ch.go`、`service/apm_trace_rbac.go`、`service/coroot_service.go`）**：彻底下线 `coroot-coroot` Server 代理依赖，仅保留节点轻量 eBPF 采集器 `coroot-node-agent`。数据源覆盖配置通过「系统 → 平台设置」持久化：HA 模式下经 `store.SecretCipher`（`enc:v2:`）加密存入 PostgreSQL `platform_kv_configs`（`store.PlatformKVKeyApmDatasources`）并通过 Valkey Pub/Sub（`apm_datasources`）广播热重载；非 HA 模式持久化至当前运行命名空间 Secret `<selfNS>/kubea-apm-datasources`（回退 `./data/apm_datasources.json`）。配置支持全局 `default` 与按集群 `cluster` 覆盖，经 `NormalizeApmScope` 统一归一化；仅同规范端点 `NormalizeClickHouseEndpoint` 时继承已有口令，变更 ClickHouse 地址自动剥离旧口令且显式地址探测禁止透传内部凭据；回退环境变量与集群内 Service 自动探测。拓扑与 7 类健康报告（`SLO / Instances / CPU / Memory / Storage / Network & DNS / Runtime`）由 KubeZhiwei 直接并发拉取 VictoriaMetrics/Prometheus（`container_net_tcp_*`、`container_http_requests_*`、`container_postgres/mysql/redis_*`、`node_systemd_unit_state` 等）与 K8s API 实时合成（30s TTL + `singleflight`）；分布式调用链（OTel `!startsWith(ServiceName, '/')`）与 eBPF L7 请求（`startsWith(ServiceName, '/')`）直连 ClickHouse `otel_traces` 查询，且支持由集群内 `http://kubea.kubea-system.svc:19191/v1/traces`（并存/旧部署为 `kubea-service.<ns>.svc:19191/v1/traces`，以及受 `collector_token`/AdminToken 保护的 `:19090/api/v1/traces`）原生接收 OTLP HTTP/protobuf & JSON 链路并异步批量写入 ClickHouse `otel_traces`；eBPF `pprof` 剖析样本由集群内 `http://kubea.kubea-system.svc:19191/v1/profiles`（并存/旧部署为 `kubea-service.<ns>.svc:19191/v1/profiles`，及受 `collector_token`/AdminToken 保护的 `:19090/api/v1/profiles`）原生解析落库 ClickHouse `profiling_stacks` + `profiling_samples` + `profiling_profiles` 并支持时序框选与前后周期 Diff 对比火焰图。单应用与链路接口校验请求 `cluster` 与 `app_id` 内嵌集群一致，并对命名空间受限主体执行 `FilterTraceDetailByNamespaces` / `FilterApmApplicationDetailByNamespaces` / `FilterApmTracingByNamespaces` 逐 Span/节点/属性裁剪。主路由为 `/api/k8s/apm/*`（保留 `/api/k8s/coroot/*` 兼容别名）。
_Avoid_: 按 K8s 集群版本号推断 Loki/VictoriaLogs、硬编码单集群 `VMSELECT_ENDPOINT`、调用 Grafana 已废弃的 `/api/datasources/proxy/:id/...` 数字 ID 代理路由，或按短服务名查询应用级链路。

**Native Sidecar Containers（K8s 1.28+ 原生 Sidecar `restartPolicy: Always`，`service/pod_sidecar.go` & `web/src/lib/pod.ts`）**:
`spec.initContainers` 中声明 `restartPolicy: Always` 的容器为常驻原生 Sidecar（KEP-753），全链路（就绪计数 `x/y`、重启次数累加、Pod 稳态 `requests/limits` 求和、容器诊断卡片/日志/Web 终端容器列表、OOM 显式目标选择与 24h 空窗镜像指纹 `PodRuntimeContainerSpecs`）均将其视为与 `spec.containers` 并列的常驻运行容器；仅当主容器仍 `Running` 而原生 Sidecar 退出（即使 `exitCode == 0`）时判为异常，主容器全部 `Completed` 后 Sidecar 被 `SIGTERM (143)` 终止判为正常 `Completed`。

**Node Retire（节点退役）**:
向节点永久注入 `kubea.io/retired=true:NoSchedule` 污点并按分类执行命令式 `policy/v1` Eviction（永不使用 `NoExecute`，永不删除 `Node` 对象）。Pod 分为四类：`evict`（常规副本）、`keep`（DaemonSet、Mirror Pod、白名单系统命名空间、`isProtectedKubeaLabels` 覆盖主控/Sidecar/嵌入式中间件自保护）、`pinned`（本地 PV / `nodeAffinity` 绑定负载，默认向所属控制器模板注入容忍度原位保留）、`manual`（裸 Pod）。

**Runtime Auto-Recovery（ClickHouse 与 PulseHub 后台自愈）**:
ClickHouse 经 `service.StartClickHouseAutoConnect` 后台退避重连并在就绪后通过 `service.GetClickHouse()` 动态生效且幂等初始化 `NginxAnalyticsService`、SLA / 大流量检测与 APM 建表；`pulsehub.StartWithRetry` 在启动期 `kube-system` / Alertmanager 短暂不可达时指数退避恢复并通过回调懒解析 Alertmanager API，主进程同时以统一 `SIGINT`/`SIGTERM` 信号通道有序停机。

**Nginx 网关全生命周期与 cert-manager 证书自动重载（`service/nginx_gateway_*.go` & `controller/nginx_gateway.go`）**:
面向 `nginx-proxy` Helm Release 提供全集群发现、保留 `false`/`0`/`""` 与显式 `null` 删键的深度合并编排、站点受管 `extraConfig` 块（`# >>> kubea-managed:begin v1` / `# <<< kubea-managed:end` 含 SHA-256 漂移检测、`$kubea_https_redirect` 跳转与 HSTS）、Pod `/tmp` 沙箱 `nginx -t`（预检指令白名单拦截高危模块/非白名单 `include`，仅写入内存生成的 1 天自签 ECDSA 哑证书并立即清理，**严禁**将真实 `tls.key` 落盘或回传至任何 API/审计响应）、`withMarketReleaseLock` + `expected_revision` 乐观并发锁，以及非超级管理员仅在持有目标命名空间 `service.write` / `helm.write` 时放行的跨命名空间 Headless `Service`（`clusterIP: None`）隔离守卫。TLS 证书支持 PEM 上传、ECDSA P-256 自签与 `cert-manager.io/v1`（CRD 缺失时优雅降级）并禁止删除仍被站点引用的 Secret（`409`）；`HALeaderManager` 独活协程 `RunNginxGatewayCertWatcher`（5m 周期）跳过 `kubea.io/tls-auto-reload: "false"` 实例，在存在运行中 Pod 且 `cmLatest` 未晚于 Pod/上次重载基准时静默写入 `kubea.io/tls-observed-fingerprint` 基线，仅当 `tls.X509KeyPair` 校验通过的 cert-manager 真实轮换发生时触发零中断 DaemonSet 滚动重载。
- **Chart 默认 Location 模板与无损接管（`chart_default_locations`）**：`GET detail` 顶层 `chart_default_locations`（按站点名映射到 `{ rule: NginxLocationRule, raw: string }[]`）与可选 `chart_default_locations_error` 是 Chart 默认 Location 的唯一事实源。基线来自当前 Release Chart + 当前 effective values 的纯内存渲染（强制 `defaultLocations=true`、清空站点 `extraConfig`、优先以每站点唯一临时 `server_name` 映射、Chart 不输出时按相邻 server 间的 `# 站点 <name>` 注释回退，复用 client-side Helm Dry-Run，不写集群、不进用户 values），因此站点接管/编辑/删除规则后模板仍稳定。解析保持 Chart 顺序按 `modifier + path` 去重；WebSocket 三件套只映射为 `websocket=true`；CORS、`proxy_max_temp_file_size` 等未建模指令保留在 `extra_directives`；无法可靠归属的块 fail-closed 省略并记入可选 `chart_default_locations_warnings`——该数组与 `drift_warnings` 严格隔离，基线对独立 health server 的排除与临时 `server_name` 映射属预期行为，既不产生基线警告也不产生伪漂移，真实配置漂移仍只走 `drift_warnings`；基线失败（`chart_default_locations_error`）时前端禁用接管并明确提示，绝不回退旧的简化硬编码模板。该字段独立于 `config`，不参与 values 编码。前端只读展示、无损接管（仅追加不存在的规则、同键已有规则优先、顺序与 `custom_extra_config` 不变）与新建 Location 高级配置预填（继承 Chart `/` 模板，匹配保持 `/api/` + `^~`）全部消费这一份数据。

---

### 4. 控制台鉴权、RBAC、高可用架构与接口信封（Auth, RBAC, HA & API Envelope）

**Console IAM, RBAC, Ticket & Escape-Hatch Boundary（自建用户、61 项 RBAC、短时票据与逃生边界）**:
主服务（`:19090`）全局启用 `middle.TokenAuth()` 与 `middle.PlatformAuditMiddleware()`，统一识别 `Authorization: Bearer <token>`（Session/PAT/Break-glass）、`?ticket=`（30s 一次性路径绑定票据）与仅限逃生场景（或无库兼容模式）的 `?token=`。
- **路径与公开探活边界（`middle.IsAPIPath` & `middle.RoutePolicies`）**：
  - 仅 `/api/*` 与 `/ws*` 进入后端鉴权；其余路径回退 SPA 外壳。
  - `middle.PublicAPIPaths()` 豁免 23 条端点（`/api/login`、`/testapi`、`/healthz`、`/readyz`、`/api/agent/mcp`、`/api/v1/traces`、`/api/v1/profiles` 与 16 条 `/api/agent/internal/*` 内部回调），其余已注册路由 100% 登记于 `middle.RoutePolicies()`（`middle/rbac_routes.go`）。
  - `TestPublicAPIPathsCoveredByAuditExclusionOrVerifiedHandler` 保证白名单端点均归属排除集或直写审计处理器；`middle/platform_audit.go` 对未排除且无 `Principal` 的内部路由兜底记为 `service:unattributed`（禁 `actor = "anonymous"`）。新增路由一律挂在 `/api/` 或 `/ws` 之下（`controller/router_auth_contract_test.go`）。
- **认证凭据、防爆破、强制改密与票据绑定（`service/login.go` & `service/auth_session.go`）**：
  - HA IAM 模式下，`/api/login` 执行 Valkey 滑动窗口与 PG `locked_until` 双重锁定（默认 5 次失败锁 15 分钟返回 `429`）及 `bcrypt` 恒时校验；首次引导管理员强制要求强口令 `KUBEA_ADMIN_PWD`（`>= 8`、`!= "123456"`）。
  - `MustChangePassword=true`（`Breakglass` 除外）在 `middle.TokenAuth` 拦截一切接口并返 `403`（`code: "MUST_CHANGE_PASSWORD"`），仅放行会话级 `/api/auth/{me,password,logout}`。
  - PAT（`kubea_pat_`）仅存 SHA-256 哈希；WS/SSE/下载走 `POST /api/auth/ticket` 的 **30s 一次性路径与来源凭证双绑定 `?ticket=`**（`GETDEL` 原子消费）；逃生令牌 `KUBEA_BREAKGLASS_TOKEN` 使用 `subtle.ConstantTimeCompare`。
  - 无库模式（`HARuntime == nil`）保留 `config.AdminToken` / `config.ReadonlyToken()` 与 `?token=` 兼容单测。
- **61 项三层 RBAC、会话隔离与沙箱边界**：
  - `store/iam_catalog.go` 定义 61 项原子权限（`platform` 19 / `cluster` 16 / `namespace` 26）与 8 个内置角色。`agent.chat` 开放三层作用域，`store/principal.go` 的 `isWritePerm()` 对 `agent.chat` 与 `host.exec.readonly` 返 `false`，对 `agent.shell.exec`（仅 `super-admin`）与 `host.exec.operate` 返 `true`。
  - `service/iam_service_guards.go` 实施 5 重超管隔离守卫；`service/rbac_service.go` 采用 30s TTL + Valkey Epoch/Version 缓存（`Freeze()` / `Clone()`）。
  - `readonlyDeniedGET`（13 条，含 `/api/agent/schedules/runs/:runId/report`）同时比对原始路径与 `c.FullPath()`；CRD/Apply 写入口（`forbiddenNonCRDExactGroups` 21 / `forbiddenApplyExactGroups` 11）阻断提权；`files/raw` 与巡检报告强制 `Content-Security-Policy: sandbox ...` + `nosniff` + `no-store`。
  - AI 会话隔离与供应商可见范围细节见 2026-12-27-pi-agent-sidecar-and-go-mcp-boundary.md 与 2026-11-17-readonly-token-and-crd-redaction.md。
- **App Market（应用市场、离线包、S3 留存与 Stack 编排）**：完整 API 与包格式契约见 [`docs/market-bundle-spec.md`](docs/market-bundle-spec.md)。核心不变量：
  - 持久化于迁移 `007`–`011` 与专用桶 `KUBEA_MARKET_S3_BUCKET`（默认 `kubea-app-market`，无桶级过期规则）；默认 **7 天可配置镜像归档留存**，由 `RunPeriodicMarketStorageGC` 执行 5 闸门引用计数 GC（跳过 `pinned`/`tool_image`/未超期/未同步/运行中，淘汰后优先对等仓库流式恢复，否则返 `410 Gone`）。
  - 单次直传上限 `512 MiB`、分片 `[1 MiB, 128 MiB]`（`24h` TTL，`> 128 MiB` 异步返回 `202` + `30s` 心跳 + `RedisKeyMarketUploadLock`）；解包限制 `16384` 文件 / `16 GiB` / `maxNestedTarDepth = 1`，禁符号链接/硬链接/`..`/执行 `*.sh`。
  - 仓库探测禁 `keep_existing_password` 在地址或账号变更时复用旧口令，并阻断 `ResolveIP` SSRF、跨主机重定向与外部 `realm` 凭据转发。
  - Helm `PostRenderer` 与 `stack` 多组件引擎（DAG 拓扑、纯内存 Kustomize `LoadRestrictionsRootOnly` + `DisabledPluginConfig`、逆序卸载校验标签与 `UID`）强制阻断 `forbiddenApplyExactGroups`、自保护对象、跨命名空间清单与未授权集群级/CRD 操作；Preview/Diff 强制脱敏 `Secret`。
- **HA 中间件、Fencing 选主、零 RBAC 侧车与 `host_exec` 安全边界**：完整架构决策分别见 2026-11-24-pg-valkey-rustfs-helm-middleware.md、2026-12-27-pi-agent-sidecar-and-go-mcp-boundary.md、2026-12-27-host-exec-ast-scoping-and-audit-attribution.md 与 [`deploy/helm/kubea/AGENTS.md`](deploy/helm/kubea/AGENTS.md)。核心不变量：
  - HA 强制校验 `KUBEA_SECRET_KEY`（`>= 16` 字节，禁回退 `AdminToken`），以 `enc:v2:` 加密敏感字段；Valkey 键统一在 `store/redis_keys.go` 并强制携带 `{hash_tag}`；`HALeaderManager` 凭 K8s `Lease` + `ha_fencing_epochs` 独占运行 15 项工作器；子 Chart 仅打标 `app.kubernetes.io/part-of: kubea`。
  - `sidecar.rbac.mode` 默认 `"none"`（`automountServiceAccountToken: false`、`K8S_MCP_ENABLED="false"`，52 个 Go MCP 工具经 `Stateless: true` 与 `X-Kubea-MCP-Scope` v2 鉴权闭环）；`export_logs` 单文件 `32 MiB` / 单会话 `200 MiB` / `7d` TTL（HA 无 S3 时禁落 Pod 盘）；`host_exec` 经双端 `mvdan/sh` AST 分级与 6 元组 `GETDEL` 票据防 TOCTOU；Secret 变更走 OOB 一次性 `ticket_id` 零明文回执。
- **Valkey 共享 `QueryCache`、异步审计流与 Informer/Lister 读写边界**：`service/query_cache.go` 为 SLA / Nginx Analytics / Grafana / VM / CRD 目录提供 gzip JSON 缓存、`singleflight` `WithoutCancel` 与 `nocache=1` 手动穿透（禁止嵌套重入共享降级信号量，Valkey `INCR` 失败写 `:blocked` 键并后台 `1s` 重试）；`service/audit_async_ingester*.go` 采用有界原子 Lua Stream 准入与消费回收、`event_id` 幂等入库与同步 PG 兜底，停机先调用 `BeginStreamShutdown()` 释放长连再分段排空；`030_audit_actor_attribution.sql` 为平台、AI 与主机三张审计表扩展 `actor_type`（`human`/`human_via_ai`/`system`/`service`）、`via_agent` 与 `session_id`/`turn_id`/`tool_use_id` 关联列，携带新归因列的平台与主机审计流经隔离键 `kubea:audit:{ingest_v2}:stream`（`store.RedisKeyAuditIngestStreamV2` / `DLQV2` / `GroupV2`），带新归因字段的 Agent 事件走独立的 `kubea:audit:{agent_v3}:stream`、消费组与死信队列，新版本同时消费旧流和 `kubea:audit:{agent_v2}:stream`，避免混部期间旧消费者丢弃新列；K8s 只读走 `WithTransform`（剥离 `ManagedFields` 与 Secret 字节保留键名）Informer/Lister，破坏性调和与自愈回滚在写前直读实时 K8s API 复核。
_Avoid_: `JWTAuth`（历史遗留死代码，已移除）；在持久化用户会话/PAT 场景将静态长效令牌拼入 `?token=` 查询串；在 Valkey/Redis 键空间新增不带 `{hash_tag}` 的多键/脚本键名；在子 Chart 打标 `app: kubea` 或 `app.kubernetes.io/name: kubea`。

**API Envelope & Known Exceptions（统一响应信封与三个例外）**:
标准 JSON 响应为 `{"msg": "...", "data": <payload>}`（前端 `web/src/api/client.ts` 统一解包 `.data`；K8s 列表项为原生 `client-go` camelCase 对象）。仅以下三个历史接口例外：
1. `GET /api/k8s/node/list` -> 返回 `{"nodes": ["node1", ...]}`（无 `data` 键，且**过滤掉带污点的节点**）
2. `GET /api/k8s/version` -> `data` 为裸版本号字符串
3. `GET /api/k8s/ingress` -> `data` 为 `bool`（仅表示是否存在）

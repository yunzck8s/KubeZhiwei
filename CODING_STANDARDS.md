# KubeZhiwei Coding Standards

本文件服务于代码审查（[`.agents/skills/kubea-code-review/SKILL.md`](.agents/skills/kubea-code-review/SKILL.md) 的 Standards 轴以及 [`.claude/agents/frontend-reviewer.md`](.claude/agents/frontend-reviewer.md) / [`.claude/agents/security-reviewer.md`](.claude/agents/security-reviewer.md) / [`.claude/agents/deploy-ha-reviewer.md`](.claude/agents/deploy-ha-reviewer.md)），仅收录**静态检查工具无法机械替代的工程判断准则**；跨任务架构决策与文档语义卫生分别由 [`.agents/notes/README.md`](.agents/notes/README.md) 与 [`.agents/skills/kubea-prose-and-cot-hygiene/SKILL.md`](.agents/skills/kubea-prose-and-cot-hygiene/SKILL.md) 承载，已被 `go vet`、`tsc -b`、`web/eslint.config.js` 或契约单测自动拦截的句法规则不再在此重复。

---

## 1. Go 后端准则

1. **外部 I/O 必须绑定有界超时 `context.Context`**：
   - 调用 Kubernetes API（`client-go`）、ClickHouse、VictoriaMetrics、Loki/VictoriaLogs、MinIO 或外部 HTTP 接口时，必须传入带明确超时的 `ctx`（如 `ContextHelper.WithShortTimeout()` 或 `context.WithTimeout`），禁止在请求链路或定时巡检中使用无界的 `context.TODO()` / `context.Background()` 导致协程永久挂起。
2. **K8s 客户端注入与多集群隔离**：
   - 严禁假设单集群全局 client；一律经 `cluster` 参数调用 `service.K8s.GetClient(cluster)` 获取客户端并优先处理其 `error`。
   - 新增或重构需要单测的 `service/*` 方法时，优先将签名定义为 `kubernetes.Interface`（而非具体 `*kubernetes.Clientset`）以便注入 `fake.NewSimpleClientset()`；注意避免将 typed-nil `*Clientset` 赋给 `kubernetes.Interface` 导致 `client == nil` 失效。
3. **ClickHouse 查询边界与启动迁移幂等性**：
   - 拼接动态集合（如接口 `path IN (...)`）必须按批次切分，确保单条 SQL 远低于 ClickHouse 默认 `max_query_size`（256 KiB）。
   - 查询原始表 `nginxlogs.nginx_access` 时，除非业务语义明确检索 WebSocket 帧，否则必须统一拼接 `BuildWSExcludeSQL`。
   - 启动期自动建表与历史回填（如 `EnsureNginxAggSchema`）必须加互斥锁，按天/小窗口分块回填，且不能以 `count() > 0` 粗暴跳过（物化视图实时写入会使新表瞬间非空）。
4. **多渠道通知独立渲染与凭据脱敏**：
   - 通知发送必须遍历渠道下全部 `urls` 切片扇出（禁止只取 `urls[0]`）；企微（单 `\n`、`<font>` 仅三色）、钉钉（双 `\n\n` 分段）、飞书（`text` 纯文本不解析 Markdown）必须各自格式化，日志与接口出参一律经 `MaskWebhookURL` 掩码查询串密钥。
5. **只读角色与参数路由纵深防御**：
   - 新增任何带副作用、建立交互式流（exec/SSH）或返回凭据/内存镜像的 `GET` 接口，必须同步登记至 `middle/token_auth.go` 的 `readonlyDeniedGET`（或在 handler 内用 `middle.IsReadonly(c)` 经 `RedactSensitiveCRDetail` 等裁剪敏感字段）；对含 `:id` 等路径参数的路由，鉴权与审计均须同时匹配 `c.FullPath()` 与原始路径，禁止仅比对字面前缀导致路由模板漏放。
6. **跨集群 PromQL / MetricsQL 兼容与 `or` 算子去重守卫**：
   - 严禁在通用或中间件指标查询中使用 VictoriaMetrics 专有修饰符（如 `keep_metric_names`），确保查询在原生 Prometheus 与 VictoriaMetrics 上均可执行。
   - 当把多个 `rate(metric[5m])` / `increase(metric[5m])`（返回值已剥离 `__name__`）通过 `or` 合并为单条查询并需保留原指标名时，**严禁直接 `label_replace(..., "__name__", "<metric>", ...)`**（PromQL 与 MetricsQL 的 `or` 算子均按非 `__name__` 标签集去重，会静默丢弃同实例的第 `2..N` 个指标）；必须写入非 `__name__` 临时标签（如 `__kubea_metric__`）并在客户端解析时还原为 `__name__`。
7. **JSON 空切片非 `null` 契约**：
   - 对外序列化的响应结构体与构造函数中，空列表字段必须初始化为 `make([]T, 0)` 或 `[]T{}`（禁止保留未初始化的 `nil` 切片导致 JSON 输出 `null` 触发前端 `.map()`/`.includes()` 运行时崩溃；核心供应商/设置/Skill 契约由 `service/json_slice_contract_test.go` 自动守护）。
8. **内部接口 Fail-Closed 鉴权与敏感动作审计**：
   - 内部 BFF ↔ Sidecar / MCP 接口（`/api/agent/mcp`、`/api/agent/internal/audit`）校验共享密钥必须使用 `subtle.ConstantTimeCompare`；未配置专用内部令牌时仅允许 `service.IsLoopbackRemoteAddr` 本机回环免密调用，非回环请求必须回退校验 `AdminToken`。新增控制面写操作或敏感读取（如自愈审批/拒绝、SFTP/Dump 下载、工作区文件读取）必须同步接入 `service/platform_audit.go`。
9. **长生命周期外部依赖后台自动恢复**：
   - 启动期 ClickHouse、Alertmanager 或指标后端瞬时不可达时，严禁直接返回并将功能永久置死；必须通过 `StartClickHouseAutoConnect` / `pulsehub.StartWithRetry` 指数退避后台重连，在依赖恢复后通过线程安全 getter（如 `service.GetClickHouse()`）平滑生效并幂等补挂后台协程。
10. **统一信号监听与同步停机**：
    - `main.go` 等入口进程严禁注册多组互抢 `os.Interrupt`/`syscall.SIGTERM` 信号的孤立协程；必须通过单一主控通道同步收敛 HTTP 服务与长连接句柄后再退出。
11. **PostgreSQL 迁移不可变性与会话咨询锁同连接绑定**：
    - 已合入的 `store/migrations/*.sql` 严禁原地修改（校验和由 `store/store_test.go` 冻结）；`RunMigrations` 在 `pg_advisory_xact_lock` 单事务内执行，禁止 `CONCURRENTLY` 与 MySQL 方言。
    - 凡使用会话级 `pg_advisory_lock` 的 `RunLegacyImport` 等流程，持锁、状态查询与写事务必须绑定到同一物理 `*sql.Conn`；数据库/缓存 DSN 解析失败输出前必须经过 `config.MaskDSN` / `sanitizePGParseError` 脱敏。
12. **批处理与周期清理显式传播单项错误**：
    - S3 过期删除、孤儿清理等批处理循环须保留成功计数并通过 `errors.Join` 向上传播单项失败，禁止吞掉局部错误后推进全局完成时间戳。
13. **HA 缓存失效、滚动升级版本隔离与 K8s 写前直读**：
    - `QueryCache` 禁止在共享降级信号量内嵌套 `singleflight` 导致递归自死锁；Valkey 失效递增失败时写 `:blocked` 键 Fail-Closed 绕过并禁止回填。
    - 修改缓存/Broker 载荷结构时必须升版本键（如 `:v2`）防止滚动混部脏读；HTTP 处理器禁止依赖单 Pod 内存会话（Cilium 默认忽略 `sessionAffinity: ClientIP`）。
    - K8s 只读走 Informer/Lister，但破坏性调和与自愈回滚必须在 `RetryOnConflict` 内直读实时 K8s API。
14. **分页 RBAC 前置、内部错误脱敏与状态机解耦**：
    - RBAC 过滤必须先于 SQL `LIMIT`/游标截断执行；HTTP `500` JSON 响应严禁透传原始 DB 或内部异常文本。
    - 告警/任务终态转换（如 `resolved`）绝不因外部通知投递失败而回写回 `firing`，失败投递进入独立重试队列。
15. **显式覆盖 `middle.Cors()` 预置响应头**：
    - `middle.Cors()`（`middle/cors.go`）默认预置 `Content-Type: application/json`；返回 PDF、HTML、二进制流或纯文本响应的处理器必须在写入载荷前显式覆写 `Content-Type`，并在挂载 `middle.Cors()` 的路由测试中断言最终响应头。
16. **抑制/去重/分区读错误必须 Fail-Closed**：
    - 记忆墓碑去重、活跃告警核查、SLA 降级前置条件与多分区日志聚合查询遇底层读错误时，必须返回错误或保持保守阻断，严禁把查询失败当作“未命中/正常”继续放行。
17. **Dry-run / Preview 诚实性**：
    - 任何跳过真实 API 调用、客户端初始化失败或仅靠历史 Diff 模拟的预演路径，禁止上报 `DryRunOK=true` 或伪装执行成功。
18. **推理模型后台调用预算与可观测性**：
    - 推理模型（如 `DeepSeek-Flash` / `k3.2-flash`）的 `<think>` 与可见 JSON 共享 `max_tokens`。后台结构化提炼调用须配置 `max_tokens >= 4096`、剥离 `<think>` 与代码围栏、有界重试，并记录不含 PII 的 `stop_reason` / `output_tokens` / `reject_reason` 结构化诊断日志。
19. **历史异常媒体/上下文隔离**：
    - 上游拒绝或损坏的历史附件必须在构建回合上下文时隔离降级，避免单条坏消息持续毒化后续多轮对话。

### 双路径配对检查清单（防一端漏改）
- **Standalone ↔ HA**：涉及记忆、经验、制品 GC 或审计筛选时，同时核对内存/JSON 单机实现与 PG/Valkey/RustFS 实现。
- **Go ↔ Sidecar**：涉及权限模式、`plan` 禁写、`memory_disabled`、`ReadOnlyCeiling`、`allowed_mcp_tools` 时，同步更新 `service/agent_tools_authz*.go`、`agent-sidecar/src/chatScope.ts` 与共享夹具 `testdata/agent_authz_matrix.json`。
- **实时 SSE ↔ 刷新重建**：知微台回合事件、子代理耗时、工具状态与 Ghost Text 建议须同时核对流式增量路径与刷新/重连回放路径。
- **PG ↔ JSONL**：审计筛选与归因字段须同时核对 `store/audit_repo.go` 与 `service/{platform,host}_audit.go`。

---

## 2. React / TypeScript 前端准则（`web/`）

1. **遵循 [`DESIGN.md`](DESIGN.md)（CDS 4.0，Precision Atelier）**：
   - 四层正交色彩（`teal` 默认 / `terracotta` / `ink`）、单闭合边框、Surface 阶梯、整数阶与 `tabular-nums`、组件入口及分支文档导航（`docs/design/*.md`）均以 `DESIGN.md` 为唯一事实源，本文不重复细则。
2. **路由级完整 `resetKey`、渲染期同步重置与 `<StatusFilterPills>` 全量计数契约**：
   - 详情页与多资源共用视图的 `useApi` 必须以完整路由实体键（如 `` `${cluster}/${kind}/${namespace}/${name}` ``）作为 `resetKey`，防止跨节点/跨工作负载跳转残留旧数据。
   - 依赖上游异步结果门控的下游 `useApi`（`enabled: hasUpstream`），其加载态判断必须合并 `upstream.loading && !hasUpstream`；筛选条件/页码重置（`if (prevEnvKey !== envKey)`）必须在渲染期同步执行且置于 `useDebouncedValue` 与 `useApi` 之前。
   - 顶部挂载 `<StatusFilterPills>` 的列表页，其状态胶囊计数与状态过滤必须基于**全量资源数据集**（拉取 `limit=0` 后配合 `paginateClient` 做前端筛选与分页，或由后端接口直接返回全量状态分布统计），严禁仅对单页切片计算状态胶囊计数。
3. **只读门禁、诚实空态与边界防空**：
   - 新增写操作入口必须包裹 `<WriteOnly>`，可编辑表单包裹 `<ReadonlyDisabled>`（注意控件条件禁用需传 `cond || undefined` 而非布尔 `false`，布尔 `false` 会覆盖 `ReadonlyContext`）；后端未实现的接口一律渲染 `<EmptyState pending />`，绝不伪造静态假数据；渲染或编辑后端/外部结构中的数组字段时在边界处保留 `(arr ?? [])` 防空。
4. **视图模块化与纯函数可测性**：
   - 单个视图/组件文件保持在 `~1,000` 行以内；复杂的表单/YAML 双向转换、K8s 数量与端口校验、URL 深链状态机应抽离至纯 `.ts` 模块（相对导入显式带 `.ts` 后缀以兼容 `npm --prefix web test` 的 Node 原生 TS 执行器）并配套单元测试。
5. **异步代际门控与非 HTTPS 剪贴板兼容性**：
   - 依赖上游变量的图表/面板刷新仅在变量就绪且请求真正发出后确认 `manualGen`；普通刷新失败保留已有面板数据并提供重试入口，避免静默清空或覆盖较新的手动刷新。
   - 所有剪贴板写入统一调用 `web/src/lib/clipboard.ts`（HTTPS 优先 + HTTP 同步 `execCommand('copy')` 回退与真实布尔门控），禁止裸调 `navigator.clipboard.writeText`。

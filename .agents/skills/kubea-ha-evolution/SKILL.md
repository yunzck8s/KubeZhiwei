---
name: kubea-ha-evolution
description: Design and verify HA-safe PostgreSQL migrations, Valkey caches/streams, ClickHouse MVs, and rolling upgrades. Use before modifying schemas, caches, auth revocation, or leader workers.
---

# KubeZhiwei HA 演进、迁移与缓存契约规程

凡改动数据库迁移、Valkey 缓存/流、认证吊销、Leader 后台协程、ClickHouse 物化视图或持久化默认值，必须对照以下 5 项不变量逐一核验，避免线上滚动升级或 HA 启动失败。

## 1. PostgreSQL 迁移不变量（`store/migrations/*.sql`）

- **只增不改已发布 SQL**：[`store/migrations.go`](../../../store/migrations.go) 启动时校验 `schema_migrations` 的 SHA-256，校验和不匹配直接中止启动；[`store/store_test.go`](../../../store/store_test.go) 的 `TestMigrationsImmutabilityAndLint` 冻结已发布迁移校验和。任何表结构或数据修复必须新增下一个顺序编号文件（如 ``036_<slug>.sql``）。
- **事务内禁止 `CONCURRENTLY` 与 MySQL 方言**：`RunMigrations` 在 `pg_advisory_xact_lock` 单个事务内执行（区别于 `RunLegacyImport` 的会话级 `pg_advisory_lock` + 独立 `*sql.Conn`），严禁 `CREATE/DROP INDEX CONCURRENTLY` 与 `AUTO_INCREMENT`/`utf8mb4`/`DATETIME(`；统一使用 `TIMESTAMPTZ(3)` 与幂等 `IF NOT EXISTS`。
- **文本空白语义对齐**：PG 默认 `BTRIM(col)` 仅裁剪 `0x20`，与 Go `strings.TrimSpace`（25 个 Unicode 空白码点）存在差异；涉及集群/路径归一化查询须使用 `pgUnicodeTrimChars` 对齐。
- **单测闭环**：新增迁移须在 [`store/store_test.go`](../../../store/store_test.go) 补充 `TestMigrationsUpgradeFromNNN`，并把上一个已发布版本校验和加入冻结基线。

## 2. Valkey 缓存、Stream 与 PAT 吊销

- **单槽标签与滚动版本隔离**：所有键统一定义于 [`store/redis_keys.go`](../../../store/redis_keys.go) 并强制携带 `{hash_tag}`；修改缓存或 Turn Broker 载荷结构时必须升版本后缀（如 `:v2`），防止双副本混部反序列化失败。
- **`QueryCache` 防死锁与 Fail-Closed 失效**：[`service/query_cache.go`](../../../service/query_cache.go) 严禁在共享降级信号量内嵌套 `singleflight` 递归重入；Valkey `INCR` 失效失败时写入 `:blocked` 键并启动后台重试，绕过旧缓存且禁止回填。
- **PAT 吊销并发安全**：同槽位分布式锁串行化 + `opToken` CAS Lua 回滚防并发失败误删胜出方标记；最终缓存同步失败返回 `503`（Fail-Closed）。
- **Stream 回收边界**：[`service/audit_async_ingester.go`](../../../service/audit_async_ingester.go) 使用有界原子 Lua（`XRangeN` + `XPendingExt`）跳过卡住的头部 Pending 回收已确认消息，禁止依赖会丢未消费数据的 `XADD MAXLEN`。

## 3. 无状态 HA 处理与 Leader 停机

- **HTTP 处理器无状态**：Cilium 默认不开启 `enable-session-affinity`，`Service.sessionAffinity: ClientIP` 会被忽略；HA HTTP 处理器禁止依赖单 Pod 内存会话（如 MCP 统一启用 `&mcp.StreamableHTTPOptions{Stateless: true}`）。
- **可取消 `runCtx` 与独立排空预算**：[`service/ha_leader.go`](../../../service/ha_leader.go) 与 [`service/ha_leader_drain.go`](../../../service/ha_leader_drain.go) 为每个单活工作器派生可取消 `runCtx` 并分配独立排空预算；排空先停入队/广播释放长连再撤出，超时后停止续约让租约自然过期而不提前主动释放 `Lease`。
- **读走 Lister、写前直读实时 API**：K8s 只读查询统一走带 `WithTransform` 裁剪的 Informer/Lister，但破坏性调和与自愈回滚必须在 `RetryOnConflict` 内直读实时 K8s API。
- **架构文档同步**：增减 `HALeaderManager` 单活后台工作器时，同步更新 2026-11-24-pg-valkey-rustfs-helm-middleware.md。

## 4. ClickHouse 物化视图与持久化默认值耦合

- **MV 版本升代**：调整 [`scripts/clickhouse/nginx_access_agg_1m.sql`](../../../scripts/clickhouse/nginx_access_agg_1m.sql) 与 [`service/clickhouse_service.go`](../../../service/clickhouse_service.go) 时保持旧版查询向后兼容探测、加互斥锁并分天窗口回填。
- **默认值变更联动**：修改 SLA / Sidecar 等默认值时，除同步后端配置、[`deploy/helm/kubea/values.yaml`](../../../deploy/helm/kubea/values.yaml) 与前端默认值外，须检查运行期已落库表（如 `monitor_sla_settings`）及 Helm `--reuse-values` 是否会掩盖新默认值，必要时在升级后通过接口或 `--set` 显式对齐。

## 5. 本地真实中间件集成验证

改动迁移、分布式锁、Stream、缓存或 S3 逻辑后，拉起 [`deploy/docker-compose.ha.yaml`](../../../deploy/docker-compose.ha.yaml) 验证真实 PG 18 + Valkey 9.1 + RustFS 1.0.6 集成用例并清理：

```powershell
docker compose -f deploy/docker-compose.ha.yaml up -d
if ($LASTEXITCODE -ne 0) { throw "compose up failed" }
go test -count=1 ./store/... -run TestIntegration
if ($LASTEXITCODE -ne 0) { throw "store integration failed" }
go test -count=1 ./service/... -run "TestIntegrationHA|TestS3RustFS"
if ($LASTEXITCODE -ne 0) { throw "service integration failed" }
docker compose -f deploy/docker-compose.ha.yaml down -v
```

**完成判据**：本地 PG/Valkey/RustFS 集成测试与 `go test -count=1 ./store/...` 全绿，且临时 Compose 卷已 `down -v` 清理。

---
name: kubea-code-review
description: Review KubeZhiwei diffs via change-scope routing, authoritative docs, and Standards+Spec dual-axis checks. Use when reviewing branches, PRs, or WIP changes.
---

# KubeZhiwei 代码与文档审查规程

先定范围、再读权威规范、最后看 Diff。避免只凭印象审查或手工重复静态工具已覆盖的句法检查。

## 1. 先查变更范围（Reading Diff 之前）

在终端执行 [`scripts/change-scope.mjs`](../../../scripts/change-scope.mjs)（分支评审可加 `--base <ref>`，如 `origin/develop`）：

```powershell
node scripts/change-scope.mjs
```

记录返回的 `surfaces`、`requiredReferences`、`recommendedChecks` 与 `reviewTriggers.dualAxisReviewRequired`。

## 2. 先读权威事实源，再看 `git diff`

根据改动命中的区域，在查看 Diff 之前先打开并读取对应权威文档：

- **必读基准**：[`AGENTS.md`](../../../AGENTS.md) 与 [`CODING_STANDARDS.md`](../../../CODING_STANDARDS.md)。
- **后端 / 领域边界 / 鉴权 / SLA / APM / Grafana / AI / 应用市场 / Nginx 网关**：[`CONTEXT.md`](../../../CONTEXT.md) 与 [`docs/ai-agent-design.md`](../../../docs/ai-agent-design.md)。
- **前端 `web/`**：[`DESIGN.md`](../../../DESIGN.md)。
- **HA 迁移 / 缓存 / 滚动升级**：[`kubea-ha-evolution`](../kubea-ha-evolution/SKILL.md)（当触及 `store/migrations/*.sql`、`service/query_cache*.go`、`service/ha_*.go`、`service/audit_async_ingester*.go`、`service/auth_session*.go` 或 `store/redis_keys.go`）。
- **活跃决策记忆**：扫描 `.agents/notes/implemented/` 中与改动模块重叠的 Note（规范见 [`.agents/notes/README.md`](../../notes/README.md)）；严禁把 `.agents/notes/archived/` 当作现行规则。
- **任务 Spec**：若变更对应 `tasks/plan/` 计划或 Issue，先读验收标准。

## 3. 路由专业审查器与双轴审查门禁

1. **先确认机械门禁输出**：确认 `recommendedChecks` 已运行；当主代理已随评审请求附上当前干净工作区通过的完整 `scripts/check.ps1` 输出时，只读审查子代理无需重复跑全量 `scripts/check.ps1`，改为针对变更边界运行定向验证（如 `helm template` 边界参数、`go test -count=1 ./<pkg>`、`git diff`）。已被 [`web/eslint.config.js`](../../../web/eslint.config.js) 与 [`web/tests/cdsTokensContract.test.ts`](../../../web/tests/cdsTokensContract.test.ts) 拦截的条目不在人工评审中重复扫描。
2. **双轴审查门禁**：当 `dualAxisReviewRequired` 为 `true` 时，按 [`AGENTS.md`](../../../AGENTS.md) 并发派发干净上下文的 `Standards` 与 `Spec` 双轴审查子代理核验 `git diff`。
3. **专项 Checklist 路由**（细则由各专项文件单一承载，不在此复刻）：
   - 改动含 `web/` → 对照 [`.claude/agents/frontend-reviewer.md`](../../../.claude/agents/frontend-reviewer.md) 与 [`CODING_STANDARDS.md`](../../../CODING_STANDARDS.md) §2。
   - 改动含 `middle/`、`controller/router.go`、`deploy/` 或 `service/` 鉴权/RBAC/CRD/Apply/自愈/SFTP/MinIO/应用市场/Nginx 网关/工作区文件 → 对照 [`.claude/agents/security-reviewer.md`](../../../.claude/agents/security-reviewer.md)。
   - 改动含 `deploy/`、`store/`（含 `migrations/*.sql`）、`service/{ha_*,query_cache*,audit_async_ingester*,agent_turn_broker*,auth_session*}` 或 `scripts/*helm*` → 对照 [`.claude/agents/deploy-ha-reviewer.md`](../../../.claude/agents/deploy-ha-reviewer.md) 与 [`kubea-ha-evolution`](../kubea-ha-evolution/SKILL.md)。

## 4. 核验核心非机械工程不变量

对照 [`CODING_STANDARDS.md`](../../../CODING_STANDARDS.md) 与 [`CONTEXT.md`](../../../CONTEXT.md) 逐项抽查 Diff 涉及的边界：

- 外部 I/O 绑定有界超时 `context.Context`；K8s 读走 Informer/Lister，写前调和与回滚直读实时 API 且使用 `service.K8s.GetClient(cluster)`。
- ClickHouse `EmptyDomainSentinel`、SLA 滞回与 499 活性窗口、三端告警联动、PromQL/MetricsQL 跨集群兼容与 `or` 临时标签、Grafana `/api/datasources/proxy/uid/:uid/...`（`int64`）及非 `nil` JSON 切片契约。
- 分页 RBAC 过滤先于 SQL `LIMIT`、HTTP 500 不透传原始 DB 错误、状态机终态与外部通知重试解耦。

## 5. 文档、注释与 Agent Note 语义审查

若 Diff 新增或修改注释、文档、Skill 或 `.agents/notes/`，按 [`kubea-prose-and-cot-hygiene`](../kubea-prose-and-cot-hygiene/SKILL.md) 核验：剔除泄漏的思维链、评审轮次回指与时间差叙事，严守“一条事实一处归属”，并保留具体符号名、数值上限与安全边界。

## 6. 审查输出格式

按 `Critical` / `High` / `Medium` / `Low` 分级输出，每条给出精确 `file:line` 引用、违反的契约条款、最小可执行修复方案，并区分已读码证实的缺陷与待运行验证项。

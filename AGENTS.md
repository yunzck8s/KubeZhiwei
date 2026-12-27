# AGENTS.md

知微（KubeZhiwei，代码内沿用 `kubea` 标识）是 Kubernetes 运维与故障诊断平台，涵盖多集群管理、网关 SLA 告警、OOM Dump 与 AI 根因诊断。

## Build, Test & Check Commands

```powershell
# 迭代时按变更范围检查，交付前执行全量检查
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check.ps1 -Scope auto
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check.ps1

# 发版或改动 web/ 后必跑
npm --prefix web run build
go build -tags embed_ui ./...
```

### 本地开发环境须知（Windows）

保持本地 `config.yaml` 未修改且未暂存。处理 PowerShell 编码、跨端脚本、沙箱权限、Git Hook 或 Swarm 协作前，查阅[本地开发指南](docs/agents/local-development.md)。

## Core Architecture Map

- **启动与配置**　`main.go` 管理服务生命周期，`third/init_webhook.go` 加载配置和 Webhook，`config/` 定义配置与环境变量覆盖。
- **HTTP / WS**　路由在 `controller/router.go` 注册，鉴权与审计在 `middle/`。新增路由须位于 `/api/` 或 `/ws` 下，见[路由鉴权契约](controller/router_auth_contract_test.go)。
- **领域与存储**　`service/` 实现业务逻辑和 Go MCP 工具，`store/migrations/` 存放 PostgreSQL 只增迁移，`store/redis_keys.go` 定义 Valkey 键空间。
- **控制台与侧车**　`web/` 为 React 控制台，`agent-sidecar/` 负责 Pi Agent 会话编排。各自测试在 `web/tests/` 和 `agent-sidecar/test/`。
- **技能**　工程技能以 `.agents/skills/` 为准，`.claude/skills/` 为同步存根。容器运行时技能在 `skills/`。

## Pre-Completion Review Gate

运行 `node scripts/change-scope.mjs` 查看影响范围。触及 **3 个及以上非测试源码文件**，或涉及**认证/只读权限、RBAC、受控自愈、核心状态机、PG 迁移/缓存、新视图页面、Helm/HA 部署**时，须先跑通 `scripts/check.ps1`，再并发派发两个独立、干净上下文的子代理审查 `git diff`。

- **Standards** 对照 [编码规范](CODING_STANDARDS.md)、[设计规范](DESIGN.md) 和适用的 `.claude/agents/{frontend,security,deploy-ha}-reviewer.md`。
- **Spec** 对照任务计划和契约。

## Context Pointers（按任务分支必读）

- **前端**　修改 `web/` 页面、组件或样式前读 [DESIGN.md](DESIGN.md) 及适用的 `docs/design/` 专题。
- **后端**　修改 SLA/告警自愈、应用市场、Nginx 网关、QueryCache、CRD/OOM、Grafana/APM、IAM/RBAC 或响应信封前读 [CONTEXT.md](CONTEXT.md)。
- **HA 持久化、PG 迁移、Valkey 缓存与无状态滚动升级**　按 [kubea-ha-evolution](.agents/skills/kubea-ha-evolution/SKILL.md) 验证。
- **Helm Chart 与嵌入式中间件**　修改 `deploy/helm/kubea/` 前读 [Chart 指南](deploy/helm/kubea/AGENTS.md)。
- **代码审查与工程取舍**　参阅 [CODING_STANDARDS.md](CODING_STANDARDS.md)。
- **构建与发布**　Helm 部署见 [Chart 说明](deploy/helm/kubea/README.md)。集群操作须显式指定 `--context` / `--kube-context`。
- **AI 诊断与侧车**　修改 `service/agent_*.go`、`agent-sidecar/` 或 `skills/` 前读 [AI 设计](docs/ai-agent-design.md) 和 [kubea-agent-experience](.agents/skills/kubea-agent-experience/SKILL.md)。
- **HTTP 接口**　新增或调整接口按 [api-doc](.agents/skills/api-doc/SKILL.md) 更新 `docs/api-*.md` 与 `docs/openapi.yaml`。
- **工程记忆与技能同步**　决策记录遵循 [Notes 规范](.agents/notes/README.md)，已归档内容不可变。变更 `.agents/skills/` 后运行 `node scripts/verify-agent-skills.mjs --sync`。
- **排障**　跨会话经验见[运行时排坑备忘](tasks/lessons.md)。

---
name: kubea-scoped-checks
description: Select minimal verification commands per changed surface via scripts/change-scope.mjs and enforce full release gates. Use when deciding which tests or checks to run.
---

# KubeZhiwei 分层范围验证规程（Scoped Checks）

迭代中途优先使用 `scripts/check.ps1 -Scope auto`（调用 `scripts/change-scope.mjs` 仅跑命中面检查），避免每次小改都重跑全栈门禁；在最终交付与发版前再强制执行全量收口门禁。

## 1. 一键作用域验证与影响面判定

```powershell
# 迭代中途（按 git 变更面自动选择最小充分门禁）
powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check.ps1 -Scope auto
# 仅查看变更影响面 JSON（分支对比可加 --base <ref>）
node scripts/change-scope.mjs
```

PowerShell 5.1 使用换行与 `$LASTEXITCODE` 分步检查（不写 `&&`）；Windows 下执行 `go test` 不传 `-race`（本机无 CGO/`gcc`），涉及监听回环端口的 `httptest.NewServer` 单测需在非沙箱权限下运行。

## 2. 按改动面选择最小充分验证命令

| 改动面（`surface`） | 迭代期最小充分验证命令 | 边界说明与陷阱 |
| :--- | :--- | :--- |
| `go-backend`（`*.go`、`go.mod`、`store/migrations/*.sql`、`config-monitor.yaml`、`config-dump.yaml`） | `go vet ./<pkg>/...`<br>`go test -v ./<pkg> -run <Pattern>`<br>`go build ./...` | 提交或交卷前补跑全部 Go 包（含根包 `.`）：`go test ./config/... ./controller/... ./middle/... ./model/... ./service/... ./store/... ./third/... ./utils/... ./scripts/helmschema/... .` |
| `web-frontend`（`web/**`） | `npm --prefix web run lint`<br>`npm --prefix web run typecheck`<br>`node --test "web/tests/<target>.test.ts"`（或 `npm --prefix web test`） | 首选 `npm --prefix web run typecheck`（`tsc -b`），不使用忽略 references 的空转 `tsc --noEmit` |
| `agent-sidecar`（`agent-sidecar/**`） | `npm --prefix agent-sidecar run typecheck`<br>`npm --prefix agent-sidecar test` | 依赖 `agent-sidecar/node_modules/typescript/bin/tsc`；缺失时先执行 `npm --prefix agent-sidecar ci` |
| 跨栈 AI 契约（改动 `service/agent_*.go` 或 `skills/**`，即使未改 `web/` 与 `agent-sidecar/`） | 在 `web` 目录执行 `node --test tests/remediationModel.test.ts tests/interactiveToolsContract.test.ts tests/toolDecisionPolicy.test.ts`<br>`npm --prefix agent-sidecar test`<br>`go test ./service -run "TestAgent|TestJSONSlices|TestBuiltinSkills|TestClassifyAudit"` | 与 [`.githooks/pre-commit`](../../../.githooks/pre-commit) 对齐：Go 全量 MCP 工具、保护命名空间或全量运行时手册任一变化都会触发跨栈一致性断言 |
| `agent-harness` / `docs` / `scripts`（`.agents/**`、`.claude/**`、根文档、`docs/agents/**`、`scripts/*.mjs`） | `node scripts/verify-agent-notes.mjs`<br>`node scripts/verify-agent-skills.mjs`<br>`node scripts/verify-doc-links.mjs`<br>`node --test "scripts/tests/*.test.mjs"`（改动门禁脚本或测试时）<br>`node scripts/check-file-lines.mjs`（改动 `.go`/`.ts`/`.tsx`/`.mjs`/`.css` 时） | 修改 `.agents/skills/*/SKILL.md` 后须由 `node scripts/verify-agent-skills.mjs --sync` 同步 `.claude/skills/` 薄存根；归档 Note 后须带 `--seal` 封存（详见 [`kubea-archive-agent-notes`](../kubea-archive-agent-notes/SKILL.md)） |
| `deploy-k8s`（`deploy/**`、`Dockerfile*`） | `helm lint deploy/helm/kubea --with-subcharts`（及 `examples/values-{standalone,prod,offline}.yaml`）<br>`go test -count=1 ./scripts/helmschema/...`<br>`node scripts/check-helm.mjs` | 操作任何集群必须显式指定 `--context` / `--kube-context` |

## 3. 强制全量收口门禁（Pre-Completion & Release）

出现以下任一情形时，**必须**执行完整收口验证（不能以局部抽测替代）：

1. **任务交付前（含多面改动或准备汇报完成）**：
   ```powershell
   powershell -NoProfile -ExecutionPolicy Bypass -File scripts/check.ps1
   ```
   该脚本已覆盖全量 Go 包 vet/build/test（含 `store` 与 `scripts/helmschema`）、Web lint/typecheck/test、Sidecar 单测/typecheck、行数棘轮、Helm lint + 离线 K8s Schema 校验，以及全部 Harness 门禁。
2. **涉及前端构建、内嵌 UI 路由（`web/`、`controller/ui.go`）或发版打包**：
   ```powershell
   npm --prefix web run build
   go build -tags embed_ui ./...
   ```
   （改动 `controller/ui.go` 或 `web/index.html` 时额外执行 `go test -tags embed_ui -v ./controller -run TestUI`。）

## 4. 排障与错误归因纪律

依据 `tasks/lessons.md` §5，**严禁使用 `git stash` 探测报错是否为历史遗留**；请直接对照 `git status --short`、`git diff --stat` 与 `git show HEAD:<path>` 核实改动前后差异。

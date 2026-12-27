# 本地开发指南

## Windows 与跨端脚本

- 在 PowerShell 5.1 中逐行运行外部命令，每步检查 `$LASTEXITCODE`。写 Git 提交说明文件、向 Git Bash 或 Linux 容器传递多行脚本、用 `rg` 过滤文件时，按[排坑备忘](../../tasks/lessons.md)处理 UTF-8 BOM、换行和通配符。
- Windows 本地默认运行普通 Go 测试。需要核对工具链时，运行 `go env CGO_ENABLED` 与 `Get-Command gcc`。启用 CGO 的 Linux GitLab CI 执行 `go test -race`。
- 本机沙箱限制 `docker`、`kubectl`、`helm`、Git 写操作和监听回环端口的 `httptest.NewServer` 测试。在操作已获授权的前提下，按需申请对应命令的沙箱外执行权限。

## Git Hook 与检查范围

运行 `git config --get core.hooksPath` 核对当前仓库的 Hook 路径。需要启用[提交钩子](../../.githooks/pre-commit)时，用 `git config --local core.hooksPath .githooks` 配置本仓库。

- 排查触发范围时，`node scripts/change-scope.mjs --pre-commit` 只读取暂存变更，校验敏感路径并列出门禁名称。默认的 `node scripts/change-scope.mjs` 还纳入未暂存和未跟踪的文件，输出 JSON 中的 `gates` 供 `scripts/check.ps1 -Scope auto` 使用。
- 按改动面选择验证命令，见 [kubea-scoped-checks](../../.agents/skills/kubea-scoped-checks/SKILL.md)。
- 排查文件行数门禁，核对[检查脚本](../../scripts/check-file-lines.mjs)与[存量基线](../../scripts/max-lines-baseline.json)。

## Swarm 协作

启用 Swarm 且 worker 数 `>= 4` 时，须同步配置 Swarm Monitor 巡检。获准集成各 worktree 的变更后，默认使用 `cherry-pick` 或 squash。

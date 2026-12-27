# KubeOps 控制台（前端）

基于 **React + Vite + TypeScript** 的 Kubernetes 管理控制台，直接对接本仓库 Go 后端的 `/api/k8s/*` 接口。
设计来源：claude.ai/design 项目「Kubernetes Dashboard SaaS设计 → K8s 控制台」。

## 视图
- **总览仪表盘**：资源计数 KPI、节点就绪率、Pod 状态分布、命名空间 Pod 分布、节点列表、Top CPU Pod
- **节点**：可调度节点列表 + 详情抽屉（污点）
- **工作负载**：Deployments / StatefulSets / DaemonSets / Pods（带详情抽屉）
- **配置与密钥**：ConfigMaps（键值详情抽屉）
- **存储**：StorageClasses
- **服务与网络**：Ingress 存在性检测

> 后端尚未提供接口的部分（Service 列表、PV/PVC、Secret、事件流等）统一以「接口待提供」空态呈现，
> **不使用任何假数据**。后端补齐接口后，在 `src/api/k8s.ts` 增加对应函数并替换空态即可。

## 本地开发
```bash
cd web
npm install
npm run dev          # http://localhost:5273/
```
dev 阶段 Vite 会把 `/api`、`/ws` 代理到后端（默认 `http://127.0.0.1:19090`）。
后端地址可改：`KUBEA_BACKEND=http://host:port npm run dev`。

需要后端同时运行：
```bash
# 仓库根目录
go run main.go -config config.yaml
```

## 构建
```bash
cd web
npm run build        # 产物输出到 web/dist（base = /）
```

## 由 Go 单二进制托管（生产）
前端构建产物可内嵌进后端二进制，由 Go 在根路径 `/` 下托管（SPA + 静态资源 + 前端路由回退）。

```bash
# 1) 构建前端
cd web && npm run build && cd ..
# 2) 带 embed_ui 标签构建后端（把 web/dist 内嵌进二进制）
go build -tags embed_ui -o kubea .
# 3) 运行后访问 http://<host>:19090/
./kubea -config config.yaml
```

说明：
- **默认构建**（`go build ./...`）不内嵌前端，`/` 返回提示信息；这样未构建前端时后端依旧可编译。
- 内嵌逻辑见 `web/ui_embed.go` / `web/ui_noembed.go`（build tag 切换）与 `controller/ui.go`。
- `web/dist` 已被 `.gitignore` 忽略，CI/发布前需先执行前端构建再带标签编译。

## 目录结构
```
web/src/
  api/         # 后端接口封装（client + types + k8s 端点）
  context/     # 全局集群/命名空间/刷新状态
  hooks/       # useApi 数据拉取
  components/  # 布局、UI 原子、图表、抽屉、图标
  views/       # 6 个页面视图
  styles/      # 全局样式与设计令牌（CSS 变量）
  theme.ts     # 设计令牌（颜色/字体/圆角/阴影/状态色）
```

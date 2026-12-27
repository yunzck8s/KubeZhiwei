---
name: gateway-routing-4xx-troubleshooting
description: 网关 404/405/401/403 路由异常、URL 拼接错误（双斜杠/空服务段）、异常大流量告警、Nginx 网关配置漂移与 TLS 证书排查手册
---

## Goal

定位 HTTP 4xx（404 / 405 / 401 / 403）、URL 路径拼接异常、异常爬虫/单 IP 突发流量、Nginx 网关配置漂移或 TLS 证书异常的根因，区分「客户端/前端配置错误」「网关路由缺失」与「上游服务异常」。

## Workflow

1. **提取 4xx 明细与入口对比**：
   - 调用 `get_sla_error_details`（分别核对域名入口、直连 IP 或空域名 `"__EMPTY__"`，设置 `path` 与 `time_range="1h"`）：
     - 检查 `status_breakdown` 是否呈**低延迟快速拒绝**（如 `avg_response_sec < 0.05` 且 `avg_upstream_sec` 极低）；若是，多为网关/前端路由未匹配而非后端超时。
     - 提取 `top_referers`、`top_user_agents`、`top_client_ips` 与 `recent_samples`（含 `query`、`trace_id`）。
2. **还原同客户端相邻调用链（关键）**：
   - 针对 `top_client_ips` 中真实业务终端 IP，调用 `get_sla_error_details(only_errors=false, client_ip=..., limit=50)`，或用 `query_logs` **去掉 `keyword` 限制**在异常时间戳 **±30s** 内检索同一 `client_ip`/设备或 `trace_id` 的完整请求序列，识别前置试探与降级请求（例如先请求 `/form-api/smartList` 404，紧接着降级请求 `/bn/smart` 404）。
   - 同时检查 `top_user_agents` 与多设备分布：若多款真实手机/业务 UA 持续触发，属真实业务功能故障而非爬虫噪声；若单 IP/扫描器 UA 高频探测 `/.env`、`/actuator` 等路径，则属恶意扫描或异常流量。
3. **核验服务名真伪与网关路由**：
   - 警惕 KubeZhiwei Service SLA 四级解析器的路径回退标签（如 `/mainApi//bn/smart` 因双斜杠缺服务段被提取为 `smart`）：用 `get_k8s_resource(kind="deployment")` 与 `get_k8s_resource(kind="service")` 核实目标微服务是否真实存在及副本就绪度。
   - 用 `get_k8s_resource(kind="ingress")` 与 `get_k8s_resource(kind="configmap")`（如网关/前端配置）核查对应路由规则、rewrite/前缀剥离与上游 Service/Endpoints 是否匹配。
   - 若涉及 HTTPS/TLS 握手失败或证书过期，用 `list_crds(group="cert-manager.io")` 与 `get_custom_resource` 检查 `Certificate` / `CertificateRequest` 状态及 `nginx-proxy` 注解配置。
4. **实证前端静态页面与公共组件配置（只要有权限必须执行）**：
   - 当 `Referer` 指向具体 HTML 页面或静态前端入口时，调用 `http_probe_readonly`（配合 `search=` 参数检索功能码、控件 ID、表名或 异常路径片段）读取静态页面配置及引用的公共 JS，直接坐实是否因字段/控件漏填 `serviceName`、`tableCode` 或 URL 模板错误导致拼出双斜杠路径。
   - 若因环境/白名单限制无法调用 `http_probe_readonly`，必须在报告中明确标为「受限未验证」，并给出具体待拉取的 Referer URL 与检索关键字供后续追问一键核查。

## Synthesize Findings

- 明确区分：
  - **前端/表单/调用方配置缺陷**（如 URL 双斜杠 `//`、空变量、旧页面缓存）；
  - **网关路由或鉴权规则变更**（Ingress/Gateway 缺路由、401/403 规则拦截）；
  - **上游接口下线/未部署**（路径服务名正确且路由通畅，但业务容器返回 404）；
  - **外部扫描/单 IP 异常大流量**（非业务 UA 集中扫路径）。
- 严格区分「已确认事实」「推断」「受限未验证」。

## Recommended Remediation Steps

- **严禁盲目重启/扩容 Pod 或回滚整个网关**：纯 4xx 客户端拼错或表单配置缺失，重启 Pod 无法修复且会造成无效抖动；严禁对本场景调用 `remediate_*` 工具。
- **表单/前端配置缺失**：直接移交对应业务表单或前端负责人补全缺失字段（并建议对空 `serviceName` 增加前端校验拦截）。
- **网关路由/证书异常**：按低风险原则核对并补齐对应 Ingress/Gateway 路由或触发 cert-manager 续签。
- **恶意扫描/大流量**：建议网关限流或封禁异常源 IP，避免简单屏蔽全部 4xx 告警。

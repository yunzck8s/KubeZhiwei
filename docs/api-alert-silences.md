# 告警中心服务静默

在告警中心按服务聚合，选择「服务静默」。核对目标服务、静默板块（4 个可选板块）和当前命中列表后，选择时长或预约起止时间。静默列表中同一 ID 可统一续期或提前解除。重叠的其他静默仍独立生效。

## 请求示例

`POST /api/alerts/silences` 使用 `alert.write`，成功返回 `data.id`。服务静默固定包含 `cluster` 与 `@service_v2` 两个精确匹配器。`cluster` 使用 `SameRBACCluster` 归一化比较（默认集群下 `""` 与默认集群名互通，显式其他集群严格隔离）。

```json
{
  "matchers": [
    {"name":"cluster","is_equal":true,"is_regex":false,"value":""},
    {"name":"@service_v2","is_equal":true,"is_regex":false,"value":"{\"application\":\"order-service\",\"namespace\":\"default\",\"deployment\":\"order-service\",\"scopes\":[\"sla_interface\",\"sla_service\",\"app_metrics\",\"workload\"]}"}
  ],
  "duration":"2h",
  "comment":"数据库服务维护"
}
```

### 板块与字段校验

`@service_v2` 必须带 `scopes`。合法值为以下 4 项，不允许重复或未知值；省略或传空数组 `[]` 返回 `400`（`服务静默至少需要选择一个静默板块`）。

- `sla_interface`：接口级 Nginx SLA 告警（`labels["alert_type"] == "nginx_performance"`、`labels["level"] == "interface"` 且 `strings.TrimSpace(annotations["service"]) == application`）。动态归属服务保留在 `annotations["service"]` 中以保持 `alertKey` 指纹稳定。
- `sla_service`：服务级 Nginx SLA 告警（`labels["service"] == application` 且 `labels["instance"] == application`）。
- `app_metrics`：应用指标告警（`labels["application"] == application`）。
- `workload`：工作负载告警（`labels["namespace"] == namespace` 非空，且 `labels["deployment"] == deployment` 或缺少 `deployment` 时 `labels["pod"]` 为 `deployment` 加 `-[a-z0-9]{8,10}-[a-z0-9]{5}` 后缀）。

字段校验规则：

- 启用 `sla_interface`、`sla_service`、`app_metrics` 中任一板块时，要求 `application` 非空且无首尾空白。
- 启用 `workload` 板块时，要求 `namespace`（DNS1123Label）与 `deployment`（DNS1123Subdomain）非空且合法。
- 未启用 `workload` 时，`namespace` 与 `deployment` 可为空，但若非空仍须满足 DNS1123 格式校验；仅启用 `workload` 时，`application` 可为空，但若非空仍须无首尾空白。

## 接口清单

- `GET /api/alerts/silences/service-targets?cluster=<cluster>`：需 `alert.read`（显式 `cluster` 校验精确集群权限；空 `cluster` 在非全集群授权时校验默认集群权限）。聚合 K8s Deployment、Nacos 归属（仅默认集群，最多等待 2s，超时返回上一份缓存）与当前活跃告警，按 `active_alert_count` 倒序返回。K8s 与 Nacos 来源只包含调用者持有 `workload.read` 的命名空间（未归属到工作负载的 Nacos 服务按 `default` 判定）；活跃告警来源按 `alert.read` 返回：

```json
{
  "msg": "获取服务静默候选成功",
  "data": {
    "cluster": "prod-cluster",
    "items": [
      {
        "application": "order-service",
        "namespace": "default",
        "deployment": "order-service",
        "sources": ["nacos", "k8s", "active_alert"],
        "active_alert_count": 2,
        "active_scopes": ["app_metrics"]
      }
    ]
  }
}
```

- `POST /api/alerts/silences/preview`：传相同的 `matchers`，需 `alert.write`。返回 `data.matched_count` 和 `data.items`（含 `annotations`），仅统计当前可见告警。
- `GET /api/alerts/silences`：需 `alert.read`，返回 `data.items` 和 `data.total`。每条规则包含 `status`、`matched_count`、`matched_alerts`（含 `annotations`）和匹配器。
- `PUT /api/alerts/silences/{id}`：传完整规则。可用 RFC3339 `starts_at`、`ends_at` 替代 `duration`。更新和 `DELETE /api/alerts/silences/{id}` 均需 `alert.write`。

## 命中范围

集群须通过 `SameRBACCluster` 匹配；告警携带非空 `namespace` 且目标 `namespace` 非空时须严格一致。随后仅评估已启用的 `scopes`，满足任一启用板块即可静默，告警名和严重级别不限。普通多标签静默仍要求所有条件同时成立。

## 旧格式 `@service`

服务静默沿用原有持久化结构，无需数据库迁移。`@service` 规则继续可创建和续期，命中范围固定：

- `cluster` 与告警标签逐字相等（空值只匹配缺失或为空的集群标签）。
- 覆盖 `sla_service`、`app_metrics`、`workload`，不覆盖接口级 SLA。
- `application`、`namespace`、`deployment` 均必填，带 `scopes` 返回 `400`。

控制台修改旧规则的关联字段或板块后，按 `@service_v2` 保存，集群比较随之改为归一化比较。

## 滚动升级与回滚

不识别 `@service_v2` 的版本把它当作普通标签匹配器，没有告警带有该标签，因此该规则在旧副本上不静默任何告警，规则本身保留。混合版本期间由旧副本执行评估时，通知照常发出；全部副本升级完成后再依赖新格式规则。

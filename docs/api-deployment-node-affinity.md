# Deployment 节点亲和调度接口文档

## 背景

用于查询集群可调度节点列表，以及为指定 Deployment 设置或取消**多节点硬亲和（`requiredDuringSchedulingIgnoredDuringExecution` + `kubernetes.io/hostname In [...]`）**。

核心设计语义：
- **多节点硬亲和设置（全量覆盖）**：支持一次指定一个或多个目标节点，生成的规则为 `kubernetes.io/hostname In [node1, node2, ...]`；同时**保留** Deployment 原有的 `PodAffinity`、`PodAntiAffinity` 及 `NodeAffinity.PreferredDuringSchedulingIgnoredDuringExecution` 软亲和规则。
- **目标节点可调度性原子预校验**：设置亲和前，先校验所有目标节点是否存在、是否未暂停调度（`Spec.Unschedulable == false`）、是否无污点（`len(Spec.Taints) == 0`）。任一目标节点不满足条件则**整批拒绝（HTTP 400）**，不会部分修改 Deployment。
- **支持全量取消与按节点列表部分移除**：取消接口在不传节点参数时清空整个 `NodeAffinity`（保留 `PodAffinity`/`PodAntiAffinity`）；在传入节点列表时仅从 `kubernetes.io/hostname In` 规则中剔除指定节点，若剔除后无剩余节点则自动逐级收敛空指针为 `nil`。
- **多入参格式兼容**：同时支持 `application/json`（数组或逗号分隔字符串）、`application/x-www-form-urlencoded` 及 URL Query 参数。

---

## 接口列表

| 方法 | 路径 | Handler | 说明 |
|---|---|---|---|
| `GET` | `/api/k8s/node/list` | `controller.Deployment.GetNodes` | 获取集群当前可调度的节点名称列表 |
| `POST` | `/api/k8s/deployment/affinity` | `controller.Deployment.SetDeploymentNode` | 设置 Deployment 节点硬亲和（全量覆盖主机名硬亲和节点列表） |
| `POST` | `/api/k8s/deployment/affinity/remove` | `controller.Deployment.RemoveDeploymentAffinity` | 取消 Deployment 节点硬亲和（支持全量取消或按指定节点移除） |

---

## 1. 获取可调度节点列表

```
GET /api/k8s/node/list
```

### 请求参数（Query）

| 参数 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `cluster` | `string` | 否 | 集群名称，缺省使用默认集群 |

### 过滤规则

仅返回同时满足以下两个条件的节点：
1. `node.Spec.Unschedulable == false`（未执行 cordon / 暂停调度）
2. `len(node.Spec.Taints) == 0`（无任何污点，含退役污点 `kubea.io/retired` 等）

> 如需获取包含带污点/隔离节点的完整节点列表，请使用 `GET /api/k8s/node/all`。

### 响应示例（200 OK）

```bash
curl 'http://<host>:19090/api/k8s/node/list?cluster=TST-1'
```

```json
{
  "nodes": [
    "k8s-node-01",
    "k8s-node-02",
    "k8s-node-03"
  ]
}
```

---

## 2. 设置 Deployment 节点硬亲和

```
POST /api/k8s/deployment/affinity
```

### 请求参数（支持 JSON Body / Form / Query）

| 参数名 | 兼容别名 | 类型 | 必填 | 说明 |
|---|---|---|---|---|
| `deployName` | `deployment_name` | `string` | 是 | 目标 Deployment 名称 |
| `namespace` | - | `string` | 是 | 命名空间 |
| `cluster` | - | `string` | 否 | 集群名称，缺省使用默认集群 |
| `nodeNames` | `node_names` | `[]string` | 二选一 | 目标节点名称数组（各元素内部也支持逗号分隔） |
| `nodename` | `nodeName`、`node_name` | `string` | 二选一 | 单个节点名称，或多个以英文逗号 `,` 分隔的节点名称字符串 |

> **节点名归一化规则**：服务端会将 `nodeNames`/`node_names`/`nodename`/`nodeName`/`node_name` 汇总后按 `,` 拆分、`TrimSpace` 去除首尾空白、忽略空字符串，并按首次出现顺序去重。归一化后至少需要包含 1 个有效节点名。

### 请求示例

#### 方式 A：JSON 数组（推荐）

```bash
curl -X POST 'http://<host>:19090/api/k8s/deployment/affinity' \
  -H 'Content-Type: application/json' \
  -d '{
    "cluster": "TST-1",
    "namespace": "default",
    "deployName": "order-service",
    "nodeNames": ["k8s-node-01", "k8s-node-02"]
  }'
```

#### 方式 B：逗号分隔字符串（Form / Query / JSON 均可）

```bash
curl -X POST 'http://<host>:19090/api/k8s/deployment/affinity' \
  -d 'cluster=TST-1&namespace=default&deployName=order-service&nodename=k8s-node-01,k8s-node-02'
```

### 响应示例

#### 成功（200 OK）

```json
{
  "msg": "Deployment order-service 节点亲和已更新",
  "message": "Deployment order-service updated",
  "data": {
    "deploymentName": "order-service",
    "namespace": "default",
    "nodeNames": [
      "k8s-node-01",
      "k8s-node-02"
    ]
  }
}
```

#### 校验失败（400 Bad Request）

当参数缺失、节点列表为空，或任一目标节点不存在 / 已暂停调度 / 存在污点时，整批拒绝且不修改 Deployment：

```json
{
  "msg": "目标节点不可调度: 节点 k8s-node-99 不存在; 节点 k8s-node-04 存在污点不可调度",
  "error": "目标节点不可调度: 节点 k8s-node-99 不存在; 节点 k8s-node-04 存在污点不可调度",
  "data": null
}
```

#### Deployment 不存在（404 Not Found）

```json
{
  "msg": "Deployment not found",
  "error": "Deployment not found",
  "data": null
}
```

### K8s 资源变更说明

写入后的 `Spec.Template.Spec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution` 结构如下（原有的 `PodAffinity`、`PodAntiAffinity` 及 `PreferredDuringSchedulingIgnoredDuringExecution` 均保留）：

```yaml
affinity:
  nodeAffinity:
    requiredDuringSchedulingIgnoredDuringExecution:
      nodeSelectorTerms:
        - matchExpressions:
            - key: kubernetes.io/hostname
              operator: In
              values:
                - k8s-node-01
                - k8s-node-02
```

---

## 3. 取消 Deployment 节点硬亲和

```
POST /api/k8s/deployment/affinity/remove
```

### 请求参数（支持 JSON Body / Form / Query）

| 参数名 | 兼容别名 | 类型 | 必填 | 说明 |
|---|---|---|---|---|
| `deployName` | `deployment_name` | `string` | 是 | 目标 Deployment 名称 |
| `namespace` | - | `string` | 是 | 命名空间 |
| `cluster` | - | `string` | 否 | 集群名称，缺省使用默认集群 |
| `nodeNames` | `node_names` | `[]string` | 否 | 指定要从亲和列表中移除的节点数组；**不传或为空时清空全部 `NodeAffinity`** |
| `nodename` | `nodeName`、`node_name` | `string` | 否 | 指定要移除的单节点或逗号分隔多节点字符串；**不传或为空时清空全部 `NodeAffinity`** |

### 两种取消模式

1. **全量取消（未传节点参数）**：
   - 将 `Affinity.NodeAffinity` 置为 `nil`。
   - 若 `PodAffinity` 与 `PodAntiAffinity` 也均为 `nil`，则将顶层 `Affinity` 置为 `nil`。
2. **按节点列表部分移除（传入 1 个或多个节点名）**：
   - 仅从 `RequiredDuringSchedulingIgnoredDuringExecution` 的 `kubernetes.io/hostname In [...]` 表达式中剔除指定节点。
   - 若剔除后仍有剩余节点（如原为 `[node-a, node-b, node-c]`，移除 `[node-b]`），则更新为 `kubernetes.io/hostname In [node-a, node-c]`。
   - 若所有节点均被剔除且无其它节点亲和规则，自动将 `RequiredDuringSchedulingIgnoredDuringExecution` → `NodeAffinity` → `Affinity` 逐级收敛为 `nil`。

### 请求示例

#### 场景 1：仅移除指定节点（部分取消）

```bash
curl -X POST 'http://<host>:19090/api/k8s/deployment/affinity/remove' \
  -H 'Content-Type: application/json' \
  -d '{
    "cluster": "TST-1",
    "namespace": "default",
    "deployName": "order-service",
    "nodeNames": ["k8s-node-01"]
  }'
```

响应（200 OK，仍有剩余亲和节点 `k8s-node-02`）：

```json
{
  "msg": "Deployment order-service 节点亲和已更新",
  "message": "Deployment order-service affinity removed",
  "data": {
    "deploymentName": "order-service",
    "namespace": "default",
    "nodeNames": [
      "k8s-node-02"
    ]
  }
}
```

#### 场景 2：全量取消节点亲和（不传节点参数）

```bash
curl -X POST 'http://<host>:19090/api/k8s/deployment/affinity/remove' \
  -H 'Content-Type: application/json' \
  -d '{
    "cluster": "TST-1",
    "namespace": "default",
    "deployName": "order-service"
  }'
```

响应（200 OK，节点亲和已清空）：

```json
{
  "msg": "Deployment order-service 节点亲和已取消",
  "message": "Deployment order-service affinity removed",
  "data": {
    "deploymentName": "order-service",
    "namespace": "default",
    "nodeNames": []
  }
}
```

---

## 状态码汇总

| HTTP 状态码 | 触发场景 |
|---|---|
| `200 OK` | 查询、设置或取消成功 |
| `400 Bad Request` | 参数绑定失败、`deployName`/`namespace` 为空、设置亲和时未提供有效节点、或目标节点不存在/已暂停调度/存在污点 |
| `404 Not Found` | 目标 Deployment 在指定命名空间下不存在 |
| `500 Internal Server Error` | 集群连接获取失败或 K8s API 调用异常 |

---

## 实现与测试索引

- **路由定义**：`controller/router.go`
- **控制器层**：`controller/deployment.go`（`GetNodes`、`SetDeploymentNode`、`RemoveDeploymentAffinity`、`bindDeploymentAffinityReq`）
- **服务层**：`service/deployment.go`（`GetSchedulableNodes`、`SetDeploymentNodeAffinity`、`RemoveDeploymentNodeAffinity`、`AffinityValidationError`）
- **单元测试**：`service/deployment_test.go`
  ```bash
  go test -v ./service/... -run "TestGetSchedulableNodes|TestSetDeploymentNodeAffinity|TestRemoveDeploymentNodeAffinity"
  ```

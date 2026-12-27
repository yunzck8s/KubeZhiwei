# 主机磁盘分区使用量查询接口（数据源：VictoriaMetrics / Prometheus）

## 变更说明

原 `GET /api/k8s/vm/getdisk` 仅返回磁盘写等待耗时（Disk Wait Time）Top 5 的文本数组 `[]string`。现已调整为返回**全部主机（或指定 IP 主机）各真实磁盘分区的使用量明细**，采用按主机分组的结构化 JSON。

- 控制器实现：`controller/vm.go`（`Vm.GetDiskUsage`）
- 服务层实现：`service/vm.go`（`service.GetDiskUsage`）
- 路由注册：`controller/router.go`
- 前端封装：`web/src/api/k8s.ts`（`getDiskUsage`）

---

## 接口定义

```text
GET /api/k8s/vm/getdisk
```

### 鉴权方式

本接口挂载在 `/api/k8s/` 下，受全局 `middle.TokenAuth()` 保护（参见 [`api-auth-integration.md`](api-auth-integration.md)）：

- **HA 模式（推荐）**：通过请求头携带具备 `monitor.observability.read` 权限的 PAT 或 Session Token：`Authorization: Bearer kubea_pat_...`；不可使用旧静态 `KUBEA_ADMIN_TOKEN`（HA 模式下返回 `401`），且 `?token=` 仅接受 `KUBEA_BREAKGLASS_TOKEN`。
- **无数据库单机兼容模式（`HARuntime == nil`）**：支持 `AdminToken` / `ReadonlyToken()`（请求头或 `?token=`）。
- 未携带、令牌无效或缺少 `monitor.observability.read` 权限分别返回 `401` / `403`。

### 请求参数（Query）

| 参数 | 类型 | 必填 | 说明 |
|---|---|---|---|
| `ip` | `string` | 否 | 按主机真实 IP 精确过滤（自动去除首尾空白）。缺省或为空时返回全部主机。 |
| `cluster` | `string` | 否 | 兼容保留参数，接口内部接收但忽略（保持与其他 `/api/k8s/vm/*` 接口一致）。 |
| `namespace` | `string` | 否 | 兼容保留参数，接口内部接收但忽略。 |

> **主机 IP 提取规则**：外部主机在采集侧通常将 `instance` 设为可读主机名，真实 IP 打在 `host_ip` 标签上；集群内节点的 `instance` 通常为 `<IP>:9100`。接口优先读取 `host_ip` 标签，缺失时取 `instance` 冒号前的 IP 段。

---

## 响应结构

遵循平台统一响应信封 `{"msg": "...", "data": ...}`。

### 顶层 `data` 字段（`DiskUsageResponse`）

| 字段 | 类型 | 说明 |
|---|---|---|
| `totalHosts` | `number` | 返回的主机总数（无有效分区的节点不计入）。 |
| `totalPartitions` | `number` | 返回的磁盘分区总条数（所有主机 `partitions` 长度之和）。 |
| `hosts` | `HostDiskUsage[]` | 主机列表，按 `ip` 升序排列（相同 IP 按 `instance` 升序）。无匹配结果时返回空数组 `[]`（绝不为 `null`）。 |

### 主机对象（`HostDiskUsage`）

| 字段 | 类型 | 说明 |
|---|---|---|
| `ip` | `string` | 主机真实 IP（优先取指标 `host_ip` 标签，回退取 `instance` 端口前部分）。 |
| `instance` | `string` | 监控目标原始 `instance` 标签（如 `10.0.0.11:9100` 或 `mysql-prod-01`）。 |
| `maxUsagePercent` | `number` | 该主机所有真实分区中的最高使用率（百分比，保留 2 位小数）。 |
| `partitions` | `DiskPartitionUsage[]` | 该主机的真实磁盘分区列表，按 `usagePercent` 降序排列（使用率相同时按 `mountpoint` 升序）。 |

### 分区对象（`DiskPartitionUsage`）

| 字段 | 类型 | 说明 |
|---|---|---|
| `mountpoint` | `string` | 挂载点路径，如 `/`、`/data`、`/boot`。 |
| `device` | `string` | 块设备或逻辑卷名称，如 `/dev/vda1`、`/dev/mapper/centos-root`。 |
| `fstype` | `string` | 文件系统类型，如 `ext4`、`xfs`、`vfat`。 |
| `totalBytes` | `number` | 分区总容量（字节，四舍五入为整数）。 |
| `usedBytes` | `number` | 分区已用容量（字节，`totalBytes - availBytes`）。 |
| `availBytes` | `number` | 分区当前可用容量（字节，取自 `node_filesystem_avail_bytes` 并钳制在 `[0, totalBytes]`）。 |
| `totalGB` | `number` | 分区总容量（GiB，`totalBytes / 1024^3`，保留 2 位小数）。 |
| `usedGB` | `number` | 分区已用容量（GiB，`usedBytes / 1024^3`，保留 2 位小数）。 |
| `availGB` | `number` | 分区可用容量（GiB，`availBytes / 1024^3`，保留 2 位小数）。 |
| `usagePercent` | `number` | 分区使用率百分比（`usedBytes / totalBytes * 100`，保留 2 位小数）。 |

---

## 统计口径与过滤规则

1. **数据源与跨集群兼容**：单次 instant query（`/api/v1/query`）拉取 `node_filesystem_size_bytes` 与 `node_filesystem_avail_bytes`，同时兼容原生 Prometheus 与 VictoriaMetrics（由 `MetricsBackendResolver` 自动探测或环境变量 `VMSELECT_ENDPOINT` / `METRICS_BACKEND_FORCE` 覆盖）。
2. **自动排除虚拟文件系统**：排除 `tmpfs`、`devtmpfs`、`ramfs`、`overlay`、`squashfs`、`nsfs`、`proc`、`sysfs`、`cgroup`、`cgroup2`、`autofs`、`mqueue`、`hugetlbfs`、`debugfs`、`tracefs`、`securityfs`、`pstore`、`efivarfs`、`bpf`、`configfs`、`fusectl`、`rpc_pipefs`、`iso9660`、`udf`、`shm`、`fuse.lxcfs`、`fuse.gvfsd-fuse`。
3. **自动排除系统与容器运行时挂载**：排除 `/dev`、`/proc`、`/sys`、`/run`、`/var/lib/docker`、`/var/lib/kubelet`、`/var/lib/containerd`、`/var/lib/rancher` 及其子路径，以及 `/etc/hosts`、`/etc/hostname`、`/etc/resolv.conf`（按目录边界匹配，不会误伤 `/devops`、`/var/lib/mysql`、`/rundata` 等真实业务目录）。
4. **重复与异常序列处理**：按 `(ip, mountpoint)` 合并容量与可用空间指标（自动对 `vmagent_ha` 双副本去重）；跳过 `totalBytes <= 0`、缺少可用量指标或值为 `NaN`/`Inf` 的异常序列。
5. **容量换算**：`totalGB`/`usedGB`/`availGB` 按二进制 GiB（`1 GiB = 1024^3 = 1,073,741,824` 字节）换算。

---

## 请求与响应示例

### 1. 查询全部主机磁盘分区使用量

```bash
curl -H "Authorization: Bearer <YOUR_TOKEN>" \
  "http://<host>:19090/api/k8s/vm/getdisk"
```

```json
{
  "msg": "成功",
  "data": {
    "totalHosts": 2,
    "totalPartitions": 3,
    "hosts": [
      {
        "ip": "10.0.0.12",
        "instance": "mysql-prod-01",
        "maxUsagePercent": 75,
        "partitions": [
          {
            "mountpoint": "/data",
            "device": "/dev/sdb1",
            "fstype": "xfs",
            "totalBytes": 214748364800,
            "usedBytes": 161061273600,
            "availBytes": 53687091200,
            "totalGB": 200,
            "usedGB": 150,
            "availGB": 50,
            "usagePercent": 75
          }
        ]
      },
      {
        "ip": "10.0.0.11",
        "instance": "10.0.0.11:9100",
        "maxUsagePercent": 80,
        "partitions": [
          {
            "mountpoint": "/data",
            "device": "/dev/vdb1",
            "fstype": "xfs",
            "totalBytes": 214748364800,
            "usedBytes": 171798691840,
            "availBytes": 42949672960,
            "totalGB": 200,
            "usedGB": 160,
            "availGB": 40,
            "usagePercent": 80
          },
          {
            "mountpoint": "/",
            "device": "/dev/vda1",
            "fstype": "ext4",
            "totalBytes": 107374182400,
            "usedBytes": 64424509440,
            "availBytes": 42949672960,
            "totalGB": 100,
            "usedGB": 60,
            "availGB": 40,
            "usagePercent": 60
          }
        ]
      }
    ]
  }
}
```

### 2. 查询指定 IP 主机的磁盘分区使用量

```bash
curl -H "Authorization: Bearer <YOUR_TOKEN>" \
  "http://<host>:19090/api/k8s/vm/getdisk?ip=10.0.0.12"
```

### 3. 无匹配主机时（如指定 IP 无指标）

```json
{
  "msg": "成功",
  "data": {
    "totalHosts": 0,
    "totalPartitions": 0,
    "hosts": []
  }
}
```

---

## 错误响应

| HTTP 状态码 | 响应示例 | 常见原因 |
|---|---|---|
| `401` | `{"msg":"未登录或登录已失效","data":null}` | 缺少、携带无效 Token 或 HA 模式下仍使用旧静态 `KUBEA_ADMIN_TOKEN` |
| `403` | `{"msg":"无权访问该资源或执行此操作","data":null}` | 账号缺少 `monitor.observability.read` 权限（或未关闭 `must_change_password`） |
| `500` | `{"msg":"disk usage query failed: ...","data":null}` | 指标后端不可达、探测失败或上游返回非 200 |

---
name: node-host-troubleshooting
description: K8s 节点异常（NotReady / DiskPressure / MemoryPressure / PIDPressure）与纳管物理机/虚拟机排障手册
---

## Goal

定位 K8s 节点或平台纳管宿主机的硬件水位、磁盘/Inode 耗尽、内核 OOM、网络/DNS 抖动或 kubelet/containerd/系统服务故障。

## Workflow

1. **节点状态与集群指标总览**：
   - 调用 `get_node_metrics` 获取全集群节点 CPU/内存实时用量与容量占比。
   - 调用 `get_k8s_resource(kind="node", name=...)` 检查节点 `conditions`（`Ready`、`DiskPressure`、`MemoryPressure`、`PIDPressure`、`NetworkUnavailable`）与 `taints`（核查是否存在主动节点退役污点 `kubea.io/retired=true:NoSchedule` 或 `node.kubernetes.io/unschedulable`）。
   - 调用 `get_events` 检索节点级事件（`NodeNotReady`、`EvictionThresholdMet`、`SystemOOM`、`ImageGCFailed`）。
2. **联动零明文纳管主机资产（优先于索要密码）**：
   - **始终先调用** `list_hosts`（按 `keyword` 匹配 K8s 节点名或 IP）获取最新纳管主机清单与连通指纹，切勿复用早先缓存。
   - 对目标主机调用 `probe_host` 刷新实时 SSH 连通性、CPU、内存、根分区磁盘水位与 Uptime。
   - 用 `query_metrics` 查看 `node_cpu_seconds_total`、`node_memory_MemAvailable_bytes`、`node_filesystem_avail_bytes`、`node_disk_io_time_seconds_total` 的时间序列拐点，确认突发还是长期累积。
3. **按运行权限阶梯下钻宿主机现场**：
   - **具备 `host_file_read` 权限（交互式运维）**：优先使用只读 `host_file_read` 读取 `/var/log/messages`、`/var/log/syslog`、`/etc/kubernetes/kubelet.conf`（仅排障参考）或中间件日志尾部；确实需要进程/内核状态时再发起只读 `host_exec`（如 `df -hi`、`free -m`、`systemctl status kubelet containerd`、`dmesg -T | tail -n 50`、`ss -s`），高危命令会弹给用户审批。
   - **无人值守分诊模式（禁用 `host_file_read` / `host_exec`）**：严禁编造宿主机命令输出；在报告「受限未验证」中精确列出进入深入追问后建议执行的只读命令（如 `df -h && df -i`、`journalctl -u kubelet -n 100 --no-pager`、`dmesg -T | grep -i oom`）。

## Synthesize Findings

- 明确区分：**基础设施单机故障**（磁盘满、Inode 耗尽、SSH 失联、systemd 服务崩溃）、**主动运维态**（节点带有 `kubea.io/retired=true` 退役污点）、还是 **业务负载突增打爆节点**（结合 `get_pod_metrics` 找出 Top 消耗 Pod）。
- 严格区分「已确认事实」「推断」「受限未验证」。

## Recommended Remediation Steps

- **磁盘/Inode 告急**：先定位大日志/孤儿镜像目录并安全清理，避免直接硬删运行中容器数据卷；长期建议配置日志轮转与独立数据盘。
- **节点真实失联或内核故障**：建议先对节点执行隔离（cordon）防止新 Pod 调度，再排查宿主机网络/kubelet；不要对有本地 PV 的节点盲目强制驱逐。
- **严禁**在分诊阶段对节点级问题触发业务 Pod 重建/扩容自愈。

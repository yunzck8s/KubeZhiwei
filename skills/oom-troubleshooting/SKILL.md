---
name: oom-troubleshooting
description: Pod OOMKilled / Java 服务内存溢出排查手册（事件与 Pod 状态 → 堆内外曲线 → 崩溃前日志与隔离 OOM Dump）
---

## Goal

定位 Pod `OOMKilled`（Exit Code `137`）或内存持续逼近上限的根因：区分 `limits` 配额不足、JVM 堆内/堆外参数倒挂、代码内存泄漏，还是业务流量/大报文突增。

## Workflow

1. **确认 OOM 事实与隔离取证状态**：
   - 用 `get_events` 检索命名空间内 `OOMKilled` / `Evicted` / `Killing` 事件。
   - 用 `get_pod_detail` 检查涉事 Pod：容器及 Native Sidecar（`isSidecar=true`）的 `restartCount`、`lastTerminated.reason`、`lastTerminated.exitCode`、`lastTerminated.finished` 与 `resources.requests/limits`。
   - 检查是否存在带 `kubea.io/oom-dump=quarantined` 标签的隔离取证 Pod（用 `get_k8s_resource(kind="pod", label_selector="kubea.io/oom-dump=quarantined")`）：KubeZhiwei 自动抓包通过隔离 Pod 执行 `jmap`，**严禁删除隔离取证 Pod**。

2. **对比同负载与历史趋势**：
   - 用 `get_pod_metrics` 对比同命名空间其他副本当前内存水位，判断是个例异常还是全体高水位。
   - 用 `query_metrics` 查询区间曲线（如 `container_memory_working_set_bytes{namespace="<ns>",pod=~"<prefix>.*"}` 与 `kube_pod_container_resource_limits{resource="memory"}`），区分「单调爬坡（泄漏）」与「瞬间尖峰（大查询/导出/突发流量）」。

3. **读取崩溃前瞬时日志与容器启动参数**：
   - 优先调用 `get_pod_logs_k8s(namespace, pod, previous=true, tail_lines=150)` 直接抓取上一次被内核杀死前的最后输出（当 Loki/VictoriaLogs 延迟或无采集时仍可靠）。
   - 同步用 `query_logs` 以 `lastTerminated.finished` 为结束时间前推 15 分钟检索 `OutOfMemoryError|GC overhead|Direct buffer|Metaspace|heap|oom-killer`。
   - 用 `get_k8s_resource(kind="deployment", name=...)` 核对 `JAVA_OPTS` / `JAVA_TOOL_OPTIONS` 中的 `-Xmx`、`-XX:MaxRAMPercentage`、`-XX:MaxDirectMemorySize` 与容器 `memory limit` 是否匹配（常见陷阱：`-Xmx` + 堆外 DirectMemory/Metaspace/线程栈总和超出 cgroup limit，Java 未抛 `OutOfMemoryError` 即被内核 cgroup OOMKill）。

4. **检查自动 Heap Dump 记录与宿主机级 OOM**：
   - 若为 Java 服务，调用 `list_oom_dumps` 检查是否已触发自动/手动 dump（KubeZhiwei 按 Deployment 设有 24h 空窗期）。工具出于安全脱敏不返回下载 URL，报告中仅给出 `object_name`、时间与 Pod，并引导用户前往控制台「诊断（`/diagnosis`）」页下载分析。
   - 若指标显示容器内内存正常但节点级发生 OOM Kill，通过 `Skill` 加载 `node-host-troubleshooting` 核查节点 `MemoryPressure` 与宿主机 `dmesg`。

## Synthesize Findings

- 明确归类根因：
  - **配额或 JVM 参数倒挂**：稳态需求大于 `limits` 或 `-Xmx` 占满 `limit` 未给堆外留余量；
  - **内存泄漏**：`working_set` 呈锯齿不回落单调上升，或有 GC overhead / heap dump 线索；
  - **突发流量/大对象**：内存尖峰与请求量或定时大任务时间点精确重合。
- 每条结论标注工具来源，严格区分「已确认事实」、「推断」与「受限未验证」。

## Recommended Remediation Steps

- **JVM 参数/配额倒挂**：先调整 `-XX:MaxRAMPercentage`（如 65%~75%）或留足堆外余量并适当调高 `limits.memory`（给出实测峰值与建议值）。
- **疑似内存泄漏**：可先通过控制台平滑滚动重启临时止血，并引导前往「诊断（`/diagnosis`）」页下载对应 `object_name` 的 `.hprof` 交研发分析堆栈。
- **流量/批量任务尖峰**：建议限制单次导出分页大小或增加无状态副本数。
- 严禁对隔离取证 Pod 执行 `remediate_delete_pod`；对频繁 OOM 的服务优先治本而非盲目循环删 Pod。

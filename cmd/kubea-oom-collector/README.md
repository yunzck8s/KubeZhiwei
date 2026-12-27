# JVM 原生堆文件采集

从仓库根目录单独构建 Linux 采集镜像，镜像仅含静态二进制。采集容器不需要 Kubernetes API 权限或对象存储密钥。

```sh
docker build -f cmd/kubea-oom-collector/Dockerfile -t registry.example.com/kubea-oom-collector:v1 .
```

控制面默认关闭原生注入，保留普通 Hook 和 jmap。需要先升级所有 KubeZhiwei 副本，再配置现有 Chart 的 `server.extraEnv`。下例仅适用于小型测试 JVM，请合并已有环境变量和目标命名空间。

```yaml
server:
  extraEnv:
    - name: KUBEA_OOM_NATIVE_TARGETS
      value: "kubea-oom-lab/oom-lab-a/java"
    - name: KUBEA_OOM_COLLECTOR_IMAGE
      value: "registry.example.com/kubea-oom-collector:v1"
    - name: KUBEA_OOM_NATIVE_DISK
      value: "256Mi"
    - name: KUBEA_OOM_NATIVE_PROBE_SECONDS
      value: "60"
    - name: KUBEA_OOM_STAGING_LIMIT
      value: "16Gi"
```

- 需启用 Hook 或 hybrid 模式和准入 Webhook。命名空间还须包含在 `features.oomAutoDump.query.targetNamespaces`。按命名空间、app 标签、业务容器名精确匹配，多个目标以逗号分隔。每个应用只选一个容器。确认镜像为兼容的 HotSpot，并检查启动脚本和外部环境是否覆盖 JVM 参数。
- 仅处理新建的 Linux Pod。常规模式下 JVM 应使用在模板中明确声明的非 root UID，采集容器使用同一 UID 读取 0600 文件。已有自定义 JVM 参数、同名容器和路径冲突时查看 Webhook 跳过日志。校验注解 `kubea.io/oom-native`、`JAVA_TOOL_OPTIONS`、挂载和探针实际生效。
- 业务容器将堆写入磁盘 emptyDir 的 `/kubea-oom/heap.hprof`。采集器先将打开的文件改名为 `writing.hprof`，为下一轮 JVM 腾出固定路径，再调用已有 OOM Hook。通过 HPROF 结构检查后文件成为 `ready.hprof`。KubeZhiwei 按 Pod UID、目标容器和卷内文件标识校验来源。业务容器重启后仍可读取完整文件。整个 Pod 删除、节点丢失、JVM 被强杀且未完成写盘时不保证恢复。采集器仅处理专用目录，优先保存第一份完整文件，超过 45 分钟未更新的遗留文件会被回收。
- JVM 先写盘后执行回调。24 小时空窗和失败冷却限制平台采集，无法阻止 JVM 生成文件。按最大堆文件、同时发生 OOM 的 Pod 数、节点可用临时存储和替补副本余量核定容量。磁盘配置同时作为卷上限和采集容器临时存储请求及限额。KubeZhiwei 每个副本同时暂存一个文件，暂存预算默认 16Gi，不得超过服务端 /tmp 卷容量，并为其他功能留余量。
- 探针保护只会增加指定容器 TCP 存活探针的 failureThreshold。按写盘耗时加余量选择 0–600 秒，0 表示不调整。普通卡死恢复也会变慢，须单独验证。就绪和启动探针保持原样。
- 上传前校验堆文件结构，上传后核对对象大小。失败在任务预算内退避 10、30、60 秒。诊断信息通过 Dump 记录查看，禁止将堆文件、密钥或原始 stderr 放入普通工单。
- 回退时先清空目标列表，确认既有任务已收尾，再按业务窗口滚动替换注入过的 Pod。旧 Pod 不会自动移除采集容器和 JVM 参数。最后再回退兼容的控制面。


## 已核实为 root 的旧版业务

仅在确认目标镜像默认以 UID 0 运行且命名空间允许受限 root 容器时使用。此模式不修改业务容器的运行身份。未声明 UID 时，准入阶段不能获知镜像实际用户，白名单代表运营方已核实镜像。务必限制该命名空间和镜像仓库的写入权限。

将常规示例中的 KUBEA_OOM_NATIVE_TARGETS 换成如下独立配置，保留采集器镜像、磁盘、探针配置。逗号分隔多个目标，不能在两类名单中重复使用同一 namespace/app。

```yaml
- name: KUBEA_OOM_NATIVE_ROOT_TARGETS
  value: "kubea-oom-lab/legacy-app/java=registry.example.com/apps/legacy-app:1.0.0.10"
```

等号右侧是旧版完整镜像名。仅对同仓库且四段十进制版本号严格大于基准的 Pod 注入。基准、较早版本、带前导零、非数字标签和摘要引用均保留原有 Hook 路径。配置格式错误时关闭原生注入并记录告警。只在创建 Pod 时判定，扩容和故障替补也按相同规则执行。回退到基准后新 Pod 不再注入，已运行 Pod 不变。

采集器以 UID 0、GID 65532 运行，禁止提权，丢弃所有 capabilities，根文件系统只读，启用 RuntimeDefault seccomp。不会为其复制业务挂载、凭据或 ServiceAccount 投射卷。默认会以单独的只读空卷占用采集器令牌路径，避免准入链补挂 ServiceAccount。显式关闭令牌自动挂载时只使用采集卷。检查最终 Pod，其他准入插件可能额外修改挂载。显式非 root 身份、共享进程空间、宿主 PID/IPC 与此模式不兼容。禁止在生产主动制造 OOM。

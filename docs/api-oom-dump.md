# 内存诊断记录

使用 Bearer Token，调用方须有目标集群、命名空间的 `oom.read`。受限用户看不到未归属集群的历史记录。只有具备 `oom.download` 且非只读的账号可能收到已完成任务的下载链接。

| GET 路径 | 查询参数 | 成功响应 data |
| --- | --- | --- |
| `/api/k8s/dump/records` | 可选 cluster、namespace、service_name | DumpRecord 数组 |
| `/api/k8s/dump/status` | 必填 dump_id，可选 cluster | 单个 DumpRecord |

成功响应保留 code、msg 和 data。状态查询缺少 ID 返回 400，记录不存在返回 404，集群不匹配或越权返回 403。

失败记录的 `error_message` 为固定安全摘要。旧记录在读取时分类，无需迁移。客户端应兼容旧版本缺少以下字段的情况，避免展示原始 stderr、命令与预签名链接。

- `failure_stage` 表示失败阶段，取值见 OpenAPI。attach 表示 JVM 连接，jmap 表示堆文件生成，native 表示原生写盘，validation 表示文件校验。
- `failure_code` 表示失败类型。attach_unresponsive 表示目标进程未及时响应 Attach，killed_137 表示进程被强制终止，仅凭退出码无法断定 OOMKill。timeout 表示超时，owner_lost 表示执行副本失联，cancelled 表示取消。disk_full 表示磁盘或暂存预算不足，incomplete 表示堆文件不完整，source_changed 表示容器重启或文件丢失，pod_terminating 表示 Pod 正在终止或已替换。其他已知阶段使用阶段名加 `_failed`。未知错误返回 unknown，可用 id 查询受控日志。
- 非失败任务不返回上述两个字段，error_message 为空。失败记录的 download_url 为空。

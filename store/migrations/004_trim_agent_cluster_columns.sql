-- 004_trim_agent_cluster_columns.sql: 清洗历史告警分诊报告与 AI 会话表中的集群/命名空间首尾空白，确保 SQL 白名单与详情授权判定一致

UPDATE agent_alert_reports
SET cluster = BTRIM(cluster), namespace = BTRIM(namespace)
WHERE cluster <> BTRIM(cluster) OR namespace <> BTRIM(namespace);

UPDATE agent_sessions
SET source_cluster = BTRIM(source_cluster), source_namespace = BTRIM(source_namespace)
WHERE source_cluster <> BTRIM(source_cluster) OR source_namespace <> BTRIM(source_namespace);

-- Nginx 访问日志分钟级预聚（SLA 看板与告警评估统一数据源，v3 口径）
--
-- 由 kubea 启动时自动执行（service.ClickHouseService.EnsureNginxAggSchema），
-- 若检测到旧版表结构（缺少 responsetime_sum 或旧版未含 302 等 3xx 成功口径物化视图），会自动平滑重建并回填。
-- 此文件作为 DDL 的权威参考与人工运维入口，语句全部幂等（IF NOT EXISTS）。
--
-- 设计口径：
-- 1. AggregatingMergeTree 按 (domain, path, minute) 聚合：
--    - total_requests / success_requests 用 SimpleAggregateFunction(sum, UInt64)
--    - responsetime_sum 用 SimpleAggregateFunction(sum, Float64) 支撑任意时间窗精确平均延迟（sum / total）
--    - responsetime_state 用 quantilesState(0.50, 0.75, 0.95, 0.99) 支撑接口级与微服务级 quantilesMerge
-- 2. 请求成功率口径：HTTP 2xx（200~299）及标准重定向/缓存协商 3xx（301/302/303/304/307/308）计入 success_requests，其余状态码（含 4xx/5xx）均计入错误率。
-- 3. WebSocket 过滤：物化视图与历史回填默认排除 status = 101 及默认 WS 路径（/ws、*/ws/*、*/websocket*、/socket.io/*）；
--    前端在线增补的自定义 WebSocket 路径规则在查询层实时叠加过滤。
-- 4. TTL 35 天：覆盖 30 天 SLO 错误预算账本与跨天基线对比。

CREATE TABLE IF NOT EXISTS nginxlogs.nginx_access_agg_1m
(
    minute             DateTime,
    domain             String,
    path               String,
    total_requests     SimpleAggregateFunction(sum, UInt64),
    success_requests   SimpleAggregateFunction(sum, UInt64),
    responsetime_sum   SimpleAggregateFunction(sum, Float64),
    responsetime_state AggregateFunction(quantiles(0.50, 0.75, 0.95, 0.99), Float32)
)
ENGINE = AggregatingMergeTree()
PARTITION BY toYYYYMMDD(minute)
ORDER BY (domain, path, minute)
TTL minute + toIntervalDay(35);

CREATE MATERIALIZED VIEW IF NOT EXISTS nginxlogs.nginx_access_agg_1m_mv
TO nginxlogs.nginx_access_agg_1m
AS
SELECT
    toStartOfMinute(timestamp)                                           AS minute,
    domain,
    path,
    toUInt64(count())                                                    AS total_requests,
    toUInt64(countIf((status >= 200 AND status < 300) OR status IN (301, 302, 303, 304, 307, 308))) AS success_requests,
    sum(toFloat64(responsetime))                                         AS responsetime_sum,
    quantilesState(0.50, 0.75, 0.95, 0.99)(responsetime)                 AS responsetime_state
FROM nginxlogs.nginx_access
WHERE status != 101
  AND lower(path) != '/ws'
  AND lower(path) NOT LIKE '%/ws/%'
  AND lower(path) NOT LIKE '%/websocket%'
  AND lower(path) NOT LIKE '/socket.io/%'
GROUP BY minute, domain, path;

-- 历史回填示例（人工重跑前请先 TRUNCATE TABLE nginxlogs.nginx_access_agg_1m 防止重复累加）：
-- INSERT INTO nginxlogs.nginx_access_agg_1m
-- SELECT
--     toStartOfMinute(timestamp)                                           AS minute,
--     domain,
--     path,
--     toUInt64(count())                                                    AS total_requests,
--     toUInt64(countIf((status >= 200 AND status < 300) OR status IN (301, 302, 303, 304, 307, 308))) AS success_requests,
--     sum(toFloat64(responsetime))                                         AS responsetime_sum,
--     quantilesState(0.50, 0.75, 0.95, 0.99)(responsetime)                 AS responsetime_state
-- FROM nginxlogs.nginx_access
-- WHERE timestamp >= now() - INTERVAL 30 DAY
--   AND timestamp < toStartOfMinute(now()) - INTERVAL 2 MINUTE
--   AND status != 101
--   AND lower(path) != '/ws'
--   AND lower(path) NOT LIKE '%/ws/%'
--   AND lower(path) NOT LIKE '%/websocket%'
--   AND lower(path) NOT LIKE '/socket.io/%'
-- GROUP BY minute, domain, path;

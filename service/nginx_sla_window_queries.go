package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// SLAWindowStatusDetails 保存单个评估窗内按状态码聚合的错误与慢取消明细。
type SLAWindowStatusDetails struct {
	Total499      uint64
	Slow499       uint64
	Total5xx      uint64
	Total4xx      uint64 // 400..498（不含 499）
	Total4xxNo404 uint64 // 400..498 且不含 404
	StatusCounts  map[int]uint64
}

// InterfaceSLAWindow 单接口（domain + path）在当前评估窗与基线窗的合并指标快照。
type InterfaceSLAWindow struct {
	Domain        string
	Path          string
	CurTotal      uint64
	CurSuccess    uint64
	CurP95        float64
	BaseTotal     uint64
	BaseP95       float64
	StatusDetails SLAWindowStatusDetails
}

// ServiceSLAWindow 单微服务在当前评估窗与基线窗跨入口聚合后的合并指标快照。
type ServiceSLAWindow struct {
	Service       string
	Entrances     []string
	CurTotal      uint64
	CurSuccess    uint64
	CurP95        float64
	BaseTotal     uint64
	BaseP95       float64
	StatusDetails SLAWindowStatusDetails
}

func firstSanitizedQuantile(qs []float64) float64 {
	if len(qs) == 0 {
		return 0
	}
	return sanitizeFloat(qs[0])
}

func mergeSLAStatusCounts(dst *SLAWindowStatusDetails, src SLAWindowStatusDetails) {
	dst.Total499 += src.Total499
	dst.Slow499 += src.Slow499
	dst.Total5xx += src.Total5xx
	dst.Total4xx += src.Total4xx
	dst.Total4xxNo404 += src.Total4xxNo404
	if len(src.StatusCounts) == 0 {
		return
	}
	if dst.StatusCounts == nil {
		dst.StatusCounts = make(map[int]uint64, len(src.StatusCounts))
	}
	for st, cnt := range src.StatusCounts {
		dst.StatusCounts[st] += cnt
	}
}

// attachSLAWindowStatusDetails 将状态码明细挂载到接口窗口，并按服务归属聚合到服务窗口（跳过静态/噪声路径以防 404 污染服务 4xx）。
func attachSLAWindowStatusDetails(
	ifaces map[string]*InterfaceSLAWindow,
	services map[string]*ServiceSLAWindow,
	pathToService map[string]string,
	details map[string]SLAWindowStatusDetails,
) {
	for key, iface := range ifaces {
		if iface == nil {
			continue
		}
		detail, ok := details[key]
		if !ok {
			continue
		}
		iface.StatusDetails = detail
		if IsStaticOrNoisePath(iface.Path) {
			continue
		}
		svc := pathToService[iface.Path]
		if svc == "" || services[svc] == nil {
			continue
		}
		mergeSLAStatusCounts(&services[svc].StatusDetails, detail)
	}
}

// GetInterfaceSLAWindows 单次扫描预聚表查询各接口在当前窗 [curStart, end) 与基线窗 [longStart, curStart) 的合并指标。
func (c *ClickHouseService) GetInterfaceSLAWindows(
	ctx context.Context,
	longStart, curStart, end time.Time,
	settings MonitorSLASettings,
) (map[string]*InterfaceSLAWindow, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	queryCtx, cancel := ensureBoundedSLAContext(ctx, 20*time.Second)
	defer cancel()

	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	allowClause, allowArgs := c.buildDomainAllowlistSQL()

	query := `
		SELECT
			domain,
			path,
			sumIf(total_requests, minute >= ? AND minute < ?)   AS cur_total,
			sumIf(success_requests, minute >= ? AND minute < ?) AS cur_success,
			quantilesMergeIf(0.95)(responsetime_state, minute >= ? AND minute < ?) AS cur_qs,
			sumIf(total_requests, minute >= ? AND minute < ?)   AS base_total,
			quantilesMergeIf(0.95)(responsetime_state, minute >= ? AND minute < ?) AS base_qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ? AND path != ''` + allowClause + wsClause + `
		GROUP BY domain, path
		HAVING cur_total > 0
	`
	args := make([]interface{}, 0, 12+len(allowArgs)+len(wsArgs))
	args = append(args,
		curStart, end,
		curStart, end,
		curStart, end,
		longStart, curStart,
		longStart, curStart,
		longStart, end,
	)
	args = append(args, allowArgs...)
	args = append(args, wsArgs...)

	rows, err := c.conn.Query(queryCtx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询接口合并窗口 SLA 指标失败: %w", err)
	}
	defer rows.Close()

	out := make(map[string]*InterfaceSLAWindow)
	for rows.Next() {
		var (
			domain, path string
			curTotal     uint64
			curSuccess   uint64
			curQs        []float64
			baseTotal    uint64
			baseQs       []float64
		)
		if err := rows.Scan(&domain, &path, &curTotal, &curSuccess, &curQs, &baseTotal, &baseQs); err != nil {
			return nil, fmt.Errorf("扫描接口合并窗口 SLA 指标失败: %w", err)
		}
		out[interfaceKey(domain, path)] = &InterfaceSLAWindow{
			Domain:     domain,
			Path:       path,
			CurTotal:   curTotal,
			CurSuccess: curSuccess,
			CurP95:     firstSanitizedQuantile(curQs),
			BaseTotal:  baseTotal,
			BaseP95:    firstSanitizedQuantile(baseQs),
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取接口合并窗口 SLA 指标失败: %w", err)
	}
	return out, nil
}

// GetSLAWindowStatusDetails 仅扫描当前评估窗 [curStart, end) 内的原始日志 status >= 400 分布与慢 499 计数。
func (c *ClickHouseService) GetSLAWindowStatusDetails(
	ctx context.Context,
	curStart, end time.Time,
	settings MonitorSLASettings,
) (map[string]SLAWindowStatusDetails, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	queryCtx, cancel := ensureBoundedSLAContext(ctx, 20*time.Second)
	defer cancel()

	slowMinSec := settings.SlowCancelMinSeconds
	if slowMinSec <= 0 {
		slowMinSec = 3.0
	}
	allowClause, allowArgs := c.buildDomainAllowlistSQL()
	wsClause, wsArgs := settings.BuildExcludeSQL("path", true)

	query := `
		SELECT
			domain,
			path,
			status,
			count() AS requests,
			countIf(status = 499 AND responsetime >= ?) AS slow_cancelled
		FROM nginxlogs.nginx_access
		WHERE timestamp >= ? AND timestamp < ? AND path != ''
			AND status >= 400` + allowClause + wsClause + `
		GROUP BY domain, path, status
		ORDER BY domain, path, status
	`
	args := make([]interface{}, 0, 3+len(allowArgs)+len(wsArgs))
	args = append(args, slowMinSec, curStart, end)
	args = append(args, allowArgs...)
	args = append(args, wsArgs...)

	rows, err := c.conn.Query(queryCtx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("查询 SLA 窗口状态码明细失败: %w", err)
	}
	defer rows.Close()

	out := make(map[string]SLAWindowStatusDetails)
	for rows.Next() {
		var (
			domain, path string
			status       int32
			requests     uint64
			slow         uint64
		)
		if err := rows.Scan(&domain, &path, &status, &requests, &slow); err != nil {
			return nil, fmt.Errorf("扫描 SLA 窗口状态码明细失败: %w", err)
		}
		key := interfaceKey(domain, path)
		detail := out[key]
		if detail.StatusCounts == nil {
			detail.StatusCounts = make(map[int]uint64)
		}
		st := int(status)
		detail.StatusCounts[st] += requests
		switch {
		case st == 499:
			detail.Total499 += requests
			detail.Slow499 += slow
		case st >= 500 && st < 600:
			detail.Total5xx += requests
		case st >= 400 && st < 500:
			detail.Total4xx += requests
			if st != 404 {
				detail.Total4xxNo404 += requests
			}
		}
		out[key] = detail
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("读取 SLA 窗口状态码明细失败: %w", err)
	}
	return out, nil
}

// GetServiceSLAWindows 在 ClickHouse 侧按微服务批量聚合当前窗与基线窗指标（P95 排除 latency_exempt_paths）。
func (c *ClickHouseService) GetServiceSLAWindows(
	ctx context.Context,
	longStart, curStart, end time.Time,
	pathToService map[string]string,
	settings MonitorSLASettings,
) (map[string]*ServiceSLAWindow, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	batches := partitionServicePathBatches(pathToService, maxPathsPerServiceBatch)
	if len(batches) == 0 {
		return map[string]*ServiceSLAWindow{}, nil
	}

	queryCtx, cancel := ensureBoundedSLAContext(ctx, 20*time.Second)
	defer cancel()

	exemptCond, exemptArgs := settings.BuildLatencyExemptCondSQL("path")
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	allowClause, allowArgs := c.buildDomainAllowlistSQL()
	qCtx := withLargeQueryCtx(queryCtx)

	query := `
		SELECT
			transform(path, ?, ?, '') AS service,
			sumIf(total_requests, minute >= ? AND minute < ?)   AS cur_total,
			sumIf(success_requests, minute >= ? AND minute < ?) AS cur_success,
			quantilesMergeIf(0.95)(responsetime_state, (minute >= ? AND minute < ?) AND ` + exemptCond + `) AS cur_qs,
			sumIf(total_requests, minute >= ? AND minute < ?)   AS base_total,
			quantilesMergeIf(0.95)(responsetime_state, (minute >= ? AND minute < ?) AND ` + exemptCond + `) AS base_qs,
			groupUniqArrayIf(domain, minute >= ? AND minute < ?) AS entrances
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ? AND path IN ?` + allowClause + wsClause + `
		GROUP BY service
		HAVING service != '' AND cur_total > 0
	`

	out := make(map[string]*ServiceSLAWindow)
	for _, batch := range batches {
		args := make([]interface{}, 0, 17+2*len(exemptArgs)+len(allowArgs)+len(wsArgs))
		args = append(args, batch.Paths, batch.Svcs,
			curStart, end,
			curStart, end,
			curStart, end,
		)
		args = append(args, exemptArgs...)
		args = append(args,
			longStart, curStart,
			longStart, curStart,
		)
		args = append(args, exemptArgs...)
		args = append(args,
			curStart, end,
			longStart, end, batch.Paths,
		)
		args = append(args, allowArgs...)
		args = append(args, wsArgs...)

		rows, err := c.conn.Query(qCtx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("查询服务合并窗口 SLA 指标失败: %w", err)
		}
		for rows.Next() {
			var (
				svc        string
				curTotal   uint64
				curSuccess uint64
				curQs      []float64
				baseTotal  uint64
				baseQs     []float64
				rawEntr    []string
			)
			if err := rows.Scan(&svc, &curTotal, &curSuccess, &curQs, &baseTotal, &baseQs, &rawEntr); err != nil {
				rows.Close()
				return nil, fmt.Errorf("扫描服务合并窗口 SLA 指标失败: %w", err)
			}
			entrances := make([]string, 0, len(rawEntr))
			seenEntr := make(map[string]struct{}, len(rawEntr))
			for _, d := range rawEntr {
				if trimmed := strings.TrimSpace(d); trimmed != "" {
					if _, dup := seenEntr[trimmed]; !dup {
						seenEntr[trimmed] = struct{}{}
						entrances = append(entrances, trimmed)
					}
				}
			}
			sort.Strings(entrances)
			out[svc] = &ServiceSLAWindow{
				Service:    svc,
				Entrances:  entrances,
				CurTotal:   curTotal,
				CurSuccess: curSuccess,
				CurP95:     firstSanitizedQuantile(curQs),
				BaseTotal:  baseTotal,
				BaseP95:    firstSanitizedQuantile(baseQs),
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("读取服务合并窗口 SLA 指标失败: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

// GetServiceYesterdayP95WithSettings 获取前一天同时段窗口 [slotStart, slotEnd) 各微服务 P95 响应延迟（使用配置的 latency_exempt_paths）。
func (c *ClickHouseService) GetServiceYesterdayP95WithSettings(
	ctx context.Context,
	slotStart, slotEnd time.Time,
	minRequests uint64,
	pathToService map[string]string,
	settings MonitorSLASettings,
) (map[string]float64, error) {
	return c.serviceYesterdayP95(ctx, slotStart, slotEnd, minRequests, pathToService, settings, nil)
}

// totals 可选，供降噪校验原始日志与分钟聚合的昨日样本数是否一致。
func (c *ClickHouseService) serviceYesterdayP95(
	ctx context.Context, slotStart, slotEnd time.Time, minRequests uint64,
	pathToService map[string]string, settings MonitorSLASettings, totals map[string]uint64,
) (map[string]float64, error) {
	if c == nil || c.conn == nil {
		return nil, fmt.Errorf("ClickHouse 数据库连接未建立")
	}
	batches := partitionServicePathBatches(pathToService, maxPathsPerServiceBatch)
	if len(batches) == 0 {
		return map[string]float64{}, nil
	}

	queryCtx, cancel := ensureBoundedSLAContext(ctx, 20*time.Second)
	defer cancel()

	exemptCond, exemptArgs := settings.BuildLatencyExemptCondSQL("path")
	wsClause, wsArgs := settings.BuildExcludeSQL("path", false)
	allowClause, allowArgs := c.buildDomainAllowlistSQL()
	qCtx := withLargeQueryCtx(queryCtx)

	query := `
		SELECT
			transform(path, ?, ?, '') AS service,
			sum(total_requests) AS total,
			quantilesMergeIf(0.95)(responsetime_state, ` + exemptCond + `) AS qs
		FROM nginxlogs.nginx_access_agg_1m
		WHERE minute >= ? AND minute < ? AND path IN ?` + allowClause + wsClause + `
		GROUP BY service
		HAVING service != '' AND total >= ?
	`

	out := make(map[string]float64)
	for _, batch := range batches {
		args := make([]interface{}, 0, 6+len(exemptArgs)+len(allowArgs)+len(wsArgs))
		args = append(args, batch.Paths, batch.Svcs)
		args = append(args, exemptArgs...)
		args = append(args, slotStart, slotEnd, batch.Paths)
		args = append(args, allowArgs...)
		args = append(args, wsArgs...)
		args = append(args, minRequests)

		rows, err := c.conn.Query(qCtx, query, args...)
		if err != nil {
			return nil, fmt.Errorf("查询昨日同时段服务 P95 失败: %w", err)
		}
		for rows.Next() {
			var (
				svc   string
				total uint64
				qs    []float64
			)
			if err := rows.Scan(&svc, &total, &qs); err != nil {
				rows.Close()
				return nil, fmt.Errorf("扫描昨日同时段服务 P95 失败: %w", err)
			}
			if p95 := firstSanitizedQuantile(qs); p95 > 0 {
				out[svc] = p95
				if totals != nil {
					totals[svc] = total
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("读取昨日同时段服务 P95 失败: %w", err)
		}
		rows.Close()
	}
	return out, nil
}

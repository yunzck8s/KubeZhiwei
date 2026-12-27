package service

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	nginxAnalyticsCacheDomain          = "nginx_analytics"
	nginxAnalyticsCacheMaxBytes        = 512 * 1024
	nginxAnalyticsOptionsTTL           = 5 * time.Minute
	nginxAnalyticsHistoricalTTL        = 5 * time.Minute
	nginxAnalyticsHistoricalAgeCutoff  = 2 * time.Minute
	nginxAnalyticsMinTTL               = 15 * time.Second
	nginxAnalyticsMaxTTL               = 60 * time.Second
)

type nginxAnalyticsWindow struct {
	startTime time.Time
	endTime   time.Time
	startSec  int64
	endSec    int64
	stepSec   int64
	limit     int
	ttl       time.Duration
	timeRange string
}

func clampNginxAnalyticsTTL(stepSec int64) time.Duration {
	d := time.Duration(stepSec) * time.Second
	if d < nginxAnalyticsMinTTL {
		return nginxAnalyticsMinTTL
	}
	if d > nginxAnalyticsMaxTTL {
		return nginxAnalyticsMaxTTL
	}
	return d
}

func normalizeNginxAnalyticsTimeRange(raw string) (string, time.Duration) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "15m":
		return "15m", 15 * time.Minute
	case "6h":
		return "6h", 6 * time.Hour
	case "24h":
		return "24h", 24 * time.Hour
	case "7d":
		return "7d", 7 * 24 * time.Hour
	case "30d":
		return "30d", 30 * 24 * time.Hour
	case "1h", "":
		return "1h", time.Hour
	default:
		return "1h", time.Hour
	}
}

func (s *NginxAnalyticsService) resolveAnalyticsWindow(f NginxAnalyticsFilter, optionsMode bool) nginxAnalyticsWindow {
	now := time.Now()
	if s != nil && s.now != nil {
		now = s.now()
	}

	var (
		startSec  int64
		endSec    int64
		stepSec   int64
		ttl       time.Duration
		timeRange string
	)

	if f.Start > 0 && f.End > f.Start {
		startSec = f.Start
		endSec = f.End
		span := endSec - startSec
		if span < 60 {
			span = 60
		}
		stepSec = resolveAnalyticsStepSeconds(span, f.Step)
		isHistorical := endSec < now.UTC().Add(-nginxAnalyticsHistoricalAgeCutoff).Unix()
		if isHistorical {
			ttl = nginxAnalyticsHistoricalTTL
		} else {
			bucket := time.Duration(stepSec) * time.Second
			ttl = clampNginxAnalyticsTTL(stepSec)
			if optionsMode {
				bucket = nginxAnalyticsOptionsTTL
				ttl = nginxAnalyticsOptionsTTL
			}
			alignedEnd := AlignTimeWindowEnd(time.Unix(endSec, 0).UTC(), bucket).Unix()
			if alignedEnd > startSec {
				endSec = alignedEnd
			}
		}
	} else {
		var dur time.Duration
		timeRange, dur = normalizeNginxAnalyticsTimeRange(f.TimeRange)
		span := int64(dur.Seconds())
		if span < 60 {
			span = 60
		}
		stepSec = resolveAnalyticsStepSeconds(span, f.Step)
		bucket := time.Duration(stepSec) * time.Second
		ttl = clampNginxAnalyticsTTL(stepSec)
		if optionsMode {
			bucket = nginxAnalyticsOptionsTTL
			ttl = nginxAnalyticsOptionsTTL
		}
		endSec = AlignTimeWindowEnd(now, bucket).Unix()
		startSec = endSec - int64(dur.Seconds())
	}

	limit := f.Limit
	if limit <= 0 {
		limit = defaultNginxAnalyticsLimit
	}
	if limit > maxNginxAnalyticsLimit {
		limit = maxNginxAnalyticsLimit
	}

	return nginxAnalyticsWindow{
		startTime: time.Unix(startSec, 0).UTC(),
		endTime:   time.Unix(endSec, 0).UTC(),
		startSec:  startSec,
		endSec:    endSec,
		stepSec:   stepSec,
		limit:     limit,
		ttl:       ttl,
		timeRange: timeRange,
	}
}

func (s *NginxAnalyticsService) allowlistCacheKey() string {
	if s == nil || s.cfg == nil || len(s.cfg.Monitor.DomainAllowlist) == 0 {
		return ""
	}
	cleaned := make([]string, 0, len(s.cfg.Monitor.DomainAllowlist))
	for _, suffix := range s.cfg.Monitor.DomainAllowlist {
		suffix = strings.TrimSpace(suffix)
		if suffix != "" {
			cleaned = append(cleaned, suffix)
		}
	}
	if len(cleaned) == 0 {
		return ""
	}
	sort.Strings(cleaned)
	return strings.Join(cleaned, ",")
}

func normalizeNginxAnalyticsDomainKey(raw string) string {
	// 保留 EmptyDomainSentinel ("__EMPTY__") 与 "" 的严格区分，避免全站聚合与空域名明细串缓存
	return strings.TrimSpace(raw)
}

func normalizeNginxAnalyticsStatusKey(raw string) string {
	st := strings.ToLower(strings.TrimSpace(raw))
	if st == "" || st == "all" {
		return ""
	}
	return st
}

func (s *NginxAnalyticsService) getOptionsCached(ctx context.Context, f NginxAnalyticsFilter) (*NginxAnalyticsOptions, error) {
	if s == nil || s.querier == nil {
		return &NginxAnalyticsOptions{
			Connected:    false,
			Database:     s.databaseName(),
			Error:        NginxAnalyticsDisconnectedMsg,
			ServerIPs:    []string{},
			Domains:      []string{},
			TopPaths:     []string{},
			TopClientIPs: []string{},
		}, nil
	}

	w := s.resolveAnalyticsWindow(f, true)
	keyParts := []string{
		s.databaseName(),
		s.allowlistCacheKey(),
		w.timeRange,
		strconv.FormatInt(w.startSec, 10),
		strconv.FormatInt(w.endSec, 10),
		strings.TrimSpace(f.ServerIP),
		normalizeNginxAnalyticsDomainKey(f.Domain),
		normalizeNginxAnalyticsStatusKey(f.Status),
	}

	res, err := QueryCacheGetOrCompute(ctx, QueryCacheOpts{
		Domain:   nginxAnalyticsCacheDomain,
		Name:     "options",
		KeyParts: keyParts,
		TTL:      w.ttl,
		NoCache:  f.NoCache,
		MaxBytes: nginxAnalyticsCacheMaxBytes,
	}, func(cctx context.Context) (*NginxAnalyticsOptions, error) {
		return s.queryOptions(cctx, f, w)
	})
	if err != nil {
		return nil, err
	}
	return ensureNginxOptionsNonNil(res, s.databaseName()), nil
}

func (s *NginxAnalyticsService) getOverviewCached(ctx context.Context, f NginxAnalyticsFilter) (*NginxAnalyticsOverview, error) {
	w := s.resolveAnalyticsWindow(f, false)
	if s == nil || s.querier == nil {
		return &NginxAnalyticsOverview{
			Connected:      false,
			Error:          NginxAnalyticsDisconnectedMsg,
			Start:          w.startSec,
			End:            w.endSec,
			StepSeconds:    w.stepSec,
			Series:         []NginxAnalyticsSeriesPoint{},
			LatencyBuckets: makeEmptyLatencyBuckets(),
			Methods:        []DimensionItem{},
		}, nil
	}

	keyParts := s.buildAnalyticsFilterKeyParts(f, w,
		strconv.FormatInt(w.stepSec, 10),
	)

	res, err := QueryCacheGetOrCompute(ctx, QueryCacheOpts{
		Domain:   nginxAnalyticsCacheDomain,
		Name:     "overview",
		KeyParts: keyParts,
		TTL:      w.ttl,
		NoCache:  f.NoCache,
		MaxBytes: nginxAnalyticsCacheMaxBytes,
	}, func(cctx context.Context) (*NginxAnalyticsOverview, error) {
		return s.queryOverview(cctx, f, w)
	})
	if err != nil {
		return nil, err
	}
	return ensureNginxOverviewNonNil(res), nil
}

func (s *NginxAnalyticsService) getUpstreamsCached(ctx context.Context, f NginxAnalyticsFilter) (*NginxAnalyticsUpstreams, error) {
	w := s.resolveAnalyticsWindow(f, false)
	if s == nil || s.querier == nil {
		return &NginxAnalyticsUpstreams{
			Connected:   false,
			Error:       NginxAnalyticsDisconnectedMsg,
			StepSeconds: w.stepSec,
			Timestamps:  []int64{},
			Gateways:    []GatewayNodeSeries{},
			Upstreams:   []UpstreamNodeSeries{},
		}, nil
	}

	keyParts := s.buildAnalyticsFilterKeyParts(f, w,
		strconv.FormatInt(w.stepSec, 10),
		strconv.Itoa(w.limit),
	)

	res, err := QueryCacheGetOrCompute(ctx, QueryCacheOpts{
		Domain:   nginxAnalyticsCacheDomain,
		Name:     "upstreams",
		KeyParts: keyParts,
		TTL:      w.ttl,
		NoCache:  f.NoCache,
		MaxBytes: nginxAnalyticsCacheMaxBytes,
	}, func(cctx context.Context) (*NginxAnalyticsUpstreams, error) {
		return s.queryUpstreams(cctx, f, w)
	})
	if err != nil {
		return nil, err
	}
	return ensureNginxUpstreamsNonNil(res), nil
}

func (s *NginxAnalyticsService) getURIsCached(ctx context.Context, f NginxAnalyticsFilter) (*NginxAnalyticsURIs, error) {
	if s == nil || s.querier == nil {
		return &NginxAnalyticsURIs{
			Connected:          false,
			Error:              NginxAnalyticsDisconnectedMsg,
			GroupBy:            normalizeURIGroupBy(f.GroupBy),
			Items:              []UriRankItem{},
			SlowOrErrorSamples: []NginxSampleLog{},
		}, nil
	}

	w := s.resolveAnalyticsWindow(f, false)
	keyParts := s.buildAnalyticsFilterKeyParts(f, w,
		strconv.Itoa(w.limit),
		normalizeURIGroupBy(f.GroupBy),
		strings.ToLower(strings.TrimSpace(f.SortBy)),
	)

	res, err := QueryCacheGetOrCompute(ctx, QueryCacheOpts{
		Domain:   nginxAnalyticsCacheDomain,
		Name:     "uris",
		KeyParts: keyParts,
		TTL:      w.ttl,
		NoCache:  f.NoCache,
		MaxBytes: nginxAnalyticsCacheMaxBytes,
	}, func(cctx context.Context) (*NginxAnalyticsURIs, error) {
		return s.queryURIs(cctx, f, w)
	})
	if err != nil {
		return nil, err
	}
	return ensureNginxURIsNonNil(res), nil
}

func (s *NginxAnalyticsService) getClientsCached(ctx context.Context, f NginxAnalyticsFilter) (*NginxAnalyticsClients, error) {
	if s == nil || s.querier == nil {
		return &NginxAnalyticsClients{
			Connected: false,
			Error:     NginxAnalyticsDisconnectedMsg,
			Clients:   []ClientRankItem{},
			Regions:   []DimensionItem{},
			Cities:    []DimensionItem{},
			Referers:  []DimensionItem{},
			Browsers:  []DimensionItem{},
			OSList:    []DimensionItem{},
			Devices:   []DimensionItem{},
		}, nil
	}

	w := s.resolveAnalyticsWindow(f, false)
	keyParts := s.buildAnalyticsFilterKeyParts(f, w,
		strconv.Itoa(w.limit),
	)

	res, err := QueryCacheGetOrCompute(ctx, QueryCacheOpts{
		Domain:   nginxAnalyticsCacheDomain,
		Name:     "clients",
		KeyParts: keyParts,
		TTL:      w.ttl,
		NoCache:  f.NoCache,
		MaxBytes: nginxAnalyticsCacheMaxBytes,
	}, func(cctx context.Context) (*NginxAnalyticsClients, error) {
		return s.queryClients(cctx, f, w)
	})
	if err != nil {
		return nil, err
	}
	return ensureNginxClientsNonNil(res), nil
}

func (s *NginxAnalyticsService) buildAnalyticsFilterKeyParts(f NginxAnalyticsFilter, w nginxAnalyticsWindow, extra ...string) []string {
	uriMode := strings.ToLower(strings.TrimSpace(f.URIMode))
	if uriMode != "top_path" {
		uriMode = "path"
	}
	parts := make([]string, 0, 9+len(extra))
	parts = append(parts,
		s.databaseName(),
		s.allowlistCacheKey(),
		strconv.FormatInt(w.startSec, 10),
		strconv.FormatInt(w.endSec, 10),
		strings.TrimSpace(f.ServerIP),
		normalizeNginxAnalyticsDomainKey(f.Domain),
		normalizeNginxAnalyticsStatusKey(f.Status),
		strings.TrimSpace(f.Path),
		uriMode,
		strings.TrimSpace(f.ClientIP),
	)
	parts = append(parts, extra...)
	return parts
}

func ensureNginxOptionsNonNil(in *NginxAnalyticsOptions, db string) *NginxAnalyticsOptions {
	if in == nil {
		return &NginxAnalyticsOptions{
			Database:     db,
			ServerIPs:    []string{},
			Domains:      []string{},
			TopPaths:     []string{},
			TopClientIPs: []string{},
		}
	}
	if in.ServerIPs == nil {
		in.ServerIPs = []string{}
	}
	if in.Domains == nil {
		in.Domains = []string{}
	}
	if in.TopPaths == nil {
		in.TopPaths = []string{}
	}
	if in.TopClientIPs == nil {
		in.TopClientIPs = []string{}
	}
	return in
}

func ensureNginxOverviewNonNil(in *NginxAnalyticsOverview) *NginxAnalyticsOverview {
	if in == nil {
		return &NginxAnalyticsOverview{
			Series:         []NginxAnalyticsSeriesPoint{},
			LatencyBuckets: makeEmptyLatencyBuckets(),
			Methods:        []DimensionItem{},
		}
	}
	if in.Series == nil {
		in.Series = []NginxAnalyticsSeriesPoint{}
	}
	if in.LatencyBuckets == nil {
		in.LatencyBuckets = makeEmptyLatencyBuckets()
	}
	if in.Methods == nil {
		in.Methods = []DimensionItem{}
	}
	return in
}

func ensureNginxUpstreamsNonNil(in *NginxAnalyticsUpstreams) *NginxAnalyticsUpstreams {
	if in == nil {
		return &NginxAnalyticsUpstreams{
			Timestamps: []int64{},
			Gateways:   []GatewayNodeSeries{},
			Upstreams:  []UpstreamNodeSeries{},
		}
	}
	if in.Timestamps == nil {
		in.Timestamps = []int64{}
	}
	if in.Gateways == nil {
		in.Gateways = []GatewayNodeSeries{}
	}
	for i := range in.Gateways {
		if in.Gateways[i].QPSSeries == nil {
			in.Gateways[i].QPSSeries = []float64{}
		}
		if in.Gateways[i].SharePctSeries == nil {
			in.Gateways[i].SharePctSeries = []float64{}
		}
		if in.Gateways[i].LatencySeries == nil {
			in.Gateways[i].LatencySeries = []float64{}
		}
	}
	if in.Upstreams == nil {
		in.Upstreams = []UpstreamNodeSeries{}
	}
	for i := range in.Upstreams {
		if in.Upstreams[i].QPSSeries == nil {
			in.Upstreams[i].QPSSeries = []float64{}
		}
		if in.Upstreams[i].SharePctSeries == nil {
			in.Upstreams[i].SharePctSeries = []float64{}
		}
		if in.Upstreams[i].LatencySeries == nil {
			in.Upstreams[i].LatencySeries = []float64{}
		}
	}
	return in
}

func ensureNginxURIsNonNil(in *NginxAnalyticsURIs) *NginxAnalyticsURIs {
	if in == nil {
		return &NginxAnalyticsURIs{
			Items:              []UriRankItem{},
			SlowOrErrorSamples: []NginxSampleLog{},
		}
	}
	if in.Items == nil {
		in.Items = []UriRankItem{}
	}
	if in.SlowOrErrorSamples == nil {
		in.SlowOrErrorSamples = []NginxSampleLog{}
	}
	return in
}

func ensureNginxClientsNonNil(in *NginxAnalyticsClients) *NginxAnalyticsClients {
	if in == nil {
		return &NginxAnalyticsClients{
			Clients:  []ClientRankItem{},
			Regions:  []DimensionItem{},
			Cities:   []DimensionItem{},
			Referers: []DimensionItem{},
			Browsers: []DimensionItem{},
			OSList:   []DimensionItem{},
			Devices:  []DimensionItem{},
		}
	}
	if in.Clients == nil {
		in.Clients = []ClientRankItem{}
	}
	if in.Regions == nil {
		in.Regions = []DimensionItem{}
	}
	if in.Cities == nil {
		in.Cities = []DimensionItem{}
	}
	if in.Referers == nil {
		in.Referers = []DimensionItem{}
	}
	if in.Browsers == nil {
		in.Browsers = []DimensionItem{}
	}
	if in.OSList == nil {
		in.OSList = []DimensionItem{}
	}
	if in.Devices == nil {
		in.Devices = []DimensionItem{}
	}
	return in
}

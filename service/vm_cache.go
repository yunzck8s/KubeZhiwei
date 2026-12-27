package service

import (
	"context"
	"strconv"
	"strings"
	"time"
)

const (
	vmCacheDomain      = "vm"
	vmNodeRangeMinTTL  = 15 * time.Second
	vmNodeRangeMaxTTL  = 60 * time.Second
	vmNodeUsageTTL     = 30 * time.Second
	vmCacheMaxBytes    = 512 * 1024
)

var vmCacheNow = time.Now

func clampVMNodeRangeTTL(stepSec int) time.Duration {
	d := time.Duration(stepSec) * time.Second
	if d < vmNodeRangeMinTTL {
		return vmNodeRangeMinTTL
	}
	if d > vmNodeRangeMaxTTL {
		return vmNodeRangeMaxTTL
	}
	return d
}

func getNodeRangeMetricsCached(cluster string, minutes, step int) ([]NodeRangePoint, error) {
	minutes, step = normalizeNodeRangeParams(minutes, step)
	normCluster := K8s.Normalize(strings.TrimSpace(cluster))
	alignedEnd := AlignTimeWindowEnd(vmCacheNow(), time.Duration(step)*time.Second)

	res, err := QueryCacheGetOrCompute(context.Background(), QueryCacheOpts{
		Domain: vmCacheDomain,
		Name:   "node_range",
		KeyParts: []string{
			normCluster,
			strconv.Itoa(minutes),
			strconv.Itoa(step),
			strconv.FormatInt(alignedEnd.Unix(), 10),
		},
		TTL:      clampVMNodeRangeTTL(step),
		MaxBytes: vmCacheMaxBytes,
	}, func(context.Context) ([]NodeRangePoint, error) {
		return queryNodeRangeMetricsForClusterUncached(cluster, minutes, step, alignedEnd)
	})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return []NodeRangePoint{}, nil
	}
	return res, nil
}

func getNodeUsageCached(cluster string) ([]NodeUsage, error) {
	normCluster := K8s.Normalize(strings.TrimSpace(cluster))

	res, err := QueryCacheGetOrCompute(context.Background(), QueryCacheOpts{
		Domain:   vmCacheDomain,
		Name:     "node_usage",
		KeyParts: []string{normCluster},
		TTL:      vmNodeUsageTTL,
		MaxBytes: vmCacheMaxBytes,
	}, func(context.Context) ([]NodeUsage, error) {
		return queryNodeUsageForClusterUncached(cluster)
	})
	if err != nil {
		return nil, err
	}
	if res == nil {
		return []NodeUsage{}, nil
	}
	return res, nil
}

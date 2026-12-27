package service

import (
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	slaRecentErrorMinutes    = 5
	slaSlowCancelActiveMins  = 2
	slaMinRecentFailures     = 3
	slaCancelRateThreshold   = 0.10
	slaCancelSustainSlots    = 3
	SLAAlertIfaceCancelRate  = "接口客户端取消率超标"
	SLAAlertSvcCancelRate    = "服务客户端取消率超标"
)

type slaErrorSample struct {
	total, failures uint64
}

func (s slaErrorSample) rate() float64 {
	if s.total == 0 {
		return 0
	}
	return float64(s.failures) / float64(s.total)
}

type slaErrorPeak struct {
	bucket int64
	sample slaErrorSample
}

func (p *slaErrorPeak) observe(bucket int64, sample slaErrorSample) {
	rate, peak := sample.rate(), p.sample.rate()
	if rate > peak || (rate > 0 && rate == peak && bucket > p.bucket) {
		*p = slaErrorPeak{bucket: bucket, sample: sample}
	}
}

func (p slaErrorPeak) description(now time.Time, longMins, shortMins int) string {
	start := now.Add(time.Duration(int(p.bucket)*shortMins-longMins) * time.Minute)
	end := start.Add(time.Duration(shortMins) * time.Minute)
	return fmt.Sprintf("最差短窗 %s–%s，%d/%d（%.2f%%）",
		start.Format("01-02 15:04"), end.Format("15:04"), p.sample.failures, p.sample.total, 100*p.sample.rate())
}

type bucketErrorStats struct {
	LongTotal, LongSuccess uint64
	P95ErrRate, P99ErrRate float64
	Valid                  bool
	Recent                 slaErrorSample
	LatestFailures         uint64
	RecentStatuses         map[int]uint64
	Worst                  slaErrorPeak
}

func (s bucketErrorStats) recentAbove(threshold float64) bool {
	return s.LatestFailures > 0 && s.Recent.failures >= slaMinRecentFailures && s.Recent.rate() > threshold
}

// computeBucketErrorQuantiles 保留原始请求与成功数，计算分位及近期比例时从有效请求中剔除 499。
// 低于 shortMinReq 的分位样本按 0 计入，近期窗口按有效请求量加权。
func computeBucketErrorQuantiles(buckets []ShortBucketPoint, numSlots, recentSlots int, shortMinReq, longMinReq uint64) bucketErrorStats {
	vec := make([]float64, numSlots)
	var stats bucketErrorStats
	var effectiveTotal uint64
	for _, b := range buckets {
		if b.BucketIdx < 0 || b.BucketIdx >= int64(numSlots) {
			continue
		}
		success := min(b.TotalRequests, b.SuccessRequests)
		cancelled := min(b.TotalRequests-success, b.ErrorDetails.CancelledRequests)
		total := b.TotalRequests - cancelled
		sample := slaErrorSample{total: total, failures: total - success}
		stats.LongTotal += b.TotalRequests
		stats.LongSuccess += success
		effectiveTotal += total
		if total >= shortMinReq {
			vec[b.BucketIdx] = sample.rate()
			stats.Worst.observe(b.BucketIdx, sample)
		}
		if b.BucketIdx >= int64(numSlots-recentSlots) {
			stats.Recent.total += total
			stats.Recent.failures += sample.failures
			for status, count := range b.ErrorDetails.StatusCounts {
				if status == 499 {
					continue
				}
				if stats.RecentStatuses == nil {
					stats.RecentStatuses = make(map[int]uint64)
				}
				stats.RecentStatuses[status] += count
			}
		}
		if b.BucketIdx == int64(numSlots-1) {
			stats.LatestFailures = sample.failures
		}
	}
	if effectiveTotal >= longMinReq && effectiveTotal > 0 {
		sort.Float64s(vec)
		stats.P95ErrRate = nearestRankQuantile(vec, 0.95)
		stats.P99ErrRate = nearestRankQuantile(vec, 0.99)
		stats.Valid = true
	}
	return stats
}

type slaCancellationStats struct {
	recent         slaErrorSample
	sustain        slaErrorSample
	slow           uint64
	sustainSlow    uint64
	latestSlow     uint64
	slowActiveMins int
	recentMins     int
	sustainMins    int
	worst          slaErrorPeak
	valid          bool
	sustained      bool
	slowActive     bool
}

func (s slaCancellationStats) triggered() bool {
	return s.valid && (s.sustained || s.slowActive)
}

func (s slaCancellationStats) activeWindow() (sample slaErrorSample, slow uint64, mins int) {
	if s.slowActive || !s.sustained {
		return s.recent, s.slow, s.recentMins
	}
	return s.sustain, s.sustainSlow, s.sustainMins
}

func (s slaCancellationStats) activeRate() float64 {
	sample, _, _ := s.activeWindow()
	return sample.rate()
}

func (s slaCancellationStats) sampleDetail() string {
	sample, slow, mins := s.activeWindow()
	return fmt.Sprintf("近 %dm HTTP 499 %d/%d，慢取消 %d 次", mins, sample.failures, sample.total, slow)
}

func evaluateSLACancellations(buckets []ShortBucketPoint, numSlots, recentSlots, shortMins int, shortMinReq, longMinReq uint64) slaCancellationStats {
	sustainSlots := min(numSlots, max(recentSlots, slaCancelSustainSlots))
	slowActiveSlots := min(recentSlots, max(1, (slaSlowCancelActiveMins+shortMins-1)/shortMins))
	stats := slaCancellationStats{
		slowActiveMins: slowActiveSlots * shortMins,
		recentMins:     recentSlots * shortMins,
		sustainMins:    sustainSlots * shortMins,
	}
	var longTotal, latestCancelled, latestSlow, recentActiveSlow uint64
	recentStart := int64(numSlots - recentSlots)
	slowActiveStart := int64(numSlots - slowActiveSlots)
	sustainStart := int64(numSlots - sustainSlots)
	slotSamples := make([]slaErrorSample, sustainSlots)
	var sustainWorstValid, recentWorstValid, recentWorstSlowAny, recentWorstAny slaErrorPeak

	for _, b := range buckets {
		if b.BucketIdx < 0 || b.BucketIdx >= int64(numSlots) {
			continue
		}
		longTotal += b.TotalRequests
		if b.BucketIdx < sustainStart {
			continue
		}
		cancelled := min(b.TotalRequests-min(b.TotalRequests, b.SuccessRequests), b.ErrorDetails.CancelledRequests)
		slow := min(cancelled, b.ErrorDetails.SlowCancelledRequests)
		fast := min(cancelled-slow, b.ErrorDetails.FastCancelledRequests)
		effectiveCancelled := cancelled - fast
		effectiveTotal := b.TotalRequests - fast
		sample := slaErrorSample{total: effectiveTotal, failures: effectiveCancelled}

		slotSamples[b.BucketIdx-sustainStart] = sample
		stats.sustain.total += sample.total
		stats.sustain.failures += sample.failures
		stats.sustainSlow += slow
		if sample.total >= shortMinReq {
			sustainWorstValid.observe(b.BucketIdx, sample)
		}

		if b.BucketIdx >= recentStart {
			stats.recent.total += sample.total
			stats.recent.failures += sample.failures
			stats.slow += slow
			if sample.total >= shortMinReq {
				recentWorstValid.observe(b.BucketIdx, sample)
			}
			if slow > 0 {
				recentWorstSlowAny.observe(b.BucketIdx, sample)
			}
			recentWorstAny.observe(b.BucketIdx, sample)
		}
		if b.BucketIdx >= slowActiveStart {
			recentActiveSlow += slow
		}
		if b.BucketIdx == int64(numSlots-1) {
			latestCancelled = effectiveCancelled
			latestSlow = slow
		}
	}

	var curConsecutiveValid, maxConsecutiveValid int
	for _, sample := range slotSamples {
		if sample.total < shortMinReq {
			continue
		}
		if sample.rate() > slaCancelRateThreshold {
			curConsecutiveValid++
			if curConsecutiveValid > maxConsecutiveValid {
				maxConsecutiveValid = curConsecutiveValid
			}
		} else {
			curConsecutiveValid = 0
		}
	}

	stats.latestSlow = latestSlow
	stats.valid = longTotal >= longMinReq && (stats.recent.total > 0 || stats.sustain.total > 0)
	stats.sustained = latestCancelled > 0 && maxConsecutiveValid >= slaCancelSustainSlots && stats.sustain.failures >= slaMinRecentFailures
	stats.slowActive = recentActiveSlow > 0 && stats.slow >= slaMinRecentFailures
	switch {
	case stats.slowActive && recentWorstValid.sample.total > 0:
		stats.worst = recentWorstValid
	case stats.slowActive && recentWorstSlowAny.sample.total > 0:
		stats.worst = recentWorstSlowAny
	case stats.slowActive:
		stats.worst = recentWorstAny
	case sustainWorstValid.sample.total > 0:
		stats.worst = sustainWorstValid
	case recentWorstValid.sample.total > 0:
		stats.worst = recentWorstValid
	default:
		stats.worst = recentWorstAny
	}
	return stats
}

func formatSLAErrorEvidence(stats bucketErrorStats, quantile string, rate, threshold float64, now time.Time, longMins, shortMins, recentMins int) string {
	codes := make([]int, 0, len(stats.RecentStatuses))
	for code := range stats.RecentStatuses {
		codes = append(codes, code)
	}
	sort.Ints(codes)
	statuses := make([]string, 0, len(codes))
	for _, code := range codes {
		statuses = append(statuses, fmt.Sprintf("%d×%d", code, stats.RecentStatuses[code]))
	}
	desc := fmt.Sprintf("• 近 %dm 每 %dm 业务错误率 %s %.2f%%（阈值 > %.2f%%，499 单列）\n"+
		"• %s\n• 近 %dm 有效失败 %d/%d（%.2f%%）",
		longMins, shortMins, quantile, rate*100, threshold*100,
		stats.Worst.description(now, longMins, shortMins),
		recentMins, stats.Recent.failures, stats.Recent.total, stats.Recent.rate()*100)
	if len(statuses) > 0 {
		desc += "，HTTP " + strings.Join(statuses, "、")
	}
	return desc + fmt.Sprintf("\n• 近 %dm 原始请求 %d 次（总体成功率 %.2f%%）",
		longMins, stats.LongTotal, float64(stats.LongSuccess)/float64(stats.LongTotal)*100)
}

func formatSLACancellationEvidence(stats slaCancellationStats, now time.Time, longMins, shortMins int) string {
	sample, slow, mins := stats.activeWindow()
	reason := fmt.Sprintf("连续 %d 个有效短窗取消率 > %.0f%%", slaCancelSustainSlots, slaCancelRateThreshold*100)
	if stats.slowActive {
		if stats.latestSlow > 0 || stats.slowActiveMins <= shortMins {
			reason = fmt.Sprintf("近期至少 %d 次慢取消，最新短窗仍有慢取消", slaMinRecentFailures)
		} else {
			reason = fmt.Sprintf("近期至少 %d 次慢取消，近 %dm 仍有慢取消", slaMinRecentFailures, stats.slowActiveMins)
		}
	}
	return fmt.Sprintf("• HTTP 499 客户端取消，%s\n• %s\n• 近 %dm 取消 %d/%d（%.2f%%），慢取消 %d 次（耗时 ≥ %.0fs）",
		reason, stats.worst.description(now, longMins, shortMins),
		mins, sample.failures, sample.total, sample.rate()*100, slow, slowCancellationMinSeconds)
}

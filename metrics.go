package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// All requests use the same anchor. The dashboard response also contains
// private recent requests and accounts, so only Metrics may cross the public API.
func fetchMetrics(ctx context.Context, c getter, now time.Time) (Metrics, obj, error) {
	now = now.Truncate(time.Millisecond)
	today := func() url.Values {
		return url.Values{"period": {"today"}, "asOf": {strconv.FormatInt(now.UnixMilli(), 10)}}
	}
	interval := func(start, end time.Time) url.Values {
		return url.Values{
			"startTime": {start.UTC().Format(time.RFC3339Nano)},
			"endTime":   {end.UTC().Format(time.RFC3339Nano)},
		}
	}
	dash, err := c.get(ctx, "/dashboard/summary", today())
	if err != nil {
		return Metrics{}, nil, err
	}
	if dash["cards"] == nil && dash["healthTimeline"] == nil && dash["trend"] == nil {
		return Metrics{}, nil, errors.New("CPR 网关摘要格式异常")
	}

	var m Metrics
	start := metricTimeline(&m, dash, now)
	m.UsedSlots = metricSlots(metricPath(dash, "capacityInfo", "usedSlots"))
	m.TotalSlots = metricSlots(metricPath(dash, "capacityInfo", "totalSlots"))
	m.Requests = metricInt(metricPath(dash, "cards", "traffic", "todayRequestsValue"))
	m.Tokens = metricInt(metricPath(dash, "cards", "tokens", "todayTokensValue"))
	m.TTFT = metricDuration(metricPath(dash, "cards", "cache", "averageFirstTokenLatencyMs"))
	if ratio := metricNumber(metricPath(dash, "cards", "cache", "todayHitRateValue")); ratio != nil && *ratio <= 1 {
		m.CacheHitRate = ptr(*ratio * 100)
	}

	// Do not use cards.tokens.totalBillingAmountUsd here. It covers all
	// retained history. A full-day P50 also cannot be inferred from bucket P50s.
	yesterday := interval(start.AddDate(0, 0, -1), start)
	if start.Hour() != 0 || start.Minute() != 0 {
		// The local TZ differs from CPR. Ask its calendar for the previous day.
		yesterday = url.Values{"period": {"today"}, "asOf": {strconv.FormatInt(start.UnixMilli()-1, 10)}}
	}
	perf := today()
	perf.Set("metric", "throughput")
	type query struct {
		path   string
		values url.Values
		data   obj
		err    error
	}
	const usage = "/usage/records/summary"
	qs := []query{
		{path: usage, values: today()},
		{path: usage, values: yesterday},
		{path: "/usage/insights/performance", values: perf},
	}
	if now.After(start) {
		from := now.Add(-time.Minute)
		if from.Before(start) {
			from = start
		}
		qs = append(qs, query{path: usage, values: interval(from, now)})
	}
	var workers sync.WaitGroup
	for i := range qs {
		q := &qs[i]
		workers.Go(func() {
			q.data, q.err = c.get(ctx, q.path, q.values)
		})
	}
	workers.Wait()
	day := qs[0].data
	if m.Requests == nil {
		m.Requests = metricInt(metricPath(day, "logicalRequests", "requestCount"))
	}
	if m.Tokens == nil {
		m.Tokens = metricInt(metricPath(day, "logicalRequests", "totalTokens"))
	}
	if m.CacheHitRate == nil {
		in := metricNumber(metricPath(day, "logicalRequests", "inputTokens"))
		hits := metricNumber(metricPath(day, "logicalRequests", "cachedInputTokens"))
		if in != nil && *in > 0 && hits != nil && *hits <= *in {
			m.CacheHitRate = ptr(*hits / *in * 100)
		}
	}
	m.CostUSD = metricUSD(day)
	if prev := metricUSD(qs[1].data); m.CostUSD != nil && prev != nil && *prev > 0 &&
		metricUSDComparable(day) && metricUSDComparable(qs[1].data) {
		v := (*m.CostUSD / *prev - 1) * 100
		if !math.IsInf(v, 0) {
			m.Delta = ptr(v)
		}
	}
	m.P50 = metricNumber(metricPath(qs[2].data, "data", "summary", "p50"))
	if len(qs) > 3 {
		m.CurrentRPM = metricNumber(metricPath(qs[3].data, "logicalRequests", "requestCount"))
	}
	for _, q := range qs {
		if q.err != nil {
			return m, dash, q.err
		}
	}
	return m, dash, nil
}

func metricPath(v any, keys ...string) any {
	for _, k := range keys {
		m, _ := v.(obj)
		v = m[k]
	}
	return v
}

func metricNumber(value any) *float64 {
	v, ok := value.(float64)
	if str, isText := value.(string); isText {
		var err error
		v, err = strconv.ParseFloat(strings.TrimSpace(str), 64)
		ok = err == nil
	}
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return nil
	}
	return &v
}

func metricInt(v any) *int64 {
	if n := metricNumber(v); n != nil && *n < math.MaxInt64 && math.Trunc(*n) == *n {
		return ptr(int64(*n))
	}
	return nil
}

func metricSlots(v any) *int {
	if n := metricInt(v); n != nil {
		return ptr(int(*n))
	}
	return nil
}

// In 3.70 the average is a duration label, while latencyValue is the total
// response latency and firstTokenP95Ms is a different statistic.
func metricDuration(v any) *float64 {
	if s, ok := v.(string); ok {
		parts := strings.Fields(s)
		if len(parts) == 2 {
			scale := map[string]float64{"ms": 1, "s": 1000, "min": 60000, "h": 3600000}
			if n := metricNumber(parts[0]); n != nil && scale[parts[1]] != 0 {
				return metricNumber(*n * scale[parts[1]])
			}
		}
	}
	return metricNumber(v)
}

func metricUSD(data obj) *float64 {
	costs, _ := metricPath(data, "attempts", "costs").([]any)
	for _, cost := range costs {
		if metricPath(cost, "currency") == "USD" {
			return metricNumber(metricPath(cost, "estimatedAmount"))
		}
	}
	if n := metricInt(metricPath(data, "logicalRequests", "requestCount")); n != nil && *n == 0 {
		return ptr(0.0)
	}
	return nil
}

// Keep known USD visible, but avoid comparing partial totals or mixing currencies.
func metricUSDComparable(data obj) bool {
	for _, key := range []string{"unknown", "partial"} {
		if v := metricPath(data, "attempts", "costCoverage", key); v != nil {
			if n := metricInt(v); n == nil || *n != 0 {
				return false
			}
		}
	}
	costs, _ := metricPath(data, "attempts", "costs").([]any)
	for _, cost := range costs {
		if metricPath(cost, "currency") != "USD" {
			return false
		}
	}
	return true
}

func metricTime(row any, key string) time.Time {
	s, _ := metricPath(row, key).(string)
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// CPR emits all buckets from the start of its deployment day, even if idle.
func metricDayStart(dashboard obj) time.Time {
	points, _ := metricPath(dashboard, "healthTimeline", "points").([]any)
	if len(points) == 0 {
		return time.Time{}
	}
	return metricTime(points[0], "bucketStart")
}

// The wire's local clock labels are in CPR's deployment timezone. Keep 96
// visual slots even when a DST switch skips or repeats a local hour.
func metricIndex(row any, stamp time.Time, location *time.Location) int {
	label, _ := metricPath(row, "time").(string)
	t, err := time.Parse("15:04", label)
	if err != nil {
		if stamp.IsZero() {
			return -1
		}
		t = stamp.In(location)
	}
	return (t.Hour()*60 + t.Minute()) / 15
}

func metricTimeline(m *Metrics, dash obj, now time.Time) time.Time {
	start := metricDayStart(dash).In(now.Location())
	if start.IsZero() || start.After(now) || now.Sub(start) >= 26*time.Hour {
		start = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	}
	clock := func(i int) string { return fmt.Sprintf("%02d:%02d", i/4%24, i%4*15) }
	m.Timeline = make([]Point, 96)
	for i := range m.Timeline {
		m.Timeline[i] = Point{Time: clock(i), Range: clock(i) + "–" + clock(i+1), Status: "idle"}
	}

	health, _ := metricPath(dash, "healthTimeline", "points").([]any)
	var good, bad float64
	for _, row := range health {
		ts := metricTime(row, "bucketStart")
		idx := metricIndex(row, ts, now.Location())
		status, _ := metricPath(row, "status").(string)
		if idx < 0 || ts.After(now) || status == "future" {
			continue
		}
		// HealthTimeline.failedRequests already excludes caller errors.
		count := func(k string) int64 {
			if n := metricInt(metricPath(row, k)); n != nil {
				return *n
			}
			return 0
		}
		ok := count("successRequests")
		fail := count("failedRequests") + count("incompleteRequests")
		p := &m.Timeline[idx]
		p.OK += ok
		p.Fail += fail
		good += float64(ok)
		bad += float64(fail)
		// CPR gives an outage precedence over its ten-request sample threshold.
		// Keep the worse classification if the clock repeats a slot on DST exit.
		lowSample := status == "low_sample" || (status == "" && ok+fail > 0 && ok+fail < 10)
		switch {
		case p.Status == "outage" || status == "unavailable" || (ok == 0 && fail >= 3):
			p.Status = "outage"
		case p.Status == "degraded" || status == "unstable" || (!lowSample && float64(ok) < .95*(float64(ok)+float64(fail))):
			p.Status = "degraded"
		case p.Status == "low_sample" || lowSample:
			p.Status = "low_sample"
		case ok > 0:
			p.Status = "stable"
		}
	}
	if good+bad > 0 {
		m.Availability = ptr(100 * good / (good + bad))
	}

	trend, _ := metricPath(dash, "trend", "points").([]any)
	var mins, requests [96]float64
	for _, row := range trend {
		ts := metricTime(row, "bucket")
		idx := metricIndex(row, ts, now.Location())
		if idx < 0 {
			continue
		}
		if ts.IsZero() {
			ts = start.Add(time.Duration(idx) * 15 * time.Minute)
		}
		if !ts.Before(now) || ts.Before(start) {
			continue
		}
		p := &m.Timeline[idx]
		if tokens := metricInt(metricPath(row, "tokensValue")); tokens != nil {
			if p.TokensM == nil {
				p.TokensM = ptr(0.0)
			}
			*p.TokensM += float64(*tokens) / 1e6
		}
		n := metricInt(metricPath(row, "requestsValue"))
		if n == nil {
			continue
		}
		// CPR does not publish a full-day one-minute peak. Backfill only the
		// maximum completed 15-minute mean. The collector adds its live samples.
		elapsed := now.Sub(ts).Minutes()
		if elapsed >= 15 {
			rpm := float64(*n) / 15
			if m.PeakRPM == nil || rpm > *m.PeakRPM {
				m.PeakRPM = &rpm
			}
		}
		requests[idx] += float64(*n)
		mins[idx] += min(15, max(1, elapsed))
		p.RPM = ptr(requests[idx] / mins[idx])
	}
	return start
}

package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

type metricGetter func(string, url.Values) (obj, error)

func (g metricGetter) get(_ context.Context, path string, q url.Values) (obj, error) {
	return g(path, q)
}

func metricAssert(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil {
		t.Fatalf("%s missing, want %v", name, want)
	}
	if math.Abs(*got-want) > 1e-6 || math.IsNaN(*got) {
		t.Fatalf("%s = %v, want %v", name, *got, want)
	}
}

func TestMetricsGateway370(t *testing.T) {
	now := time.Date(2026, 12, 29, 0, 32, 0, 0, time.FixedZone("Shanghai", 8*3600))
	dash := obj{
		"usageRecords": []any{obj{"accountEmail": "private@example.com"}},
		"capacityInfo": obj{"totalSlots": 18.0, "usedSlots": 4.0},
		"cards": obj{
			"traffic": obj{"todayRequestsValue": 304.0},
			"tokens":  obj{"todayTokensValue": 1800000.0, "totalBillingAmountUsd": "$999999"},
			"cache":   obj{"todayHitRateValue": 0.91, "averageFirstTokenLatencyMs": "1.14 s"},
		},
		"healthTimeline": obj{"points": []any{
			obj{"bucketStart": "2026-12-28T16:00:00Z", "time": "00:00", "status": "stable", "successRequests": 89.0, "failedRequests": 1.0, "callerErrorRequests": 33.0},
			obj{"time": "00:15", "status": "unstable", "successRequests": 4.0, "incompleteRequests": 3.0},
			obj{"time": "00:30", "status": "unavailable", "failedRequests": 3.0},
			obj{"time": "00:45", "status": "future"},
		}},
		"trend": obj{"points": []any{
			obj{"bucket": "2026-12-28T16:00:00Z", "requestsValue": 180.0, "tokensValue": 1500000.0},
			obj{"time": "00:15", "requestsValue": 24.0},
			obj{"time": "00:30", "requestsValue": 100.0},
		}},
	}
	summary := func(usd string) obj {
		return obj{"attempts": obj{
			"costCoverage": obj{"known": 2.0, "unknown": 0.0, "partial": 0.0},
			"costs":        []any{obj{"currency": "USD", "estimatedAmount": usd}},
		}}
	}
	client := metricGetter(func(path string, q url.Values) (obj, error) {
		if q.Has("period") && (q.Get("period") != "today" || q.Get("asOf") != strconv.FormatInt(now.UnixMilli(), 10) || q.Has("startTime")) {
			t.Errorf("bad calendar request %s %v", path, q)
		}
		switch path {
		case "/dashboard/summary":
			return dash, nil
		case "/usage/records/summary":
			switch {
			case q.Has("period"):
				return summary("15.75"), nil
			case q.Get("startTime") == "2026-12-27T16:00:00Z" && q.Get("endTime") == "2026-12-28T16:00:00Z":
				return summary("10.50"), nil
			case q.Get("startTime") == "2026-12-28T16:31:00Z" && q.Get("endTime") == "2026-12-28T16:32:00Z":
				return obj{"logicalRequests": obj{"requestCount": 41.0}}, nil
			}
		case "/usage/insights/performance":
			if q.Get("metric") == "throughput" {
				return obj{"data": obj{"summary": obj{"p50": 38.0}}}, nil
			}
		}
		t.Errorf("unexpected call %s %v", path, q)
		return nil, errors.New("unknown query")
	})
	m, raw, err := fetchMetrics(context.Background(), client, now)
	if err != nil || raw["usageRecords"] == nil {
		t.Fatal("missing dashboard", err)
	}
	if m.Requests == nil || *m.Requests != 304 || m.Tokens == nil || *m.Tokens != 1800000 {
		t.Fatal("incorrect request/token counts")
	}
	if m.UsedSlots == nil || *m.UsedSlots != 4 || m.TotalSlots == nil || *m.TotalSlots != 18 {
		t.Fatal("incorrect concurrency")
	}
	metricAssert(t, "today USD", m.CostUSD, 15.75)
	metricAssert(t, "delta", m.Delta, 50)
	metricAssert(t, "cache rate", m.CacheHitRate, 91)
	metricAssert(t, "TTFT", m.TTFT, 1140)
	metricAssert(t, "P50", m.P50, 38)
	metricAssert(t, "last 60s", m.CurrentRPM, 41)
	metricAssert(t, "max complete quarter mean", m.PeakRPM, 12)
	metricAssert(t, "availability", m.Availability, 93)
	if len(m.Timeline) != 96 || m.Timeline[95].Range != "23:45–00:00" {
		t.Fatal("wrong timeline boundaries")
	}
	for i, status := range []string{"stable", "degraded", "outage", "idle"} {
		if m.Timeline[i].Status != status {
			t.Errorf("point %d = %q, want %q", i, m.Timeline[i].Status, status)
		}
	}
	metricAssert(t, "tokens in millions", m.Timeline[0].TokensM, 1.5)
	metricAssert(t, "partial quarter RPM", m.Timeline[2].RPM, 50)
	out, err := json.Marshal(m)
	if err != nil || strings.Contains(string(out), "private@") {
		t.Fatal("unexpected public payload", err)
	}
}

func TestMetricUSDIncomplete(t *testing.T) {
	now := time.Date(2026, 12, 29, 1, 0, 0, 0, time.UTC)
	complete := obj{"attempts": obj{"costs": []any{obj{"currency": "USD", "estimatedAmount": "20"}}}}
	for _, tc := range []struct {
		name     string
		coverage obj
		foreign  bool
		prev     bool
	}{
		{"unknown today", obj{"unknown": 1.0}, false, false},
		{"partial yesterday", obj{"partial": 2.0}, false, true},
		{"mixed currencies today", nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			costs := []any{obj{"currency": "USD", "estimatedAmount": "12"}}
			if tc.foreign {
				costs = append([]any{obj{"currency": "EUR", "estimatedAmount": "5"}}, costs...)
			}
			incomplete := obj{"attempts": obj{"costs": costs, "costCoverage": tc.coverage}}
			client := metricGetter(func(path string, q url.Values) (obj, error) {
				switch path {
				case "/dashboard/summary":
					return obj{"cards": obj{}}, nil
				case "/usage/records/summary":
					if q.Has("period") != tc.prev {
						return incomplete, nil
					}
					return complete, nil
				}
				return obj{}, nil
			})
			m, _, err := fetchMetrics(context.Background(), client, now)
			if err != nil || m.Delta != nil {
				t.Fatalf("incomplete costs must not produce a comparison: %v, %v", err, m.Delta)
			}
			want := 12.0
			if tc.prev {
				want = 20
			}
			metricAssert(t, "known USD", m.CostUSD, want)
		})
	}
}

func TestMetricDayStartAndLowSample(t *testing.T) {
	now := time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC)
	dash := obj{"healthTimeline": obj{"points": []any{
		obj{"time": "00:00", "bucketStart": "2026-12-28T16:00:00Z", "status": "no_data"},
		obj{"time": "00:15", "status": "low_sample", "failedRequests": 1.0},
		obj{"time": "00:30", "status": "low_sample", "successRequests": 1.0},
		obj{"time": "00:45", "successRequests": 9.0},
		obj{"time": "01:00", "successRequests": 10.0},
		obj{"time": "01:15", "failedRequests": 3.0},
	}}}
	var m Metrics
	start := metricTimeline(&m, dash, now)
	if !start.Equal(now.Add(-2*time.Hour)) || !metricDayStart(dash).Equal(start) {
		t.Fatalf("expected CPR midnight instead of local midnight, got %v", start)
	}
	for i, want := range []string{"idle", "low_sample", "low_sample", "low_sample", "stable", "outage"} {
		if got := m.Timeline[i].Status; got != want {
			t.Errorf("bucket %d = %q, want %q", i, got, want)
		}
	}
	metricAssert(t, "availability includes small samples", m.Availability, 100.0*20/24)
	for _, d := range []obj{
		nil,
		{"healthTimeline": obj{"points": []any{}}},
		{"healthTimeline": obj{"points": []any{obj{"bucketStart": "invalid"}}}},
	} {
		if !metricDayStart(d).IsZero() {
			t.Error("missing or invalid day boundary must stay unknown")
		}
	}
}

func TestMetricsMissingAndZero(t *testing.T) {
	now := time.Date(2026, 12, 28, 13, 5, 0, 0, time.UTC)
	limited := errors.New("unavailable")
	client := metricGetter(func(path string, q url.Values) (obj, error) {
		switch path {
		case "/dashboard/summary":
			return obj{"cards": obj{"cache": obj{"averageFirstTokenLatencyMs": "—"}}, "capacityInfo": obj{"totalSlots": nil, "usedSlots": 0.0}}, nil
		case "/usage/insights/performance":
			return nil, limited
		case "/usage/records/summary":
			if q.Get("period") == "today" {
				return obj{"logicalRequests": obj{"requestCount": 7.0, "totalTokens": 12.0, "inputTokens": 10.0, "cachedInputTokens": 3.0}}, nil
			}
			return obj{"logicalRequests": obj{"requestCount": 0.0}}, nil
		}
		return nil, errors.New("bad query")
	})
	m, raw, err := fetchMetrics(context.Background(), client, now)
	if !errors.Is(err, limited) || raw == nil || m.Tokens == nil || *m.Tokens != 12 {
		t.Fatal("partial data lost", err)
	}
	if m.Availability != nil || m.P50 != nil || m.Delta != nil || m.CostUSD != nil || m.TTFT != nil || m.TotalSlots != nil {
		t.Fatal("missing samples turned into data")
	}
	if m.UsedSlots == nil || *m.UsedSlots != 0 {
		t.Fatal("zero slot count lost")
	}
	metricAssert(t, "zero RPM", m.CurrentRPM, 0)
	metricAssert(t, "cache fallback", m.CacheHitRate, 30)
	metricAssert(t, "no requests", metricUSD(obj{"logicalRequests": obj{"requestCount": 0.0}}), 0)
	if metricUSD(obj{"attempts": obj{"costs": []any{obj{"currency": "CNY", "estimatedAmount": "2"}}}}) != nil {
		t.Fatal("non-USD amount used")
	}
	for _, v := range []any{nil, "", "NaN", "+Inf", "1.25E999", -1.0, "<script>"} {
		if metricNumber(v) != nil {
			t.Errorf("accepted %v", v)
		}
	}
	for text, want := range map[string]float64{"829 ms": 829, "1.2 min": 72000, "1.0 h": 3600000} {
		metricAssert(t, text, metricDuration(text), want)
	}
}

func TestMetricTimelineRepeatedHour(t *testing.T) {
	now := time.Date(2026, 11, 1, 8, 0, 0, 0, time.UTC)
	dash := obj{
		"healthTimeline": obj{"points": []any{
			obj{"bucketStart": "2026-11-01T04:00:00Z", "time": "00:00", "status": "no_data"},
			obj{"bucketStart": "2026-11-01T05:00:00Z", "time": "01:00", "successRequests": 10.0, "status": "stable"},
			obj{"bucketStart": "2026-11-01T06:00:00Z", "time": "01:00", "failedRequests": 4.0, "status": "unavailable"},
		}},
		"trend": obj{"points": []any{
			obj{"bucket": "2026-11-01T05:00:00Z", "time": "01:00", "requestsValue": 30.0},
			obj{"bucket": "2026-11-01T06:00:00Z", "time": "01:00", "requestsValue": 60.0},
		}},
	}
	var m Metrics
	start := metricTimeline(&m, dash, now)
	if !start.Equal(now.Add(-4*time.Hour)) || len(m.Timeline) != 96 || m.Timeline[4].Status != "outage" || m.Timeline[4].OK != 10 || m.Timeline[4].Fail != 4 {
		t.Fatalf("bad repeated hour: %v, %+v", start, m.Timeline[4])
	}
	metricAssert(t, "combined hour", m.Timeline[4].RPM, 3)
	metricAssert(t, "peak actual quarter", m.PeakRPM, 4)
}

package main

import (
	"context"
	"net/url"
	"regexp"
	"time"
)

// Only copy a clock range from CPR's localized labels; the remaining text
// includes arbitrary display data and is not part of the public API.
var acctClockRange = regexp.MustCompile(`([01][0-9]|2[0-3]):[0-5][0-9][–-]([01][0-9]|2[0-3]):[0-5][0-9]`)

func acctHourLabel(start time.Time) string {
	return start.Format("15:04") + "–" + start.Add(time.Hour).Format("15:04")
}

func acctHours(raw any) []Hour {
	rows := acctList(raw)
	if len(rows) > 24 {
		rows = rows[len(rows)-24:]
	}
	result := make([]Hour, 0, len(rows))
	for _, item := range rows {
		row := acctObject(item)
		label := acctClockRange.FindString(acctString(row["label"]))
		if label == "" {
			start, err := time.Parse(time.RFC3339, acctTime(row["bucketStart"]))
			if err != nil {
				continue
			}
			label = acctHourLabel(start.Local())
		}
		count := acctCount(row["requestCount"])
		if count != nil {
			result = append(result, Hour{Label: label, Count: *count})
		}
	}
	return result
}

func enrichPool(accounts []PoolAccount, dashboard obj) {
	byID := make(map[string]obj)
	for _, item := range acctList(dashboard["accountUsage"]) {
		row := acctObject(item)
		if id := acctString(row["id"]); id != "" {
			byID[id] = row
		}
	}
	for i := range accounts {
		a := &accounts[i]
		row := byID[a.ID]
		if row == nil {
			continue
		}
		if hours := acctHours(row["requestBuckets"]); len(hours) > len(a.HourlyBuckets) {
			a.HourlyBuckets = hours
		}
		if a.LastUsedAt == "" {
			a.LastUsedAt = acctTime(row["lastUsedAt"])
		}
	}
}

// The 3.70 dashboard returns at most four accounts. Local window usage can
// have no buckets. A single per-hour diagnostic query fills all missing
// accounts together, independent of pool size. The getter caches completed
// hours and spaces out cache misses. Keep at most one request open.
func fillActivity(ctx context.Context, c getter, accounts []PoolAccount, now time.Time) {
	var missing []*PoolAccount
	for i := range accounts {
		if len(accounts[i].HourlyBuckets) < 24 {
			missing = append(missing, &accounts[i])
		}
	}
	if len(missing) == 0 || ctx.Err() != nil {
		return
	}

	var hours [24]map[string]int64
	var full [24]bool
	nowUTC := now.UTC()
	current := nowUTC.Truncate(time.Hour)
	first := current.Add(-23 * time.Hour)
	for i := 23; i >= 0 && ctx.Err() == nil; i-- {
		start := first.Add(time.Duration(i) * time.Hour)
		end := start.Add(time.Hour)
		if end.After(nowUTC) {
			end = nowUTC
		}
		if !start.Before(end) {
			// Exactly at the hour boundary the current interval is empty.
			hours[i], full[i] = map[string]int64{}, true
			continue
		}
		query := url.Values{
			"dimension": {"account"},
			"startTime": {start.Format(time.RFC3339Nano)},
			"endTime":   {end.Format(time.RFC3339Nano)},
		}
		reqCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		data, err := c.get(reqCtx, "/usage/insights/diagnostics", query)
		cancel()
		if err != nil {
			// A missing or unavailable optional API must not fan out into
			// another 23 unsupported calls.
			break
		}
		rows, ok := data["items"].([]any)
		if !ok || (data["dimension"] != nil && data["dimension"] != "account") {
			break
		}
		hours[i] = make(map[string]int64)
		full[i] = len(rows) < 100 // diagnostics is truncated at 100 entries
		for _, item := range rows {
			row := acctObject(item)
			id := acctString(row["key"])
			count := acctCount(row["successCount"])
			if count == nil {
				count = acctCount(row["requestCount"])
			}
			if id != "" && count != nil {
				hours[i][id] = *count
			} else {
				full[i] = false
			}
		}
	}

	for _, a := range missing {
		result := make([]Hour, 24)
		known := 0
		for i, counts := range hours {
			count, ok := counts[a.ID]
			if !ok && !full[i] {
				count = -1 // missing/partial data must not read as zero traffic
			} else {
				known++
			}
			start := first.Add(time.Duration(i) * time.Hour).In(now.Location())
			result[i] = Hour{Label: acctHourLabel(start), Count: count}
		}
		if known > len(a.HourlyBuckets) {
			a.HourlyBuckets = result
		}
	}
}

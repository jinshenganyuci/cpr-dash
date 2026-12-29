package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

type acctGetterFunc func(context.Context, string, url.Values) (obj, error)

func (f acctGetterFunc) get(ctx context.Context, path string, q url.Values) (obj, error) {
	return f(ctx, path, q)
}

func acctFixture(t *testing.T, raw string) obj {
	t.Helper()
	var data obj
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestAccountPaginationAndProjection(t *testing.T) {
	calls := 0
	first := acctFixture(t, `{
		"page":{"page":1,"pageSize":1,"total":2,"totalPages":2},
		"items":[{
			"id":"private_id","email":"private@example.invalid","name":"private_name",
			"notes":"private_note","accountId":"private_provider","errorMessage":"private_message",
			"groups":[{"id":"g1","name":"主组"},{"id":"g2","name":"备用"}],
			"provider":"openai","authenticationKind":"oauth","planTypeDisplay":"Business Premium",
			"enabled":true,"status":"rate_limited",
			"capabilities":{"quotaForecast":true,"resetCredits":true},
			"capacity":{"usedSlots":0,"totalSlots":null},
			"usage":{"windowKind":"weekly","requestCount":93,"inputTokens":100,"cachedInputTokens":75,
				"totalTokens":144,"costs":[{"currency":"EUR","estimatedAmount":"15.20"},{"currency":"USD","estimatedAmount":"0.0551"}],
				"lastUsedAt":"2030-12-02T00:00:00Z"},
			"quota":{
				"modelRateLimits":[{"model":"gpt-demo","until":"2030-12-03T01:02:03Z"}],
				"windows":[
					{"key":"w","accountWide":true,"localUsage":{},"windowSeconds":604800,"labelDisplay":"周额度","usedPercent":55.5,"resetAt":"2030-12-09T00:00:00Z"},
					{"key":"s","accountWide":true,"windowSeconds":18000,"labelDisplay":"5小时额度","usedPercent":95,"localUsage":{"totalTokens":80}},
					{"accountWide":false,"windowSeconds":604800,"labelDisplay":"模型甲 · 周额度","usedPercent":90}
				]
			}
		}] }`)
	c := acctGetterFunc(func(_ context.Context, path string, q url.Values) (obj, error) {
		calls++
		if q.Get("pageSize") != "100" {
			t.Fatalf("unexpected page size: %v", q)
		}
		switch path + "/" + q.Get("page") {
		case "/accounts/1":
			return first, nil
		case "/accounts/2":
			return acctFixture(t, `{"page":{"page":2,"total":2,"totalPages":2},"items":[{"id":"acct_b","groups":[],"status":"normal","enabled":false,"capacity":{"usedSlots":null}}]}`), nil
		case "/account-groups/options/1":
			return acctFixture(t, `{"items":[{"id":"unused","name":"空组"},{"id":"g1","name":"主组"}],"page":{"page":1,"total":2,"totalPages":1}}`), nil
		default:
			t.Fatalf("unexpected route: %s", path)
			return nil, nil
		}
	})
	accounts, groups, err := fetchPool(t.Context(), c)
	if err != nil || calls != 3 || len(accounts) != 2 || len(groups) != 3 || groups[2].ID != "g2" {
		t.Fatalf("pool: %v %v %v", accounts, groups, err)
	}
	a := accounts[0]
	if !a.Available || !a.CanForecast || !a.CanCredit || a.Recovery == nil || a.Recovery.Until != "2030-12-03T01:02:03Z" || a.Recovery.ModelLimits[0].Model != "gpt-demo" {
		t.Fatalf("recovery: %+v", a)
	}
	if a.TotalSlots == nil || *a.TotalSlots != 0 || a.UsedSlots == nil || *a.UsedSlots != 0 || *a.RequestCount != 93 || *a.Tokens != 144 || *a.CostUSD != .0551 || *a.CacheHitRate != 75 {
		t.Fatalf("account stats: %+v", a)
	}
	if len(a.Windows) != 3 || a.Windows[2].Label != "周额度" || *a.Windows[2].Tokens != 144 || *a.Windows[2].CostUSD != .0551 || *a.Windows[0].Tokens != 80 || a.Windows[1].CostUSD != nil {
		t.Fatalf("windows: %+v", a.Windows)
	}
	if accounts[1].Available || accounts[1].Status != "disabled" || accounts[1].UsedSlots != nil || accounts[1].TotalSlots != nil || accounts[1].CanCredit {
		t.Fatalf("missing capabilities / capacity: %+v", accounts[1])
	}
	public, err := json.Marshal(a.Account)
	if err != nil || strings.Contains(string(public), "private") || len(a.GroupIDs) != 2 || a.Name != "private_name" {
		t.Fatalf("private fields escaped account boundary: %s %v", public, err)
	}
}

func TestAccountPaginationRejectsInvalidAndPartial(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"items":null}`, `{"items":[{}]}`,
		`{"items":[{"id":"a","groups":[]},{"id":"a","groups":[]}]}`,
		`{"items":[{"id":"a"}]}`, `{"items":[{"id":"a","groups":null}]}`,
		`{"items":[{"id":"a","groups":[{"name":"missing id"}]}]}`,
		`{"items":[{"id":"a","groups":[]}],"total":0}`,
		`{"items":[{"id":"a","groups":[]}],"page":{"totalPages":0}}`,
		`{"items":[{"id":"a","groups":[]}],"page":{"total":"invalid"}}`,
		`{"items":[{"id":"a","groups":[]}],"page":{"page":1,"total":2,"totalPages":2}}`,
	} {
		data := acctFixture(t, raw)
		c := acctGetterFunc(func(_ context.Context, path string, q url.Values) (obj, error) {
			if path == "/accounts" && q.Get("page") == "1" {
				return data, nil
			}
			return nil, errors.New("failed page")
		})
		if accounts, _, err := fetchPool(t.Context(), c); err == nil || accounts != nil {
			t.Errorf("accepted incomplete page %s", raw)
		}
	}
}

func TestAccountPaginationChanges(t *testing.T) {
	for _, second := range []string{
		`{"page":{"page":2,"total":2,"totalPages":2},"items":[{"id":"b","groups":[]}]}`,
		`{"page":{"page":2,"total":3,"totalPages":2},"items":[{"id":"b","groups":[]},{"id":"c","groups":[]}]}`,
	} {
		c := acctGetterFunc(func(_ context.Context, path string, q url.Values) (obj, error) {
			if q.Get("page") == "1" {
				return acctFixture(t, `{"page":{"page":1,"total":3,"totalPages":3},"items":[{"id":"a","groups":[]}]}`), nil
			}
			return acctFixture(t, second), nil
		})
		if accounts, _, err := fetchPool(t.Context(), c); err == nil || accounts != nil {
			t.Errorf("accepted changed page metadata: %s", second)
		}
	}
}

func TestAccountBillingWindow(t *testing.T) {
	const reset = "2030-12-09T00:00:00Z"
	for _, tc := range []struct {
		kind    string
		seconds int
		group   string
		resetAt any
		match   bool
	}{
		{"weekly", 604800 - 30240, "shortTerm", reset, true},
		{"weekly", 604800 + 30241, "shortTerm", reset, false},
		{"weekly", 604800, "shortTerm", nil, false},
		{"monthly", 604800, "monthly", reset, false},
		{"monthly", 20 * 86400, "monthly", reset, true},
		{"monthly", 30 * 86400, "other", reset, false},
		{"daily", 86400, "shortTerm", nil, true},
		{"daily", 86400, "shortTerm", reset, false},
	} {
		window := obj{"accountWide": true, "windowSeconds": tc.seconds, "group": tc.group, "localUsage": obj{}, "resetAt": tc.resetAt, "labelDisplay": "周月"}
		a := PoolAccount{Account: Account{CostUSD: ptr(1.25)}}
		a.loadWindows(obj{"windows": []any{window}}, tc.kind)
		if (a.Windows[0].CostUSD != nil) != tc.match {
			t.Errorf("unexpected cost attribution: %+v", tc)
		}
	}
	a := PoolAccount{Account: Account{CostUSD: ptr(1.25)}}
	a.loadWindows(acctFixture(t, `{"windows":[
		{"labelDisplay":"NoLocal","accountWide":true,"windowSeconds":604800,"resetAt":"2030-12-09T00:00:00Z"},
		{"labelDisplay":"Model","accountWide":false,"windowSeconds":604800,"resetAt":"2030-12-09T00:00:00Z","localUsage":{}},
		{"labelDisplay":"First","accountWide":true,"windowSeconds":604800,"resetAt":"2030-12-09T00:00:00Z","localUsage":{}},
		{"labelDisplay":"Second","accountWide":true,"windowSeconds":604800,"resetAt":"2030-12-09T00:00:00Z","localUsage":{},"usedPercent":80}
	]}`), "weekly")
	for _, w := range a.Windows {
		if (w.CostUSD != nil) != (w.Label == "First") {
			t.Errorf("wrong window cost: %+v", a.Windows)
		}
	}
	if a.Windows[3].Label != "First" {
		t.Error("billing window must be primary")
	}
}

func TestAccountRecovery(t *testing.T) {
	cases := []struct{ raw, until string }{
		{`{"status":"quota_paused","quota":{"pausedWindows":["p"],"windows":[{"key":"p","resetAt":"2030-01-02T10:00:00Z"},{"key":"w","windowSeconds":604800,"resetAt":"2030-01-05T01:30:00Z"}]}}`, "2030-01-02T10:00:00Z"},
		{`{"status":"quota_exhausted","quota":{"windows":[{"limitReached":true,"accountWide":true,"resetAt":"2030-01-02T10:00:00Z"},{"limitReached":true,"accountWide":true,"resetAt":"2030-01-05T01:30:00Z"}]}}`, "2030-01-05T01:30:00Z"},
		{`{"status":"rate_limited","quota":{"rateLimitedUntil":"2030-01-03T09:00:00Z","modelRateLimits":[{"model":"gpt-x","until":"2030-01-02T10:00:00Z"}]}}`, "2030-01-03T09:00:00Z"},
		{`{"status":"rate_limited","quota":{"rateLimitReason":"error_protection","recoveryProbeRequired":true}}`, ""},
		{`{"status":"quota_paused","quota":{"pausedWindows":["p"],"windows":[{"key":"p"},{"key":"w","resetAt":"2030-01-05T01:30:00Z"}]}}`, ""},
		{`{"status":"quota_paused","quota":{"pausedWindows":["p","q"],"windows":[{"key":"p","resetAt":"2030-01-05T01:30:00Z"}]}}`, ""},
		{`{"status":"quota_exhausted","quota":{"windows":[{"accountWide":true,"limitReached":true},{"accountWide":true,"limitReached":true,"resetAt":"2030-01-05T01:30:00Z"}]}}`, ""},
		{`{"status":"quota_exhausted","quota":{"modelRateLimits":[{"model":"gpt-x","until":"2030-01-02T10:00:00Z"}],"windows":[{"accountWide":true,"usedPercent":20,"resetAt":"2030-01-05T01:30:00Z"}]}}`, ""},
		{`{"status":"quota_exhausted","quota":{"windows":[{"accountWide":false,"groupDeniedUntil":"2030-01-05T01:30:00Z"},{"accountWide":false,"groupDeniedUntil":"2030-01-03T01:30:00Z"}]}}`, "2030-01-03T01:30:00Z"},
		{`{"status":"error","errorMessage":"private"}`, ""},
	}
	for _, tc := range cases {
		a := acctDecode(acctFixture(t, tc.raw))
		if a.Available || a.Recovery == nil || a.Recovery.Until != tc.until || strings.Contains(a.Recovery.Reason, "private") {
			t.Errorf("wrong recovery for %s: %+v", tc.raw, a)
		}
	}
}

func TestAccountForecastVariants(t *testing.T) {
	for _, raw := range []string{
		`{"forecasts":[{"period":"monthly","estimatedUsd":"42.75","lowSample":true},{"period":"weekly","estimatedTokens":1500,"estimatedUsd":0}]}`,
		`{"forecasts":{"weekly":{"estimatedTokens":"1500","estimatedUsd":"0.00"},"monthly":{"estimatedUsd":42.75,"lowSample":true}}}`,
	} {
		f := parseForecast(acctFixture(t, raw))
		if f.Weekly.USD == nil || *f.Weekly.USD != 0 || *f.Weekly.Tokens != 1500 || f.Monthly.USD == nil || *f.Monthly.USD != 42.75 || !f.Monthly.LowSample || f.Monthly.Tokens != nil {
			t.Fatalf("forecast: %+v", f)
		}
	}
	for _, raw := range []string{
		`{}`, `{"forecasts":null}`, `{"forecasts":[null,{},0]}`,
		`{"forecasts":{"weekly":{"estimatedUsd":"NaN","estimatedTokens":-1,"unavailableReason":"secret"},"monthly":{"estimatedUsd":"Inf"}}}`,
	} {
		f := parseForecast(acctFixture(t, raw))
		if f.Weekly.USD != nil || f.Monthly.USD != nil || f.Weekly.Tokens != nil || f.Weekly.Reason == "" || f.Weekly.Reason == "secret" {
			t.Fatalf("invalid forecast: %+v", f)
		}
	}
}

func TestAccountCreditInventory(t *testing.T) {
	credits, err := parseCredits(acctFixture(t, `{
		"availableCount":2,"credits":[
			{"id":"private-credit","title":"private","resetType":"weekly","status":"available","expiresAt":"2030-02-02T00:30:00Z"},
			{"status":"used","expiresAt":"2030-02-01T00:30:00Z"},
			{"title":null,"status":null,"expiresAt":null}
		]}`))
	if err != nil || !credits.Supported || *credits.AvailableCount != 2 || len(credits.Items) != 2 || credits.Items[0].Title != "周额度重置卡" || credits.Items[1].ExpiresAt != "" {
		t.Fatalf("inventory: %+v %v", credits, err)
	}
	encoded, err := json.Marshal(credits)
	if err != nil || strings.Contains(string(encoded), "private") {
		t.Fatalf("unsafe credit projection: %s", encoded)
	}
	for _, raw := range []string{`{}`, `{"availableCount":2}`, `{"availableCount":-1,"credits":[]}`, `{"availableCount":1.2,"credits":[]}`, `{"availableCount":1,"credits":[null]}`} {
		if _, err := parseCredits(acctFixture(t, raw)); err == nil {
			t.Errorf("accepted invalid data %s", raw)
		}
	}
}

func TestAccountHours(t *testing.T) {
	rows := []any{}
	for i := 0; i < 24; i++ {
		rows = append(rows, obj{"requestCount": i, "label": "12-29 01:00–02:00 · private"})
	}
	accounts := []PoolAccount{{ID: "a"}, {ID: "b"}, {ID: "c"}}
	enrichPool(accounts, obj{"accountUsage": []any{obj{"id": "a", "requestBuckets": rows}}})
	if len(accounts[0].HourlyBuckets) != 24 || accounts[0].HourlyBuckets[0].Label != "01:00–02:00" {
		t.Fatal("failed to load localized native buckets")
	}
	calls := 0
	now := time.Date(2030, 5, 1, 12, 14, 20, 0, time.FixedZone("UTC+8", 8*3600))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := acctGetterFunc(func(_ context.Context, path string, q url.Values) (obj, error) {
		calls++
		cancel() // remaining hours must stay unknown, not zero
		if path != "/usage/insights/diagnostics" || q.Get("dimension") != "account" || q.Get("startTime") != "2030-05-01T04:00:00Z" || q.Get("endTime") != "2030-05-01T04:14:20Z" {
			t.Fatalf("diagnostic hour %s %v", path, q)
		}
		top := []any{obj{"key": "b", "successCount": 5, "requestCount": 6}}
		for i := 1; i < 100; i++ {
			top = append(top, obj{"key": strconv.Itoa(i), "successCount": 1})
		}
		return obj{"dimension": "account", "items": top}, nil
	})
	fillActivity(ctx, c, accounts, now)
	if calls != 1 || accounts[0].HourlyBuckets[23].Count != 23 || accounts[1].HourlyBuckets[23].Count != 5 || accounts[1].HourlyBuckets[22].Count != -1 || len(accounts[2].HourlyBuckets) != 0 {
		t.Fatalf("incorrect availability of account hours: %+v", accounts)
	}
}

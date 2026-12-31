package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Only read fields with meaning on the public dashboard. In particular, never
// propagate CPR's accountId (provider identity), credentials, notes, raw errors
// or reset credit IDs into an Account.
func acctObject(v any) obj {
	o, _ := v.(obj)
	return o
}

func acctList(v any) []any {
	values, _ := v.([]any)
	return values
}

func acctString(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func acctTime(v any) string {
	s := acctString(v)
	if _, err := time.Parse(time.RFC3339, s); err != nil {
		return ""
	}
	return s
}

// The upstream serializes dollar amounts as decimal strings and estimates
// as numbers. Retain explicit zero, including a valid zero-dollar forecast.
func acctNumber(v any) *float64 {
	var n float64
	var err error
	switch x := v.(type) {
	case float64:
		n = x
	case int:
		n = float64(x)
	case int64:
		n = float64(x)
	case string:
		n, err = strconv.ParseFloat(strings.TrimSpace(x), 64)
	case json.Number:
		n, err = x.Float64()
	default:
		return nil
	}
	if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
		return nil
	}
	return &n
}

func acctCount(v any) *int64 {
	n := acctNumber(v)
	if n == nil || *n >= 1<<63 || math.Trunc(*n) != *n {
		return nil
	}
	return ptr(int64(*n))
}

func acctInt(v any) *int {
	n := acctCount(v)
	if n == nil || *n > math.MaxInt {
		return nil
	}
	return ptr(int(*n))
}

func acctUSD(usage obj) *float64 {
	for _, entry := range acctList(usage["costs"]) {
		cost := acctObject(entry)
		if strings.EqualFold(acctString(cost["currency"]), "USD") {
			return acctNumber(cost["estimatedAmount"])
		}
	}
	return nil
}

// Do not ever serve the first page as a complete pool after a failed next
// page. The caller can retain its previous complete snapshot instead.
func acctPages(ctx context.Context, c getter, path string, visit func(obj) error) error {
	const pageSize = 100
	seen := make(map[string]bool)
	var pages, total *int
	for page := 1; page <= 10000; page++ {
		data, err := c.get(ctx, path, url.Values{
			"page": {strconv.Itoa(page)}, "pageSize": {strconv.Itoa(pageSize)},
		})
		if err != nil {
			return err
		}
		items, ok := data["items"].([]any)
		if !ok {
			return errors.New("CPR 列表格式异常")
		}
		for _, item := range items {
			row := acctObject(item)
			id := acctString(row["id"])
			if id == "" || seen[id] {
				return errors.New("CPR 列表标识缺失或重复")
			}
			seen[id] = true
			if err := visit(row); err != nil {
				return err
			}
		}
		meta := acctObject(data["page"])
		if data["page"] != nil && meta == nil {
			return errors.New("CPR 分页格式异常")
		}
		if n := acctInt(meta["page"]); meta["page"] != nil && (n == nil || *n != page) {
			return errors.New("CPR 分页顺序异常")
		}
		if raw := meta["totalPages"]; raw != nil {
			n := acctInt(raw)
			if n == nil || (pages != nil && *n != *pages) {
				return errors.New("CPR 分页总数异常或已变化")
			}
			pages = n
		}
		for _, raw := range []any{meta["total"], data["total"]} {
			if raw != nil {
				n := acctInt(raw)
				if n == nil || (total != nil && *n != *total) {
					return errors.New("CPR 账号或分组总数异常或已变化")
				}
				total = n
			}
		}
		switch {
		case total != nil && len(seen) > *total, pages != nil && *pages < page && (page != 1 || len(seen) != 0):
			return errors.New("CPR 列表超过声明范围")
		case pages != nil && *pages <= page:
			if total != nil && *total != len(seen) {
				return errors.New("CPR 账号或分组总数已变化")
			}
			return nil
		case pages == nil && total != nil && len(seen) >= *total:
			return nil
		case pages == nil && total == nil && len(items) < pageSize:
			return nil
		case len(items) == 0:
			return errors.New("CPR 分页不完整")
		}
	}
	return errors.New("CPR 列表页数异常")
}

func fetchPool(ctx context.Context, c getter) ([]PoolAccount, []Group, error) {
	accounts := []PoolAccount{}
	groups := []Group{}
	names := map[string]string{}
	err := acctPages(ctx, c, "/accounts", func(row obj) error {
		account := acctDecode(row)
		// An ungrouped account has an explicit empty array in CPR. Missing
		// membership information cannot safely bypass the hidden-group filter.
		if acctList(row["groups"]) == nil {
			return errors.New("CPR 账号分组格式异常")
		}
		for _, raw := range acctList(row["groups"]) {
			g := acctObject(raw)
			id, name := acctString(g["id"]), acctString(g["name"])
			if id == "" {
				// Never expose a potentially hidden account as ungrouped.
				return errors.New("CPR 分组标识缺失")
			}
			if !slices.Contains(account.GroupIDs, id) {
				account.GroupIDs = append(account.GroupIDs, id)
			}
			names[id] = name
		}
		accounts = append(accounts, account)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	// /accounts includes all memberships, but empty groups only appear in
	// the directory. Prefer the directory when available and tolerate older
	// upstreams without /options by deriving groups from account references.
	directoryErr := acctPages(ctx, c, "/account-groups/options", func(row obj) error {
		groups = append(groups, Group{ID: acctString(row["id"]), Name: acctString(row["name"])})
		return nil
	})
	if directoryErr != nil {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		groups = []Group{}
	}
	for _, g := range groups {
		delete(names, g.ID)
	}
	for _, account := range accounts {
		for _, id := range account.GroupIDs {
			if name, ok := names[id]; ok {
				groups = append(groups, Group{ID: id, Name: name})
				delete(names, id)
			}
		}
	}
	return accounts, groups, nil
}

var acctLabelPattern = regexp.MustCompile(`^[\pL\pN ._:/()（）×·+%\-]{1,80}$`)

func acctLabel(v any, fallback string) string {
	s := acctString(v)
	if !acctLabelPattern.MatchString(s) || strings.HasPrefix(s, "sk-") || strings.Contains(s, "://") {
		return fallback
	}
	return s
}

func acctDecode(row obj) PoolAccount {
	caps := acctObject(row["capabilities"])
	usage := acctObject(row["usage"])
	capacity := acctObject(row["capacity"])
	quota := acctObject(row["quota"])
	account := PoolAccount{
		ID: acctString(row["id"]), Name: acctString(row["name"]), Email: acctString(row["email"]),
		CanCredit: caps["resetCredits"] == true, CanForecast: caps["quotaForecast"] == true,
		CanSub: caps["subscription"] == true || caps["personalInfo"] == true || caps["resetCredits"] == true,
		Account: Account{
			Plan:      acctLabel(row["planTypeDisplay"], acctLabel(row["planType"], "未知套餐")),
			Status:    acctString(row["status"]),
			UsedSlots: acctInt(capacity["usedSlots"]), TotalSlots: acctInt(capacity["totalSlots"]),
			Tokens: acctCount(usage["totalTokens"]), RequestCount: acctCount(usage["requestCount"]),
			CostUSD: acctUSD(usage), LastUsedAt: acctTime(usage["lastUsedAt"]),
			HourlyBuckets: acctHours(usage["requestBuckets"]),
			Windows:       []Window{}, Credits: Credits{Items: []Credit{}},
		},
	}
	if v, exists := capacity["totalSlots"]; exists && v == nil {
		account.TotalSlots = ptr(0) // explicit null means unlimited in CPR
	}
	if input, cached := acctNumber(usage["inputTokens"]), acctNumber(usage["cachedInputTokens"]); input != nil && cached != nil && *input > 0 && *cached <= *input {
		account.CacheHitRate = ptr(*cached / *input * 100)
	}
	if row["enabled"] == false {
		account.Status = "disabled"
	}
	account.Credits.Supported = account.CanCredit
	switch account.Status {
	case "normal", "disabled", "quota_paused", "quota_exhausted", "error", "rate_limited":
	default:
		account.Status = "error"
	}
	account.loadWindows(quota, acctString(usage["windowKind"]))
	account.loadRecovery(quota)
	return account
}

// Keep every window. The account-wide billing window goes last because the
// primary progress bar shares its scope with usage.costs and usage.totalTokens.
func (a *PoolAccount) loadWindows(quota obj, kind string) {
	primary, best := -1, -1
	billing := -1
	for _, entry := range acctList(quota["windows"]) {
		row := acctObject(entry)
		if row == nil {
			continue
		}
		local := acctObject(row["localUsage"])
		percent := acctNumber(row["usedPercent"])
		if percent != nil && *percent > 100 {
			percent = nil
		}
		w := Window{
			Label:       acctLabel(row["labelDisplay"], acctLabel(row["windowLabelDisplay"], "额度窗口")),
			UsedPercent: percent, ResetAt: acctTime(row["resetAt"]),
			Tokens: acctCount(local["totalTokens"]), CostUSD: acctUSD(local),
		}
		seconds := acctInt(row["windowSeconds"])
		duration := 0
		if seconds != nil {
			duration = *seconds
		}
		// Mirror CPR's usage_windows: tolerate 5% drift around a week and
		// require the provider's monthly group. Labels are display text.
		const week = 7 * 86400
		weekly := duration >= week-week/20 && duration <= week+week/20
		monthly := !weekly && row["group"] == "monthly" && duration >= week
		match := false
		score := 0
		if row["accountWide"] == true {
			score += 10
			if buckets := acctHours(local["requestBuckets"]); len(buckets) > len(a.HourlyBuckets) {
				a.HourlyBuckets = buckets
			}
			if local != nil {
				switch kind {
				case "weekly":
					match = weekly && w.ResetAt != ""
				case "monthly":
					match = monthly && w.ResetAt != ""
				case "daily":
					match = duration == 86400 && row["resetAt"] == nil
				}
			}
		}
		switch {
		case weekly:
			score += 4
		case monthly:
			score += 3
		case duration >= 86400:
			score += 2
		}
		if w.UsedPercent != nil {
			score++
		}
		// Equal matching windows retain provider order, even if a later one
		// has a known percentage. Never copy account costs to a display fallback.
		if match && billing == -1 {
			billing = len(a.Windows)
		}
		if score > best {
			primary, best = len(a.Windows), score
		}
		a.Windows = append(a.Windows, w)
	}
	if billing >= 0 {
		primary = billing
	}
	if primary >= 0 && primary != len(a.Windows)-1 {
		w := a.Windows[primary]
		copy(a.Windows[primary:], a.Windows[primary+1:])
		a.Windows[len(a.Windows)-1] = w
	}
	if billing >= 0 {
		w := &a.Windows[len(a.Windows)-1]
		if w.Tokens == nil {
			w.Tokens = a.Tokens
		}
		if w.CostUSD == nil {
			w.CostUSD = a.CostUSD
		}
	}
}

func acctBoundary(existing, candidate string, latest bool) string {
	if candidate == "" {
		return existing
	}
	a, _ := time.Parse(time.RFC3339, existing)
	b, _ := time.Parse(time.RFC3339, candidate)
	if existing == "" || (latest && b.After(a)) || (!latest && b.Before(a)) {
		return candidate
	}
	return existing
}

func (a *PoolAccount) loadRecovery(quota obj) {
	a.Available = a.Status == "normal"
	if a.Available {
		return
	}
	r := &Recovery{ModelLimits: []ModelLimit{}}
	a.Recovery = r
	// CPR errorMessage and protection rules can contain arbitrary operator
	// content. Use local descriptions and only typed model names / times.
	switch a.Status {
	case "disabled":
		r.Reason = "账号已停用"
		return
	case "error":
		r.Reason = "账号异常，等待管理员处理"
		return
	case "rate_limited":
		r.Until = acctTime(quota["rateLimitedUntil"])
		r.Reason = "上游临时限流"
		if quota["rateLimitReason"] == "error_protection" {
			r.Reason = "错误保护冷却中"
			if quota["recoveryProbeRequired"] == true {
				r.Reason = "冷却结束后等待恢复探测"
			}
		}
	case "quota_paused":
		r.Reason = "本周期已达到配置的用量上限"
	case "quota_exhausted":
		r.Reason = "账号额度已耗尽"
	}
	var earliestModel string
	addLimit := func(model, until string) {
		if model == "" {
			return
		}
		limit := ModelLimit{Model: model, Until: until}
		if !slices.Contains(r.ModelLimits, limit) {
			r.ModelLimits = append(r.ModelLimits, limit)
			earliestModel = acctBoundary(earliestModel, until, false)
		}
	}
	for _, entry := range acctList(quota["modelRateLimits"]) {
		v := acctObject(entry)
		addLimit(acctLabel(v["model"], "受限模型"), acctTime(v["until"]))
	}
	paused := acctList(quota["pausedWindows"])
	unmatched := make(map[string]bool)
	for _, key := range paused {
		unmatched[acctString(key)] = true
	}
	var limitingReset, earliestGroup string
	unknownReset, allGroupsDenied := false, true
	for _, entry := range acctList(quota["windows"]) {
		w := acctObject(entry)
		if denial := acctTime(w["groupDeniedUntil"]); denial != "" && w["accountWide"] == false {
			addLimit(acctLabel(w["limitName"], acctLabel(w["labelDisplay"], "受限模型组")), denial)
			earliestGroup = acctBoundary(earliestGroup, denial, false)
		} else {
			allGroupsDenied = false
		}
		key := acctString(w["key"])
		pausedHere := key != "" && unmatched[key]
		if pausedHere {
			delete(unmatched, key)
		}
		exhaustedHere := w["limitReached"] == true
		if pct := acctNumber(w["usedPercent"]); pct != nil && *pct == 100 && w["limitReached"] == nil {
			exhaustedHere = true
		}
		if pausedHere || a.Status == "quota_exhausted" && exhaustedHere && w["accountWide"] == true {
			// The account cannot resume while another blocking window remains.
			reset := acctTime(w["resetAt"])
			unknownReset = unknownReset || reset == ""
			limitingReset = acctBoundary(limitingReset, reset, true)
		}
	}
	// A missing blocker or an unknown reset makes an account-wide ETA
	// unreliable. A different window's reset or a model cooldown cannot fill it.
	if unknownReset || len(unmatched) > 0 {
		limitingReset = ""
	} else if a.Status == "quota_exhausted" && allGroupsDenied && len(paused) == 0 {
		limitingReset = earliestGroup
	}
	if a.Status == "rate_limited" && r.Until == "" && acctString(quota["rateLimitReason"]) == "" && len(r.ModelLimits) > 0 {
		// CPR reports a model-only cooldown as rate_limited, yet the rest
		// of the account is still available unless independently paused.
		a.Available = len(paused) == 0 && quota["limitReached"] != true
		r.Reason = "部分模型受限"
		r.Until = earliestModel
		if !a.Available {
			r.Reason = "部分模型受限，账号已达到用量上限"
			r.Until = limitingReset
		}
	}
	if a.Status == "quota_paused" || a.Status == "quota_exhausted" {
		r.Until = limitingReset
	}
}

func acctUnavailable(v any) string {
	// v3.70 returns a fixed set of reasons. Unknown forks may instead
	// include raw HTTP failures, so never copy arbitrary exception text.
	switch acctString(v) {
	case "缺少可归属整个账号的周/月额度窗口":
		return "无账号级周/月窗口"
	case "额度窗口已过期或无效，请刷新账号额度":
		return "额度窗口已失效"
	case "缺少本周期的额度快照，请刷新账号额度":
		return "缺少本周期快照"
	case "额度回落或记录不连续，正在重新积累配对样本":
		return "正在重新积累样本"
	case "周期初记录不完整，正在积累至少 5 个百分点的配对观测":
		return "周期初记录不完整"
	case "已用比例未知，请刷新账号额度":
		return "已用比例未知"
	case "本周期没有网关用量记录，无法预测额度":
		return "本周期暂无用量"
	case "有效额度进度不足 5 个百分点或采样边界无效", "样本不足":
		return "有效样本不足"
	case "本周期缺少可用于估算的 Token 或费用数据":
		return "缺少用量或费用"
	default:
		return "暂无有效预测"
	}
}

func parseForecast(data obj) Forecast {
	var weekly, monthly obj
	// 3.70 emits an array. Some versions instead use {weekly, monthly}.
	// Never infer the period from position, even when only one entry exists.
	switch predictions := data["forecasts"].(type) {
	case []any:
		for _, raw := range predictions {
			entry := acctObject(raw)
			switch acctString(entry["period"]) {
			case "weekly":
				weekly = entry
			case "monthly":
				monthly = entry
			}
		}
	case obj:
		weekly, monthly = acctObject(predictions["weekly"]), acctObject(predictions["monthly"])
	}
	project := func(v obj) Projection {
		p := Projection{
			Tokens: acctCount(v["estimatedTokens"]), USD: acctNumber(v["estimatedUsd"]),
			LowSample: v["lowSample"] == true,
		}
		if p.Tokens == nil && p.USD == nil {
			p.Reason = acctUnavailable(v["unavailableReason"])
		}
		return p
	}
	return Forecast{Weekly: project(weekly), Monthly: project(monthly)}
}

func parseCredits(data obj) (Credits, error) {
	n := acctInt(data["availableCount"])
	rows, ok := data["credits"].([]any)
	if n == nil || !ok {
		return Credits{}, errors.New("重置卡库存格式异常")
	}
	result := Credits{Supported: true, AvailableCount: n, Items: []Credit{}}
	for _, row := range rows {
		v := acctObject(row)
		if v == nil {
			return Credits{}, errors.New("重置卡明细格式异常")
		}
		switch strings.ToLower(acctString(v["status"])) {
		case "", "available":
		default:
			continue
		}
		title := "额度重置卡"
		switch strings.ToLower(acctString(v["resetType"])) {
		case "weekly", "week":
			title = "周额度重置卡"
		case "monthly", "month":
			title = "月额度重置卡"
		case "5h", "five_hour", "five_hours":
			title = "5 小时额度重置卡"
		}
		switch acctString(v["title"]) {
		case "周额度重置卡", "月额度重置卡", "5 小时额度重置卡":
			title = acctString(v["title"])
		}
		expires := acctTime(v["expiresAt"])
		if expires == "" && v["expiresAt"] != nil && v["expiresAt"] != "" {
			return Credits{}, errors.New("重置卡到期时间格式异常")
		}
		result.Items = append(result.Items, Credit{Title: title, ExpiresAt: expires})
	}
	return result, nil
}

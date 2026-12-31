package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"
)

// ==================== CPR v3.71.0 实时队列（POST /api/admin/queues） ====================

func fetchQueues(ctx context.Context, c cprClient, pool []PoolAccount, hiddenGroups []string) {
	var ids []string
	index := make(map[string]int, len(pool))
	for i := range pool {
		if hidden(pool[i].GroupIDs, hiddenGroups) {
			continue
		}
		ids = append(ids, pool[i].ID)
		index[pool[i].ID] = i
	}
	if len(ids) == 0 {
		return
	}
	const batchLimit = 200
	for start := 0; start < len(ids); start += batchLimit {
		end := min(start+batchLimit, len(ids))
		data, err := c.post(ctx, "/queues", obj{"accountIds": ids[start:end]})
		if err != nil {
			// Older CPR versions (< v3.71.0) return 404/405. Gracefully skip queues.
			return
		}
		for id, q := range parseQueues(data) {
			if idx, ok := index[id]; ok {
				copyQ := q
				pool[idx].Queue = &copyQ
			}
		}
	}
}

func parseQueues(data obj) map[string]AccountQueue {
	out := map[string]AccountQueue{}
	for _, entry := range acctList(data["accounts"]) {
		row := acctObject(entry)
		id := acctString(row["accountId"])
		if id == "" {
			continue
		}
		ord := acctObject(row["ordinary"])
		res := acctObject(row["reserved"])
		out[id] = AccountQueue{
			Ordinary: QueueCounts{
				Waiting:  acctInt(ord["waiting"]),
				InFlight: acctInt(ord["inFlight"]),
			},
			Reserved: QueueCounts{
				Waiting:  acctInt(res["waiting"]),
				InFlight: acctInt(res["inFlight"]),
			},
		}
	}
	return out
}

// ==================== CPR v3.71.0 订阅与付款逾期（GET /api/admin/accounts/subscription） ====================

type subRow struct {
	Data    Subscription
	HasData bool
	Attempt time.Time
	Failed  bool
}
type subCache struct {
	Source       string
	Rows         map[string]subRow
	Last, Manual time.Time
	Unsupported  bool
	Logs         []string
}

func newSubs(source string) subCache {
	return subCache{Source: source, Rows: map[string]subRow{}, Logs: []string{}}
}

type subJob struct {
	source string
	ids    []string
}

func acctBool(v any) *bool {
	b, ok := v.(bool)
	if !ok {
		return nil
	}
	return &b
}

func parseSubscription(data obj) (Subscription, bool) {
	if data == nil {
		return Subscription{Supported: true}, false
	}
	sub := Subscription{
		Supported:       true,
		PlanType:        acctString(data["planType"]),
		IsActive:        acctBool(data["isActive"]),
		IsDelinquent:    acctBool(data["isDelinquent"]),
		DelinquentSince: acctTime(data["delinquentSince"]),
		GraceEndsAt:     acctTime(data["graceEndsAt"]),
		StartsAt:        acctTime(data["startsAt"]),
		ExpiresAt:       acctTime(data["expiresAt"]),
		WillRenew:       acctBool(data["willRenew"]),
		BillingPeriod:   acctString(data["billingPeriod"]),
	}
	has := sub.PlanType != "" || sub.ExpiresAt != "" || sub.IsActive != nil || sub.IsDelinquent != nil || sub.WillRenew != nil
	return sub, has
}

func (a *app) subNote(format string, args ...any) {
	e := time.Now().Format("01-02 15:04:05") + " · " + fmt.Sprintf(format, args...)
	a.subs.Logs = append([]string{e}, a.subs.Logs...)
	if len(a.subs.Logs) > 30 {
		a.subs.Logs = a.subs.Logs[:30]
	}
}

func subEligible(p PoolAccount, s settings) bool {
	return p.CanSub && p.Status != "disabled" && p.Status != "error" && !hidden(p.GroupIDs, s.Hidden)
}

func (a *app) subDueTime(id string) time.Time {
	row := a.subs.Rows[id]
	return row.Attempt.Add(time.Duration(a.cfg.subHoursOrDefault()) * time.Hour)
}

func (a *app) nextSubSync() string {
	if a.subs.Unsupported || a.cfg.subModeOrDefault() == "hidden" {
		return ""
	}
	var earliest time.Time
	for _, p := range a.view.Pool {
		if !subEligible(p, a.cfg) {
			continue
		}
		t := a.subDueTime(p.ID)
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	if !earliest.IsZero() && earliest.Before(time.Now()) {
		earliest = time.Now()
	}
	return stamp(earliest)
}

func (a *app) startSubscriptions(manual bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.subStatus.Running {
		return errors.New("订阅错峰同步正在进行，请勿重复提交")
	}
	if !a.cfg.configured() || a.stale {
		return errors.New("请等待 CPR 账号列表同步成功")
	}
	if !manual && (a.subs.Unsupported || a.cfg.subModeOrDefault() == "hidden") {
		return nil
	}
	now := time.Now()
	if manual && now.Sub(a.subs.Manual) < time.Minute {
		return errors.New("操作过于频繁，请至少间隔一分钟")
	}
	job := subJob{source: a.cfg.Source}
	for _, p := range a.view.Pool {
		if subEligible(p, a.cfg) && (manual || !now.Before(a.subDueTime(p.ID))) {
			job.ids = append(job.ids, p.ID)
		}
	}
	if len(job.ids) == 0 {
		return errors.New("暂无可同步订阅状态的公开账号")
	}
	if manual {
		a.subs.Manual = now
		a.subs.Unsupported = false
	}
	a.subStatus = syncStatus{Running: true, Total: len(job.ids)}
	a.subNote("%s订阅同步开始，共 %d 个账号", map[bool]string{true: "手动", false: "自动"}[manual], len(job.ids))
	a.subJobs <- job
	return nil
}

func (a *app) subWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-a.subJobs:
			a.processSubscriptions(ctx, job)
		}
	}
}

func (a *app) processSubscriptions(ctx context.Context, j subJob) {
	success := 0
	unsupported := false
	for i, id := range j.ids {
		if i > 0 && !pause(ctx, a.subGap()) {
			break
		}
		if ctx.Err() != nil {
			break
		}
		a.mu.Lock()
		if a.cfg.Source != j.source || a.stale {
			a.mu.Unlock()
			break
		}
		current := false
		for _, p := range a.view.Pool {
			if id == p.ID {
				current = subEligible(p, a.cfg)
				break
			}
		}
		if !current {
			a.subStatus.Done++
			a.mu.Unlock()
			continue
		}
		c := a.client(a.cfg)
		// Persist Attempt BEFORE hitting upstream so crash/restart never double-queries OpenAI.
		row := a.subs.Rows[id]
		row.Attempt = time.Now()
		row.Failed = true
		a.subs.Rows[id] = row
		if a.store.save("subscriptions.bin", a.subs) != nil {
			a.subNote("无法保存订阅请求时间，本轮已暂停")
			a.mu.Unlock()
			break
		}
		a.mu.Unlock()

		data, err := c.getNullable(ctx, "/accounts/subscription", url.Values{"accountId": {id}})
		var parsed Subscription
		var hasData bool
		if err == nil {
			parsed, hasData = parseSubscription(data)
		}

		a.mu.Lock()
		if a.cfg.Source != j.source {
			a.mu.Unlock()
			break
		}
		if errors.Is(err, errUnsupported) {
			a.subs.Unsupported = true
			unsupported = true
			a.subNote("当前 CPR 版本暂不支持订阅接口（需 v3.71.0+），已自动跳过")
			_ = a.store.save("subscriptions.bin", a.subs)
			a.mu.Unlock()
			break
		}
		if err == nil {
			parsed.SyncedAt = stamp(time.Now())
			row.Data = parsed
			row.HasData = hasData
			row.Failed = false
			success++
		} else {
			a.subNote("第 %d 个账号订阅同步失败，保留上次记录", i+1)
		}
		a.subs.Rows[id] = row
		a.subStatus.Done++
		writeErr := a.store.save("subscriptions.bin", a.subs)
		if writeErr != nil {
			a.subNote("订阅结果落盘失败，本轮已暂停")
		}
		a.mu.Unlock()
		if writeErr != nil {
			break
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.subStatus.Running = false
	if a.cfg.Source != j.source {
		return
	}
	if !unsupported {
		a.subs.Last = time.Now()
		a.subNote("订阅错峰同步结束，成功 %d/%d", success, len(j.ids))
	}
	if a.store.save("subscriptions.bin", a.subs) != nil {
		a.subNote("订阅状态日志保存失败")
	}
}

func (a *app) subView(p PoolAccount, now time.Time) *Subscription {
	if !p.CanSub || a.subs.Unsupported || a.cfg.subModeOrDefault() == "hidden" {
		return nil
	}
	row, ok := a.subs.Rows[p.ID]
	if !ok || !row.HasData {
		return nil
	}
	out := row.Data
	out.Supported = true
	out.Stale = row.Failed || now.After(a.subDueTime(p.ID))
	return &out
}

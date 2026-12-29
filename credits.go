package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"time"
)

type creditRow struct {
	Inventory Credits
	Attempt   time.Time
	Failed    bool
}
type creditCache struct {
	Source       string
	Rows         map[string]creditRow
	Last, Manual time.Time
	Logs         []string
}

func newCredits(source string) creditCache {
	return creditCache{Source: source, Rows: map[string]creditRow{}, Logs: []string{}}
}

type syncStatus struct {
	Running bool `json:"running"`
	Done    int  `json:"done"`
	Total   int  `json:"total"`
}
type creditJob struct {
	source string
	ids    []string
}

func defaultGap() time.Duration { return time.Duration(6+rand.IntN(7)) * time.Second }
func (a *app) note(format string, args ...any) {
	e := time.Now().Format("01-02 15:04:05") + " · " + fmt.Sprintf(format, args...)
	a.credits.Logs = append([]string{e}, a.credits.Logs...)
	if len(a.credits.Logs) > 30 {
		a.credits.Logs = a.credits.Logs[:30]
	}
}
func eligible(p PoolAccount, s settings) bool {
	return p.CanCredit && p.Status != "disabled" && p.Status != "error" && !hidden(p.GroupIDs, s.Hidden)
}
func (a *app) dueTime(id string) time.Time {
	row := a.credits.Rows[id]
	return row.Attempt.Add(time.Duration(a.cfg.CreditHours) * time.Hour)
}
func (a *app) nextSync() string {
	var earliest time.Time
	for _, p := range a.view.Pool {
		if !eligible(p, a.cfg) {
			continue
		}
		t := a.dueTime(p.ID)
		if earliest.IsZero() || t.Before(earliest) {
			earliest = t
		}
	}
	if !earliest.IsZero() && earliest.Before(time.Now()) {
		earliest = time.Now()
	}
	return stamp(earliest)
}
func (a *app) startCredits(manual bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status.Running {
		return errors.New("错峰同步正在进行，请勿重复提交")
	}
	if !a.cfg.configured() || a.stale {
		return errors.New("请等待 CPR 账号列表同步成功")
	}
	now := time.Now()
	if manual && now.Sub(a.credits.Manual) < time.Minute {
		return errors.New("操作过于频繁，请至少间隔一分钟")
	}
	job := creditJob{source: a.cfg.Source}
	for _, p := range a.view.Pool {
		if eligible(p, a.cfg) && (manual || !now.Before(a.dueTime(p.ID))) {
			job.ids = append(job.ids, p.ID)
		}
	}
	if len(job.ids) == 0 {
		return errors.New("暂无可同步重置卡的公开账号")
	}
	if manual {
		a.credits.Manual = now
	}
	a.status = syncStatus{Running: true, Total: len(job.ids)}
	a.note("%s同步开始，共 %d 个账号", map[bool]string{true: "手动", false: "自动"}[manual], len(job.ids))
	a.creditJobs <- job
	return nil
}
func (a *app) creditWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case job := <-a.creditJobs:
			a.processCredits(ctx, job)
		}
	}
}
func (a *app) processCredits(ctx context.Context, j creditJob) {
	success := 0
	for i, id := range j.ids {
		if i > 0 && !pause(ctx, a.creditGap()) {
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
				current = eligible(p, a.cfg)
				break
			}
		}
		if !current {
			a.status.Done++
			a.mu.Unlock()
			continue
		}
		c := a.client(a.cfg)
		// Persist BEFORE the request. Restarting after a timeout or crash must
		// never cause a second automatic request during the same cooldown.
		row := a.credits.Rows[id]
		row.Attempt = time.Now()
		row.Failed = true
		a.credits.Rows[id] = row
		if a.store.save("credits.bin", a.credits) != nil {
			a.note("无法保存请求时间，本轮已暂停")
			a.mu.Unlock()
			break
		}
		a.mu.Unlock()
		data, err := c.get(ctx, "/accounts/reset-credits", url.Values{"accountId": {id}})
		var result Credits
		if err == nil {
			result, err = parseCredits(data)
		}
		a.mu.Lock()
		if a.cfg.Source != j.source {
			a.mu.Unlock()
			break
		}
		if err == nil {
			result.SyncedAt = stamp(time.Now())
			row.Inventory = result
			row.Failed = false
			success++
		} else {
			a.note("第 %d 个账号同步失败，保留上次库存", i+1)
		}
		a.credits.Rows[id] = row
		a.status.Done++
		writeErr := a.store.save("credits.bin", a.credits)
		if writeErr != nil {
			a.note("同步结果落盘失败，本轮已暂停")
		}
		a.mu.Unlock()
		if writeErr != nil {
			break
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status.Running = false
	if a.cfg.Source != j.source {
		return
	}
	a.credits.Last = time.Now()
	a.note("错峰同步结束，成功 %d/%d", success, len(j.ids))
	if a.store.save("credits.bin", a.credits) != nil {
		a.note("状态日志保存失败")
	}
}
func (a *app) inventory(p PoolAccount, now time.Time) Credits {
	if !p.CanCredit {
		return Credits{Items: []Credit{}}
	}
	row := a.credits.Rows[p.ID]
	out := row.Inventory
	out.Supported = true
	out.Stale = row.Failed || now.After(a.dueTime(p.ID))
	out.Items = []Credit{}
	expired := 0
	for _, item := range row.Inventory.Items {
		t, err := time.Parse(time.RFC3339, item.ExpiresAt)
		if err == nil && !t.After(now) {
			expired++
			continue
		}
		out.Items = append(out.Items, item)
	}
	if out.AvailableCount != nil {
		out.AvailableCount = ptr(max(0, *out.AvailableCount-expired))
	}
	return out
}

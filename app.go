package main

import (
	"context"
	"crypto/rand"
	"errors"
	"log"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"
)

const defaultTitle = "CPR 账号池全景"

type presentation struct {
	Title        string   `json:"title"`
	NameMode     string   `json:"nameMode"`
	Hidden       []string `json:"hiddenGroups"`
	ShowTotals   bool     `json:"showGatewayTotals"`
	CacheSeconds int      `json:"cacheSeconds"`
	CreditHours  int      `json:"creditHours"`
	SubMode      string   `json:"subMode"`
	SubHours     int      `json:"subHours"`
	ShowQueues   *bool    `json:"showQueues"`
}

func (p presentation) subModeOrDefault() string {
	switch p.SubMode {
	case "full", "alert_only", "hidden":
		return p.SubMode
	default:
		return "full"
	}
}
func (p presentation) subHoursOrDefault() int {
	if p.SubHours >= 1 && p.SubHours <= 168 {
		return p.SubHours
	}
	return 24
}
func (p presentation) queuesEnabled() bool {
	return p.ShowQueues == nil || *p.ShowQueues
}
func (p presentation) normalized() presentation {
	out := p
	out.SubMode = p.subModeOrDefault()
	out.SubHours = p.subHoursOrDefault()
	out.ShowQueues = ptr(p.queuesEnabled())
	if out.Hidden == nil {
		out.Hidden = []string{}
	}
	return out
}

type settings struct {
	presentation
	URL, Key, Source string
	Password         verifier
}

func (s settings) configured() bool { return s.URL != "" && s.Key != "" }

type snapshot struct {
	Source     string
	At         time.Time
	DayStart   time.Time
	Pool       []PoolAccount
	Groups     []Group
	Metrics    Metrics
	Incomplete bool
}
type app struct {
	mu         sync.RWMutex
	store      *vault
	cfg        settings
	view       snapshot
	stale      bool
	http       *http.Client
	history    historyClient
	wake       chan struct{}
	credits    creditCache
	status     syncStatus
	creditJobs chan creditJob
	creditGap  func() time.Duration
	subs       subCache
	subStatus  syncStatus
	subJobs    chan subJob
	subGap     func() time.Duration
	auth       authState
}

func openApp(dir, password string) (*app, error) {
	v, err := openVault(dir)
	if err != nil {
		return nil, err
	}
	a := &app{
		store: v, http: newHTTP(), wake: make(chan struct{}, 1),
		creditJobs: make(chan creditJob, 1), creditGap: defaultGap,
		subJobs: make(chan subJob, 1), subGap: defaultGap,
		auth: newAuth(), stale: true,
	}
	ready := false
	defer func() {
		if !ready {
			v.lock.Close()
		}
	}()
	err = v.load("settings.bin", &a.cfg)
	if errors.Is(err, os.ErrNotExist) {
		a.cfg = settings{Source: rand.Text(), presentation: presentation{
			Title: defaultTitle, NameMode: "code", Hidden: []string{},
			CacheSeconds: 5, CreditHours: 24,
			SubMode: "full", SubHours: 24, ShowQueues: ptr(true),
		}}
	} else if err != nil {
		return nil, err
	}
	a.cfg.presentation = a.cfg.presentation.normalized()
	if a.cfg.Password.Hash == "" && password != "" {
		if !validPassword(password) {
			return nil, errors.New("初始密码请设置为 12 到 256 个字符")
		}
		a.cfg.Password = makeVerifier(password)
		if err = v.save("settings.bin", a.cfg); err != nil {
			return nil, err
		}
	}
	if err = v.load("snapshot.bin", &a.view); err != nil || a.view.Source != a.cfg.Source {
		if err != nil && !os.IsNotExist(err) {
			log.Print("上次首页缓存不可读，将重新拉取")
		}
		a.view = snapshot{}
	}
	err = v.load("credits.bin", &a.credits)
	if err != nil && !os.IsNotExist(err) {
		return nil, errors.New("重置卡持久化记录异常，请恢复缓存文件，防止重复查询")
	}
	if a.credits.Source != a.cfg.Source || a.credits.Rows == nil {
		a.credits = newCredits(a.cfg.Source)
	}
	err = v.load("subscriptions.bin", &a.subs)
	if err != nil && !os.IsNotExist(err) {
		return nil, errors.New("订阅持久化记录异常，请恢复缓存文件，防止重复查询")
	}
	if a.subs.Source != a.cfg.Source || a.subs.Rows == nil {
		a.subs = newSubs(a.cfg.Source)
	}
	ready = true
	return a, nil
}
func (a *app) client(s settings) cprClient { return cprClient{s.URL, s.Key, a.http} }
func (a *app) notify() {
	select {
	case a.wake <- struct{}{}:
	default:
	}
}
func (a *app) run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { a.creditWorker(ctx) })
	wg.Go(func() { a.subWorker(ctx) })
	defer wg.Wait()
	for ctx.Err() == nil {
		a.mu.RLock()
		cfg := a.cfg
		a.mu.RUnlock()
		if cfg.configured() {
			a.refresh(ctx, cfg)
			if ctx.Err() == nil {
				a.startCredits(false)
				a.startSubscriptions(false)
			}
		}
		a.mu.RLock()
		delay := time.Duration(a.cfg.CacheSeconds) * time.Second
		a.mu.RUnlock()
		select {
		case <-ctx.Done():
			return
		case <-a.wake:
		case <-time.After(delay):
		}
	}
}

// Single flight by construction. Only this worker contacts ordinary CPR APIs.
// The public handler never waits for a network operation.
func (a *app) refresh(parent context.Context, s settings) {
	ctx, cancel := context.WithTimeout(parent, 45*time.Second)
	defer cancel()
	now := time.Now()
	c := a.client(s)
	var m Metrics
	var dashboard obj
	var metricsErr error
	var wg sync.WaitGroup
	wg.Go(func() { m, dashboard, metricsErr = fetchMetrics(ctx, c, now) })
	pool, groups, err := fetchPool(ctx, c)
	if err != nil {
		cancel()
	}
	wg.Wait()
	if parent.Err() != nil {
		return
	}
	a.mu.Lock()
	if a.cfg.Source != s.Source || a.cfg.Key != s.Key {
		a.mu.Unlock()
		return
	}
	if err != nil {
		a.stale = true
		a.mu.Unlock()
		log.Println("CPR 账号列表更新失败，保留上次快照")
		return
	}
	prev := a.view
	a.mu.Unlock()
	ensureGroups(pool, &groups)
	enrichPool(pool, dashboard)
	if prev.Source != s.Source || a.history.entries == nil {
		a.history = historyClient{c, make(map[string]historyEntry)}
	}
	a.history.getter = c
	incomplete := metricsErr != nil
	dayStart := metricDayStart(dashboard)
	sameDay := prev.At.Local().Format(time.DateOnly) == now.Format(time.DateOnly)
	if !dayStart.IsZero() && !prev.DayStart.IsZero() {
		sameDay = dayStart.Equal(prev.DayStart)
	} else if dayStart.IsZero() && !prev.DayStart.IsZero() {
		sameDay = !now.Before(prev.DayStart) && now.Before(prev.DayStart.Add(24*time.Hour))
		if sameDay {
			dayStart = prev.DayStart
		}
	}
	if metricsErr != nil && sameDay {
		if dashboard == nil {
			m = prev.Metrics
		} else {
			if m.CostUSD == nil {
				m.CostUSD = prev.Metrics.CostUSD
				m.Delta = prev.Metrics.Delta
			}
			if m.P50 == nil {
				m.P50 = prev.Metrics.P50
			}
		}
	}
	if sameDay && prev.Metrics.PeakRPM != nil && (m.PeakRPM == nil || *prev.Metrics.PeakRPM > *m.PeakRPM) {
		m.PeakRPM = prev.Metrics.PeakRPM
	}
	if m.CurrentRPM != nil && (m.PeakRPM == nil || *m.CurrentRPM > *m.PeakRPM) {
		m.PeakRPM = m.CurrentRPM
	}

	old := make(map[string]PoolAccount, len(prev.Pool))
	for _, p := range prev.Pool {
		old[p.ID] = p
	}
	var failed bool
	wg.Go(func() { failed = forecasts(ctx, c, pool, old, s) })
	if s.queuesEnabled() {
		wg.Go(func() { fetchQueues(ctx, c, pool, s.Hidden) })
	}
	// fillActivity only changes hourly buckets. Do not race with projections.
	fillActivity(ctx, a.history, pool, now)
	wg.Wait()
	for i := range pool {
		p := &pool[i]
		if len(p.HourlyBuckets) == 0 && now.Truncate(time.Hour).Equal(prev.At.Truncate(time.Hour)) {
			p.HourlyBuckets = old[p.ID].HourlyBuckets
		}
	}
	if parent.Err() != nil {
		return
	}
	view := snapshot{Source: s.Source, At: now, DayStart: dayStart, Pool: pool, Groups: groups, Metrics: m, Incomplete: incomplete || failed}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.Source != s.Source || a.cfg.Key != s.Key {
		return
	}
	a.view = view
	a.stale = false
	if err := a.store.save("snapshot.bin", view); err != nil {
		log.Print("首页快照持久化失败")
	}
}
func forecasts(ctx context.Context, c getter, accounts []PoolAccount, old map[string]PoolAccount, s settings) bool {
	var mu sync.Mutex
	failed := false
	limit := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i := range accounts {
		p := &accounts[i]
		if !p.CanForecast || hidden(p.GroupIDs, s.Hidden) {
			continue
		}
		limit <- struct{}{}
		wg.Go(func() {
			defer func() { <-limit }()
			data, err := c.get(ctx, "/accounts/quota-forecast", url.Values{"accountId": {p.ID}})
			if err != nil {
				p.Forecast = old[p.ID].Forecast
				mu.Lock()
				failed = true
				mu.Unlock()
				return
			}
			p.Forecast = parseForecast(data)
		})
	}
	wg.Wait()
	return failed
}

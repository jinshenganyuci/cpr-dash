package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestQueuesAndSubscriptionsV371(t *testing.T) {
	dir := t.TempDir()
	key := rand.Text()
	var subHits atomic.Int32
	var queueHits atomic.Int32

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-API-Key") != key {
			w.WriteHeader(401)
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/admin/accounts":
			reply(w, 200, obj{"code": 200, "data": obj{
				"items": []obj{
					{
						"id": "a1", "name": "Pro A", "email": "a1@example.org", "planType": "pro", "status": "normal",
						"capacity": obj{"usedSlots": 3, "totalSlots": 3},
						"groups":   []obj{{"id": "g1", "name": "Pro20x"}},
						"capabilities": obj{"resetCredits": true, "quotaForecast": false, "personalInfo": true},
					},
					{
						"id": "a2", "name": "Biz B", "email": "a2@example.org", "planType": "self_serve_business_prolite", "status": "normal",
						"capacity": obj{"usedSlots": 20, "totalSlots": 20},
						"groups":   []obj{{"id": "g1", "name": "Pro20x"}},
						"capabilities": obj{"resetCredits": true, "quotaForecast": false, "personalInfo": true},
					},
				},
				"page": obj{"page": 1, "totalPages": 1},
			}})
		case r.Method == "GET" && r.URL.Path == "/api/admin/account-groups":
			reply(w, 200, obj{"code": 200, "data": obj{"items": []obj{{"id": "g1", "name": "Pro20x"}}, "page": obj{"page": 1, "totalPages": 1}}})
		case r.Method == "POST" && r.URL.Path == "/api/admin/queues":
			queueHits.Add(1)
			reply(w, 200, obj{"code": 200, "data": obj{
				"accounts": []obj{
					{"accountId": "a1", "ordinary": obj{"waiting": 4, "inFlight": 3}, "reserved": obj{"waiting": 0, "inFlight": 0}},
					{"accountId": "a2", "ordinary": obj{"waiting": 5, "inFlight": 20}, "reserved": obj{"waiting": 1, "inFlight": 2}},
				},
				"clientKeys": []obj{},
			}})
		case r.Method == "GET" && r.URL.Path == "/api/admin/accounts/subscription":
			subHits.Add(1)
			id := r.URL.Query().Get("accountId")
			if id == "a1" {
				reply(w, 200, obj{"code": 200, "data": obj{
					"planType":      "pro",
					"isActive":      true,
					"isDelinquent":  false,
					"startsAt":      "2026-12-18T00:00:00Z",
					"expiresAt":     "2027-01-18T00:00:00Z",
					"willRenew":     true,
					"billingPeriod": "monthly",
				}})
				return
			}
			reply(w, 200, obj{"code": 200, "data": obj{
				"planType":        "self_serve_business_prolite",
				"isActive":        true,
				"isDelinquent":    true,
				"delinquentSince": "2026-12-29T14:20:00Z",
				"graceEndsAt":     "2027-01-02T14:20:00Z",
				"startsAt":        "2026-11-29T00:00:00Z",
				"expiresAt":       "2026-12-29T00:00:00Z",
				"willRenew":       true,
				"billingPeriod":   "monthly",
			}})
		case r.Method == "GET" && r.URL.Path == "/api/admin/dashboard/summary":
			reply(w, 200, obj{"code": 200, "data": obj{"cards": obj{}, "healthTimeline": obj{"points": []obj{}}}})
		case r.Method == "GET" && r.URL.Path == "/api/admin/usage/records/summary":
			reply(w, 200, obj{"code": 200, "data": obj{"logicalRequests": obj{"requestCount": 10}}})
		case r.Method == "GET" && r.URL.Path == "/api/admin/usage/insights/performance":
			reply(w, 200, obj{"code": 200, "data": obj{"data": obj{"summary": obj{"p50": 35.0}}}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()

	a, err := openApp(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if a.cfg.CacheSeconds != 5 || a.cfg.subModeOrDefault() != "full" || !a.cfg.queuesEnabled() {
		t.Fatalf("unexpected defaults: cache=%d subMode=%s queues=%v", a.cfg.CacheSeconds, a.cfg.SubMode, a.cfg.queuesEnabled())
	}
	a.http = upstream.Client()
	a.subGap = func() time.Duration { return 0 }
	a.cfg.URL = upstream.URL
	a.cfg.Key = key
	if err := a.store.save("settings.bin", a.cfg); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	go a.subWorker(ctx)
	a.refresh(ctx, a.cfg)

	if queueHits.Load() != 1 {
		t.Fatalf("expected 1 batch queue fetch, got %d", queueHits.Load())
	}
	if err := a.startSubscriptions(false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.RLock()
		done := !a.subStatus.Running && a.subStatus.Done == 2
		a.mu.RUnlock()
		if done {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	a.store.lock.Close()

	if subHits.Load() != 2 {
		t.Fatalf("expected 2 subscription queries, got %d", subHits.Load())
	}

	// Reopen from disk and confirm subscriptions.bin + queues persisted cleanly without re-querying.
	b, err := openApp(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	defer b.store.lock.Close()
	view := b.dashboard(time.Now())
	if len(view.Accounts) != 2 {
		t.Fatalf("expected 2 accounts, got %d", len(view.Accounts))
	}
	var gotDelinquent, gotWaiting bool
	for _, acct := range view.Accounts {
		if acct.Queue != nil && acct.Queue.Ordinary.Waiting != nil && *acct.Queue.Ordinary.Waiting == 4 {
			gotWaiting = true
		}
		if acct.Subscription != nil && acct.Subscription.IsDelinquent != nil && *acct.Subscription.IsDelinquent && acct.Subscription.GraceEndsAt == "2027-01-02T14:20:00Z" {
			gotDelinquent = true
		}
	}
	if !gotWaiting || !gotDelinquent {
		raw, _ := json.Marshal(view.Accounts)
		t.Fatalf("missing queue or delinquent subscription after restart: %s", raw)
	}
}

func TestV370FallbackGraceful404(t *testing.T) {
	key := rand.Text()
	var subCalls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/admin/accounts/subscription" {
			subCalls.Add(1)
			w.WriteHeader(404)
			return
		}
		if r.URL.Path == "/api/admin/queues" {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(404)
	}))
	defer upstream.Close()

	a, err := openApp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer a.store.lock.Close()
	a.http = upstream.Client()
	a.subGap = func() time.Duration { return 0 }
	a.cfg.URL = upstream.URL
	a.cfg.Key = key
	a.stale = false
	a.view = snapshot{
		Source: a.cfg.Source,
		Groups: []Group{{ID: "g1", Name: "Pro"}},
		Pool: []PoolAccount{
			{ID: "a1", GroupIDs: []string{"g1"}, CanSub: true},
			{ID: "a2", GroupIDs: []string{"g1"}, CanSub: true},
		},
	}

	// Queues 404 must be silent and leave Queue nil.
	fetchQueues(context.Background(), a.client(a.cfg), a.view.Pool, nil)
	if a.view.Pool[0].Queue != nil {
		t.Fatal("expected nil queue on 404")
	}

	// Subscription 404 must stop immediately after 1st account and mark Unsupported=true.
	a.processSubscriptions(context.Background(), subJob{source: a.cfg.Source, ids: []string{"a1", "a2"}})
	if subCalls.Load() != 1 || !a.subs.Unsupported {
		t.Fatalf("expected fast stop after 1st 404, calls=%d unsupported=%v", subCalls.Load(), a.subs.Unsupported)
	}
}

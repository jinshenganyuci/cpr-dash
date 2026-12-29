package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func exchange(h http.Handler, method, path string, data obj, cookie *http.Cookie) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(data)
	r := httptest.NewRequest(method, "http://dash"+path, bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Dash", "1")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func requireCode(t *testing.T, w *httptest.ResponseRecorder, code int) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("want %d, got %d", code, w.Code)
	}
}
func TestSessionAndConnection(t *testing.T) {
	dir := t.TempDir()
	password := rand.Text()
	a, err := openApp(dir, password)
	if err != nil {
		t.Fatal(err)
	}
	h := a.handler()
	for _, p := range []string{"settings", "credits", "test", "password"} {
		requireCode(t, exchange(h, "POST", "/api/admin/"+p, nil, nil), 401)
	}
	requireCode(t, exchange(h, "GET", "/api/admin/settings", nil, nil), 401)
	post := func(p string, body obj, c *http.Cookie) *httptest.ResponseRecorder {
		return exchange(h, "POST", "/api/admin/"+p, body, c)
	}
	requireCode(t, post("login", obj{"password": rand.Text()}, nil), 401)
	w := post("login", obj{"password": password}, nil)
	requireCode(t, w, 200)
	cookie := w.Result().Cookies()[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal("insecure session cookie")
	}
	// CSRF: headers and origin are both enforced.
	bad := httptest.NewRequest("POST", "http://dash/api/admin/logout", nil)
	bad.AddCookie(cookie)
	bad.Header.Set("Content-Type", "application/json")
	block := httptest.NewRecorder()
	h.ServeHTTP(block, bad)
	requireCode(t, block, 403)
	bad.Header.Set("X-Dash", "1")
	bad.Header.Set("Origin", "http://unrelated.invalid")
	block = httptest.NewRecorder()
	h.ServeHTTP(block, bad)
	requireCode(t, block, 403)

	key := rand.Text()
	var reads atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Method != "GET" || r.URL.Path != "/api/admin/accounts" || r.Header.Get("X-API-Key") != key {
			http.Error(w, key, 403)
			return
		}
		reply(w, 200, obj{"code": 200, "data": obj{"items": []any{}}})
	}))
	defer upstream.Close()
	a.http = upstream.Client()
	requireCode(t, post("test", obj{"url": upstream.URL, "key": key}, cookie), 200)
	if a.cfg.configured() {
		t.Fatal("test wrote configuration")
	}
	form := obj{"url": upstream.URL, "key": key, "title": "看板", "nameMode": "email", "cacheSeconds": 20, "creditHours": 24, "hiddenGroups": []string{}}
	requireCode(t, post("settings", form, cookie), 200)
	if !a.cfg.configured() || a.cfg.NameMode != "email" {
		t.Fatal("missing connection or wrong initial name mode")
	}
	form["key"] = ""
	form["nameMode"] = "unsupported"
	requireCode(t, post("settings", form, cookie), 400)
	form["nameMode"] = "full_email"
	requireCode(t, post("settings", form, cookie), 200)
	if a.cfg.NameMode != "full_email" || a.cfg.Key != key {
		t.Fatal("display change lost the stored connection")
	}
	form["title"] = key
	requireCode(t, post("settings", form, cookie), 400)
	form["title"] = "看板"
	form["creditHours"] = 169
	requireCode(t, post("settings", form, cookie), 400)
	requireCode(t, post("test", obj{"url": upstream.URL + "/other", "key": ""}, cookie), 400)
	if reads.Load() != 2 {
		t.Fatal("reused credential at a different address")
	}
	for _, path := range []string{"/api/admin/settings", "/api/admin/credits", "/api/dashboard", "/", "/admin"} {
		result := exchange(h, "GET", path, nil, cookie)
		requireCode(t, result, 200)
		if strings.Contains(result.Body.String(), key) || strings.Contains(result.Body.String(), password) {
			t.Fatal("secret in response")
		}
	}
	file, _ := os.ReadFile(filepath.Join(dir, "settings.bin"))
	if len(file) == 0 || bytes.Contains(file, []byte(key)) || bytes.Contains(file, []byte(password)) {
		t.Fatal("invalid private storage")
	}
	next := rand.Text()
	requireCode(t, post("password", obj{"password": password, "newPassword": next}, cookie), 200)
	requireCode(t, exchange(h, "GET", "/api/admin/settings", nil, cookie), 401)
	a.store.lock.Close()
	restart, err := openApp(dir, password)
	if err != nil {
		t.Fatal(err)
	}
	defer restart.store.lock.Close()
	if !restart.cfg.Password.check(next) || restart.cfg.Key != key || restart.cfg.NameMode != "full_email" {
		t.Fatal("initial environment overwrote persistent settings")
	}
}
func TestSetupAndPrivacy(t *testing.T) {
	a, err := openApp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer a.store.lock.Close()
	h := a.handler()
	requireCode(t, exchange(h, "POST", "/api/admin/login", obj{"password": ""}, nil), 403)
	if a.dashboard(time.Now()).Configured {
		t.Fatal("configured by default")
	}
	a.cfg.Key = rand.Text()
	a.cfg.URL = "https://private.invalid"
	a.cfg.Hidden = []string{"b"}
	a.view = snapshot{Source: a.cfg.Source, Metrics: Metrics{CostUSD: ptr(750.0)}, Groups: []Group{{"g", "公开"}, {"b", "Private group"}}, Pool: []PoolAccount{
		{ID: "secret-account", Name: "private-name", Email: "test@example.org", GroupIDs: []string{"g"}},
		{ID: "not-public", GroupIDs: []string{"g", "b"}, Account: Account{Plan: "Private plan"}},
	}}
	d := a.dashboard(time.Now())
	if len(d.Accounts) != 1 || !d.Limited || d.Metrics.CostUSD != nil || len(d.Groups) != 1 {
		t.Fatal("hidden data visible")
	}
	raw, _ := json.Marshal(d)
	for _, bad := range []string{"secret-account", "private-name", "test@example.org", "Private", "not-public", a.cfg.Key, a.cfg.URL} {
		if bytes.Contains(raw, []byte(bad)) {
			t.Fatal("redaction failed")
		}
	}
	a.cfg.NameMode = "email"
	if a.dashboard(time.Now()).Accounts[0].Name != "te***@example.org" {
		t.Fatal("mask")
	}
	a.cfg.NameMode = "remark"
	a.cfg.ShowTotals = true
	d = a.dashboard(time.Now())
	if d.Accounts[0].Name != "private-name" || d.Metrics.CostUSD == nil {
		t.Fatal("opt in")
	}
}
func TestPersistedStaggerAndFailedSync(t *testing.T) {
	root := t.TempDir()
	a, err := openApp(root, "")
	if err != nil {
		t.Fatal(err)
	}
	var requests, active, peak atomic.Int32
	var broken atomic.Bool
	cpr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/admin/accounts/reset-credits" || r.Method != "GET" {
			http.NotFound(w, r)
			return
		}
		requests.Add(1)
		n := active.Add(1)
		defer active.Add(-1)
		if n > peak.Load() {
			peak.Store(n)
		}
		if broken.Load() {
			http.Error(w, "unavailable", 503)
			return
		}
		reply(w, 200, obj{"code": 200, "data": obj{"availableCount": 1, "credits": []obj{{"expiresAt": stamp(time.Now().Add(time.Hour)), "status": "available"}}}})
	}))
	defer cpr.Close()
	a.http = cpr.Client()
	a.cfg.URL = cpr.URL
	a.cfg.Key = rand.Text()
	a.view = snapshot{At: time.Now(), Source: a.cfg.Source, Groups: []Group{{"g", "Pro"}}, Pool: []PoolAccount{
		{ID: "p1", GroupIDs: []string{"g"}, CanCredit: true, Account: Account{Status: "normal"}},
		{ID: "p2", GroupIDs: []string{"g"}, CanCredit: true, Account: Account{Status: "normal"}},
		{ID: "p3", GroupIDs: []string{"g"}, CanCredit: true, Account: Account{Status: "disabled"}},
	}}
	for filename, v := range map[string]any{"snapshot.bin": a.view, "settings.bin": a.cfg} {
		if err = a.store.save(filename, v); err != nil {
			t.Fatal(err)
		}
	}
	a.stale = false
	var starts atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Go(func() {
			if a.startCredits(false) == nil {
				starts.Add(1)
			}
		})
	}
	wg.Wait()
	if starts.Load() != 1 {
		t.Fatal("duplicate jobs")
	}
	intervals := 0
	a.creditGap = func() time.Duration { intervals++; return time.Millisecond }
	a.processCredits(context.Background(), <-a.creditJobs)
	if requests.Load() != 2 || peak.Load() != 1 || intervals != 1 {
		t.Fatal("wrong staggering")
	}
	for i := 0; i < 25; i++ {
		a.dashboard(time.Now())
	}
	if requests.Load() != 2 {
		t.Fatal("public traffic triggered refresh")
	}
	a.store.lock.Close()
	b, err := openApp(root, "")
	if err != nil {
		t.Fatal(err)
	}
	defer b.store.lock.Close()
	b.http = cpr.Client()
	b.creditGap = a.creditGap
	if !b.stale || b.view.Pool[0].ID != "p1" || b.view.Pool[0].GroupIDs[0] != "g" {
		t.Fatal("restart without cached inventory or identity")
	}
	b.stale = false
	if b.startCredits(false) == nil {
		t.Fatal("restart triggered refresh")
	}
	broken.Store(true)
	if err = b.startCredits(true); err != nil {
		t.Fatal(err)
	}
	b.processCredits(context.Background(), <-b.creditJobs)
	if b.startCredits(true) == nil {
		t.Fatal("manual cooldown missing")
	}
	cached := b.dashboard(time.Now()).Accounts[0].Credits
	if !cached.Stale || cached.AvailableCount == nil || *cached.AvailableCount != 1 {
		t.Fatal("lost stale cache")
	}
	after := b.dashboard(time.Now().Add(2 * time.Hour)).Accounts[0].Credits
	if *after.AvailableCount != 0 || len(after.Items) > 0 {
		t.Fatal("expired cards still visible")
	}
	b.refresh(context.Background(), b.cfg)
	if !b.stale || len(b.dashboard(time.Now()).Accounts) != 3 {
		t.Fatal("failed to retain snapshot")
	}
}

package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

//go:embed web
var assets embed.FS

func reply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}
func fail(w http.ResponseWriter, status int, reason string) { reply(w, status, obj{"error": reason}) }
func ok(w http.ResponseWriter, message string)              { reply(w, 200, obj{"ok": true, "message": message}) }
func decode(w http.ResponseWriter, r *http.Request, data any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(data) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, 400, "请求内容无效")
		return false
	}
	return true
}
func (a *app) adminSettings(w http.ResponseWriter) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	s := a.cfg
	reply(w, 200, struct {
		presentation
		URL        string  `json:"url"`
		KeySet     bool    `json:"keySet"`
		Configured bool    `json:"configured"`
		Stale      bool    `json:"stale"`
		UpdatedAt  string  `json:"updatedAt"`
		Groups     []Group `json:"groups"`
	}{s.presentation.normalized(), s.URL, s.Key != "", s.configured(), s.configured() && a.stale, stamp(a.view.At), append([]Group{}, a.view.Groups...)})
}
func (a *app) connection(w http.ResponseWriter, r *http.Request, testOnly bool) {
	var q struct {
		presentation
		URL string `json:"url"`
		Key string `json:"key"`
	}
	if !decode(w, r, &q) {
		return
	}
	address, err := normalizeURL(q.URL)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	a.mu.RLock()
	base := a.cfg
	a.mu.RUnlock()
	key := strings.TrimSpace(q.Key)
	if key == "" && address == base.URL {
		key = base.Key
	}
	if strings.ContainsAny(key, "\r\n\x00") || len(key) > 4096 || (address == "") != (key == "") || (address == "" && (testOnly || base.configured())) {
		fail(w, 400, "请填写 CPR 服务地址和管理密钥，更换地址需要重新输入密钥")
		return
	}
	changed := address != base.URL || key != base.Key
	if testOnly || changed {
		data, err := a.client(settings{URL: address, Key: key}).get(r.Context(), "/accounts", url.Values{"page": {"1"}, "pageSize": {"1"}})
		if err != nil {
			fail(w, 502, err.Error())
			return
		}
		if _, valid := data["items"].([]any); !valid {
			fail(w, 502, "服务未返回有效的 CPR 账号列表")
			return
		}
		if testOnly {
			ok(w, "连接成功，已通过 CPR 管理接口验证")
			return
		}
	}
	q.Title = strings.TrimSpace(q.Title)
	if key != "" && (strings.Contains(q.Title, key) || strings.Contains(address, key)) {
		fail(w, 400, "请勿在标题或服务地址中填写管理密钥")
		return
	}
	if q.Title == "" || utf8.RuneCountInString(q.Title) > 40 || strings.ContainsAny(q.Title, "\r\n") || (q.NameMode != "code" && q.NameMode != "email" && q.NameMode != "remark" && q.NameMode != "full_email") {
		fail(w, 400, "请检查标题和账号名称展示方式")
		return
	}
	if q.CacheSeconds < 3 || q.CacheSeconds > 3600 || q.CreditHours < 1 || q.CreditHours > 168 {
		fail(w, 400, "普通缓存需为 3–3600 秒，重置卡周期需为 1–168 小时")
		return
	}
	if q.SubMode == "" {
		q.SubMode = base.subModeOrDefault()
	}
	if q.SubMode != "full" && q.SubMode != "alert_only" && q.SubMode != "hidden" {
		fail(w, 400, "订阅展示方式无效")
		return
	}
	if q.SubHours == 0 {
		q.SubHours = base.subHoursOrDefault()
	}
	if q.SubHours < 1 || q.SubHours > 168 {
		fail(w, 400, "订阅自动错峰周期需为 1–168 小时")
		return
	}
	if q.ShowQueues == nil {
		q.ShowQueues = ptr(base.queuesEnabled())
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cfg.Source != base.Source || a.cfg.Key != base.Key {
		fail(w, 409, "连接配置已变更，请重新加载")
		return
	}
	if changed && (a.status.Running || a.subStatus.Running) {
		fail(w, 409, "请等待本轮重置卡或订阅同步结束后更换连接")
		return
	}
	next := a.cfg
	next.presentation = q.presentation.normalized()
	if changed {
		next.URL = address
		next.Key = key
		// Rotation on the same CPR server preserves its credit cooldowns.
		if address != base.URL {
			next.Source = rand.Text()
			if base.configured() {
				next.Hidden = []string{}
				next.NameMode = "code"
				next.ShowTotals = false
			}
		}
	}
	if a.store.save("settings.bin", next) != nil {
		fail(w, 500, "保存失败，请检查持久化目录权限")
		return
	}
	if next.Source != a.cfg.Source {
		a.view = snapshot{}
		a.stale = false
		a.credits = newCredits(next.Source)
		a.status = syncStatus{}
		a.subs = newSubs(next.Source)
		a.subStatus = syncStatus{}
	}
	a.cfg = next
	if changed || next.CacheSeconds != base.CacheSeconds || next.CreditHours != base.CreditHours || next.SubHours != base.SubHours || next.SubMode != base.SubMode || next.queuesEnabled() != base.queuesEnabled() || !sameList(next.Hidden, base.Hidden) {
		a.notify()
	}
	ok(w, "已保存")
}
func sameList(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i, v := range a {
		if b[i] != v {
			return false
		}
	}
	return true
}
func (a *app) handleAdmin(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/admin/")
	if r.Method == http.MethodPost {
		mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if mt != "application/json" || r.Header.Get("X-Dash") != "1" {
			fail(w, 403, "请从管理页面提交")
			return
		}
	}
	authorized := a.authenticated(r)
	route := r.Method + " " + path
	switch route {
	case "GET session":
		a.mu.RLock()
		setup := a.cfg.Password.Hash == ""
		a.mu.RUnlock()
		reply(w, 200, obj{"authenticated": authorized, "setupRequired": setup})
		return
	case "POST login":
		a.login(w, r, false)
		return
	}
	if !authorized {
		fail(w, 401, "请先登录管理页")
		return
	}
	switch route {
	case "POST logout":
		c, _ := r.Cookie(sessionName)
		a.mu.Lock()
		delete(a.auth.sessions, c.Value)
		a.mu.Unlock()
		setSession(w, r, "")
		ok(w, "")
	case "POST password":
		a.login(w, r, true)
	case "GET settings":
		a.adminSettings(w)
	case "POST settings":
		a.connection(w, r, false)
	case "POST test":
		a.connection(w, r, true)
	case "GET credits":
		a.mu.RLock()
		defer a.mu.RUnlock()
		reply(w, 200, obj{"running": a.status.Running, "done": a.status.Done, "total": a.status.Total, "logs": a.credits.Logs, "nextAt": a.nextSync(), "lastAt": stamp(a.credits.Last)})
	case "POST credits":
		if err := a.startCredits(true); err != nil {
			fail(w, 409, err.Error())
			return
		}
		ok(w, "已启动错峰同步")
	case "GET subscriptions":
		a.mu.RLock()
		defer a.mu.RUnlock()
		reply(w, 200, obj{
			"running":     a.subStatus.Running,
			"done":        a.subStatus.Done,
			"total":       a.subStatus.Total,
			"unsupported": a.subs.Unsupported,
			"logs":        a.subs.Logs,
			"nextAt":      a.nextSubSync(),
			"lastAt":      stamp(a.subs.Last),
		})
	case "POST subscriptions":
		if err := a.startSubscriptions(true); err != nil {
			fail(w, 409, err.Error())
			return
		}
		ok(w, "已启动订阅错峰同步")
	default:
		fail(w, 404, "无此接口")
	}
}
func asset(body []byte, contentType string) http.HandlerFunc {
	var compressed bytes.Buffer
	z := gzip.NewWriter(&compressed)
	z.Write(body)
	z.Close()
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", contentType+"; charset=utf-8")
		w.Header().Set("Vary", "Accept-Encoding")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			w.Header().Set("Content-Encoding", "gzip")
			w.Write(compressed.Bytes())
		} else {
			w.Write(body)
		}
	}
}
func (a *app) handler() http.Handler {
	mux := http.NewServeMux()
	index, _ := assets.ReadFile("web/index.html")
	admin, _ := assets.ReadFile("web/admin.html")
	page := asset(bytes.Replace(index, []byte("<!--ADMIN-->"), admin, 1), "text/html")
	for _, p := range []string{"GET /{$}", "GET /admin", "GET /admin/{$}"} {
		mux.HandleFunc(p, page)
	}
	for _, p := range []string{"tailwind.css", "styles.css", "app.js", "admin.js"} {
		content, _ := assets.ReadFile("web/" + p)
		kind := "text/css"
		if strings.HasSuffix(p, ".js") {
			kind = "text/javascript"
		}
		mux.HandleFunc("GET /"+p, asset(content, kind))
	}
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { ok(w, "") })
	mux.HandleFunc("GET /api/dashboard", func(w http.ResponseWriter, r *http.Request) { reply(w, 200, a.dashboard(time.Now())) })
	mux.HandleFunc("/api/admin/", a.handleAdmin)
	guarded := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self' 'unsafe-inline'; script-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; frame-ancestors 'none'; form-action 'self'")
		h.Set("Cache-Control", "no-store")
		guarded.ServeHTTP(w, r)
	})
}
func shutdown(s *http.Server) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = s.Shutdown(ctx)
}

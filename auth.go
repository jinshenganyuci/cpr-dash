package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

const sessionName = "dash_session"
const sessionLife = 12 * time.Hour

type verifier struct{ Salt, Hash string }

func validPassword(s string) bool {
	return utf8.RuneCountInString(strings.TrimSpace(s)) >= 12 && utf8.RuneCountInString(s) <= 256
}
func digest(password, salt string) string {
	key, err := pbkdf2.Key(sha256.New, password, []byte(salt), 600000, 32)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(key)
}
func makeVerifier(s string) verifier {
	salt := rand.Text()
	return verifier{salt, digest(s, salt)}
}
func (v verifier) check(password string) bool {
	return v.Hash != "" && len(password) <= 1024 && subtle.ConstantTimeCompare([]byte(v.Hash), []byte(digest(password, v.Salt))) == 1
}

type attempts struct {
	Count int
	End   time.Time
}
type authState struct {
	sessions map[string]time.Time
	attempts map[string]attempts
	busy     chan struct{}
}

func newAuth() authState {
	return authState{map[string]time.Time{}, map[string]attempts{}, make(chan struct{}, 2)}
}
func (a *app) authenticated(r *http.Request) bool {
	cookie, err := r.Cookie(sessionName)
	if err != nil {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return time.Now().Before(a.auth.sessions[cookie.Value])
}
func setSession(w http.ResponseWriter, r *http.Request, token string) {
	seconds := int(sessionLife.Seconds())
	if token == "" {
		seconds = -1
	}
	http.SetCookie(w, &http.Cookie{Name: sessionName, Value: token, Path: "/api/admin", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: seconds, Secure: r.TLS != nil || os.Getenv("DASH_SECURE_COOKIE") == "true" || r.Header.Get("X-Forwarded-Proto") == "https"})
}
func (a *app) login(w http.ResponseWriter, r *http.Request, change bool) {
	var q struct{ Password, NewPassword string }
	if !decode(w, r, &q) {
		return
	}
	if change && !validPassword(q.NewPassword) {
		fail(w, 400, "新密码需为 12 到 256 个字符")
		return
	}
	select {
	case a.auth.busy <- struct{}{}:
		defer func() { <-a.auth.busy }()
	default:
		fail(w, 429, "请稍后重试")
		return
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	a.mu.Lock()
	now := time.Now()
	for k, v := range a.auth.attempts {
		if !now.Before(v.End) {
			delete(a.auth.attempts, k)
		}
	}
	for k, end := range a.auth.sessions {
		if !now.Before(end) {
			delete(a.auth.sessions, k)
		}
	}
	entry := a.auth.attempts[ip]
	if entry.Count >= 8 || len(a.auth.attempts) >= 2048 {
		a.mu.Unlock()
		w.Header().Set("Retry-After", "300")
		fail(w, 429, "尝试次数过多，请 5 分钟后再试")
		return
	}
	if entry.Count == 0 {
		entry.End = now.Add(5 * time.Minute)
	}
	entry.Count++
	a.auth.attempts[ip] = entry
	expected := a.cfg.Password
	a.mu.Unlock()
	if expected.Hash == "" {
		fail(w, 403, "请先在服务端配置初始管理密码")
		return
	}
	if !expected.check(q.Password) {
		fail(w, 401, "管理密码不正确")
		return
	}
	var fresh verifier
	if change {
		fresh = makeVerifier(q.NewPassword)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if expected != a.cfg.Password {
		fail(w, 401, "凭据已变更，请重新登录")
		return
	}
	delete(a.auth.attempts, ip)
	if change {
		updated := a.cfg
		updated.Password = fresh
		if a.store.save("settings.bin", updated) != nil {
			fail(w, 500, "密码保存失败")
			return
		}
		a.cfg = updated
		clear(a.auth.sessions)
		setSession(w, r, "")
	} else {
		if len(a.auth.sessions) >= 128 {
			for id := range a.auth.sessions {
				delete(a.auth.sessions, id)
				break
			}
		}
		token := rand.Text()
		a.auth.sessions[token] = now.Add(sessionLife)
		setSession(w, r, token)
	}
	ok(w, "")
}

package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestFullEmailPublicProjection(t *testing.T) {
	a, err := openApp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer a.store.lock.Close()
	if a.cfg.NameMode != "code" {
		t.Fatal("new installations must use aliases")
	}
	a.cfg.URL = "https://private.invalid"
	a.cfg.Key = rand.Text()
	a.cfg.Hidden = []string{"hidden"}
	key := a.cfg.Key
	long := strings.Repeat("a", 55) + "+pool@" + strings.Repeat("b", 55) + ".example.org"
	emails := []string{
		"  Alice+test@example.org  ", long, "", "  ", "no-address", "two@@example.org",
		"Alice <alice@example.org>", "first@example.org, second@example.org",
		"first@example.org\r\nCc: second@example.org", key, "x+" + key + "@example.org",
		"name@" + key + ".example.org",
	}
	pool := make([]PoolAccount, 0, len(emails)+1)
	for _, email := range emails {
		pool = append(pool, PoolAccount{ID: rand.Text(), GroupIDs: []string{"pool"}, Email: email, Name: "CPR label"})
	}
	pool = append(pool, PoolAccount{ID: rand.Text(), GroupIDs: []string{"pool", "hidden"}, Email: "hidden@example.org"})
	a.view = snapshot{Source: a.cfg.Source, Pool: pool, Groups: []Group{{"pool", "Pro"}, {"hidden", "Secret"}}}
	h := a.handler()
	read := func() publicView {
		t.Helper()
		w := exchange(h, "GET", "/api/dashboard", nil, nil)
		requireCode(t, w, 200)
		raw := w.Body.Bytes()
		for _, forbidden := range []string{key, a.cfg.URL, "hidden@example.org", "Secret", `"email":`} {
			if bytes.Contains(raw, []byte(forbidden)) {
				t.Fatal("unintended private data in public response")
			}
		}
		if a.cfg.NameMode != "full_email" && (bytes.Contains(raw, []byte(long)) || bytes.Contains(raw, []byte("Alice+test@example.org"))) {
			t.Fatal("full address still visible outside full_email mode")
		}
		var d publicView
		if err := json.Unmarshal(raw, &d); err != nil || len(d.Accounts) != len(emails) || d.NameMode != a.cfg.NameMode {
			t.Fatal("unexpected public projection")
		}
		return d
	}
	aliases := read()
	a.cfg.NameMode = "full_email"
	full := read()
	for i, account := range full.Accounts {
		want := aliases.Accounts[i].Name
		if i < 2 {
			want = strings.TrimSpace(emails[i])
		}
		if account.Name != want || account.ID != aliases.Accounts[i].ID {
			t.Errorf("wrong display name or altered identity at index %d", i)
		}
	}
	for mode, expected := range map[string]string{"code": "Pro #1", "email": "Al***@example.org", "remark": "CPR label"} {
		a.cfg.NameMode = mode
		if read().Accounts[0].Name != expected {
			t.Errorf("display mode %s changed", mode)
		}
	}
	if a.dashboard(time.Now()).Accounts[0].ID != aliases.Accounts[0].ID {
		t.Fatal("public identity changed")
	}
}

package main

import (
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"
)

const ungrouped = "dash:ungrouped"

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
func ensureGroups(pool []PoolAccount, groups *[]Group) {
	found := false
	for i := range pool {
		if len(pool[i].GroupIDs) == 0 {
			pool[i].GroupIDs = []string{ungrouped}
			found = true
		}
	}
	if found {
		*groups = append(*groups, Group{ID: ungrouped, Name: "未分组"})
	}
}
func hidden(ids, excluded []string) bool {
	for _, id := range ids {
		if slices.Contains(excluded, id) {
			return true
		}
	}
	return false
}

var emailLike = regexp.MustCompile(`[^\s@]+@[^\s@]+`)

func maskEmail(s string) string {
	s = strings.TrimSpace(s)
	local, domain, found := strings.Cut(s, "@")
	if !found || local == "" || strings.ContainsAny(local, " <>\\/\r\n\t") || domain == "" || strings.ContainsAny(domain, "@ <>\\/\r\n") {
		return ""
	}
	r := []rune(local)
	return string(r[:min(2, len(r)-1)]) + "***@" + domain
}
// Only publish a bare mailbox from CPR's email field. Display names, comments,
// multiple addresses and credentials must never become the account label.
func publicEmail(raw, key string) string {
	email := strings.TrimSpace(raw)
	if email == "" || key == "" || strings.Contains(email, key) || strings.Count(email, "@") != 1 {
		return ""
	}
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Name != "" || addr.Address != email {
		return ""
	}
	return email
}

func safeName(s, key string) string {
	if len(key) > 0 && strings.Contains(s, key) {
		return "已隐藏"
	}
	return emailLike.ReplaceAllStringFunc(s, maskEmail)
}

type publicView struct {
	Title        string    `json:"title"`
	Configured   bool      `json:"configured"`
	Stale        bool      `json:"stale"`
	Partial      bool      `json:"partial"`
	Limited      bool      `json:"limited"`
	UpdatedAt    string    `json:"updatedAt"`
	NameMode     string    `json:"nameMode"`
	Timezone     string    `json:"timezone"`
	CacheSeconds int       `json:"cacheSeconds"`
	CreditHours  int       `json:"creditHours"`
	SubMode      string    `json:"subMode"`
	SubHours     int       `json:"subHours"`
	ShowQueues   bool      `json:"showQueues"`
	Groups       []Group   `json:"groups"`
	Accounts     []Account `json:"accounts"`
	Metrics      Metrics   `json:"metrics"`
}

// All filtering happens here, before encoding. Never send an upstream DTO or
// a list of alternative names to a browser, even if it is logged in.
func (a *app) dashboard(now time.Time) publicView {
	a.mu.RLock()
	defer a.mu.RUnlock()
	s, v := a.cfg, a.view
	out := publicView{
		Title: s.Title, Configured: s.configured(), Stale: s.configured() && a.stale,
		Partial: v.Incomplete, UpdatedAt: stamp(v.At), NameMode: s.NameMode,
		Timezone: time.Local.String(), CacheSeconds: s.CacheSeconds, CreditHours: s.CreditHours,
		SubMode: s.subModeOrDefault(), SubHours: s.subHoursOrDefault(), ShowQueues: s.queuesEnabled(),
		Limited: len(s.Hidden) > 0 && !s.ShowTotals, Groups: []Group{}, Accounts: []Account{},
	}
	if !out.Configured || v.Source != s.Source {
		return out
	}
	if !out.Limited {
		out.Metrics = v.Metrics
	}
	ids, names := map[string]string{}, map[string]string{}
	for _, g := range v.Groups {
		if slices.Contains(s.Hidden, g.ID) {
			continue
		}
		ids[g.ID] = a.store.id(s.Source, "group", g.ID)
		names[g.ID] = safeName(g.Name, s.Key)
		out.Groups = append(out.Groups, Group{ID: ids[g.ID], Name: names[g.ID]})
	}
	serial := map[string]int{}
	for _, p := range v.Pool {
		if len(p.GroupIDs) == 0 || hidden(p.GroupIDs, s.Hidden) {
			continue
		}
		r := p.Account
		r.ID = a.store.id(s.Source, "account", p.ID)
		r.GroupIDs = make([]string, 0, len(p.GroupIDs))
		for _, gid := range p.GroupIDs {
			if ids[gid] != "" {
				r.GroupIDs = append(r.GroupIDs, ids[gid])
			}
		}
		if len(r.GroupIDs) != len(p.GroupIDs) {
			continue
		}
		primary := p.GroupIDs[0]
		serial[primary]++
		r.Name = fmt.Sprintf("%s #%d", names[primary], serial[primary])
		switch s.NameMode {
		case "full_email":
			if email := publicEmail(p.Email, s.Key); email != "" {
				r.Name = email
			}
		case "email":
			if m := maskEmail(p.Email); m != "" && !strings.Contains(m, s.Key) {
				r.Name = m
			}
		case "remark":
			lower := strings.ToLower(p.Name)
			if strings.TrimSpace(p.Name) != "" && !strings.Contains(lower, "sk-") && !strings.Contains(lower, "bearer ") && !strings.ContainsAny(p.Name, "\r\n\t") {
				r.Name = safeName(p.Name, s.Key)
			}
		}
		if !s.queuesEnabled() {
			r.Queue = nil
		}
		r.Credits = a.inventory(p, now)
		r.Subscription = a.subView(p, now)
		out.Accounts = append(out.Accounts, r)
	}
	return out
}

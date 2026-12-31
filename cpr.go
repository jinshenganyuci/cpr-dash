package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// No arbitrary proxying or redirects. CPR is often on a private LAN, so only
// reject non-routable targets, metadata endpoints and non-HTTP URL components.
func normalizeURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Opaque != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.ContainsAny(raw, "#\\\r\n\t") || strings.Contains(u.Path, "..") {
		return "", errors.New("请输入不带账号、查询参数或片段的 HTTP(S) 服务地址")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.Path = strings.TrimSuffix(u.Path, "/api/admin")
	u.RawPath = ""
	return u.String(), nil
}
func newHTTP() *http.Client {
	d := &net.Dialer{Timeout: 4 * time.Second, KeepAlive: 45 * time.Second}
	return &http.Client{Timeout: 9 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
				if err != nil {
					return nil, err
				}
				for _, ip := range ips {
					ip = ip.Unmap()
					if !allowedIP(ip) {
						continue
					}
					conn, e := d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
					if e == nil {
						return conn, nil
					}
					err = e
				}
				if err == nil {
					err = errors.New("不允许的上游地址")
				}
				return nil, err
			},
			MaxIdleConns: 16, MaxIdleConnsPerHost: 8, MaxConnsPerHost: 10, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 5 * time.Second,
		}}
}
func allowedIP(ip netip.Addr) bool {
	return ip.IsGlobalUnicast() && !ip.IsLinkLocalUnicast() && ip.String() != "100.100.100.200"
}

var errUnsupported = errors.New("当前 CPR 版本暂不支持该接口")

type cprClient struct {
	base, key string
	http      *http.Client
}

func (c cprClient) get(ctx context.Context, path string, q url.Values) (obj, error) {
	return c.do(ctx, "GET", path, q, nil, false)
}

func (c cprClient) getNullable(ctx context.Context, path string, q url.Values) (obj, error) {
	return c.do(ctx, "GET", path, q, nil, true)
}

func (c cprClient) post(ctx context.Context, path string, payload any) (obj, error) {
	return c.do(ctx, "POST", path, nil, payload, false)
}

func (c cprClient) do(ctx context.Context, method, path string, q url.Values, payload any, allowNull bool) (obj, error) {
	endpoint := c.base + "/api/admin" + path
	if len(q) > 0 {
		endpoint += "?" + q.Encode()
	}
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, errors.New("构造 CPR 请求失败")
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return nil, errors.New("CPR 地址格式错误")
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("X-API-Key", c.key)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("无法访问 CPR，请检查地址、网络或 TLS 证书")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, errors.New("CPR 管理密钥无效或权限不足")
	}
	if resp.StatusCode == 404 || resp.StatusCode == 405 {
		return nil, errUnsupported
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("CPR 响应 HTTP %d", resp.StatusCode)
	}
	const maxSize = 16 << 20
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil || len(b) > maxSize {
		return nil, errors.New("读取 CPR 响应失败或响应过大")
	}
	var env struct {
		Code int `json:"code"`
		Data obj `json:"data"`
	}
	if json.Unmarshal(b, &env) != nil || env.Code != 200 || (!allowNull && env.Data == nil) {
		return nil, errors.New("CPR 管理 API 返回异常，请核对服务地址和密钥")
	}
	return env.Data, nil
}

// A single refresh goroutine owns the bounded history. Current hour is never
// memoized here. Finished hours are refreshed after an initial lag allowance.
type historyEntry struct {
	data    obj
	expires time.Time
}
type historyClient struct {
	getter
	entries map[string]historyEntry
}

func (c historyClient) get(ctx context.Context, path string, q url.Values) (obj, error) {
	end, _ := time.Parse(time.RFC3339Nano, q.Get("endTime"))
	now := time.Now()
	key := q.Encode()
	if hit := c.entries[key]; hit.expires.After(now) {
		return hit.data, nil
	}
	if !pause(ctx, 70*time.Millisecond) {
		return nil, ctx.Err()
	}
	data, err := c.getter.get(ctx, path, q)
	if err == nil && !end.IsZero() && end.Equal(end.Truncate(time.Hour)) {
		for k, v := range c.entries {
			if !v.expires.After(now) {
				delete(c.entries, k)
			}
		}
		ttl := 6 * time.Hour
		if now.Sub(end) < 10*time.Minute {
			ttl = 2 * time.Minute
		}
		if len(c.entries) < 48 {
			c.entries[key] = historyEntry{data, now.Add(ttl)}
		}
	}
	return data, err
}
func pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

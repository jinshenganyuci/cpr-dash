package main

import (
	"context"
	"net/url"
)

type obj = map[string]any
type getter interface {
	get(ctx context.Context, path string, q url.Values) (obj, error)
} // "/accounts", no /api/admin. JSON numbers float64. returns data.
type Group struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type PoolAccount struct {
	ID          string
	Name        string // CPR 备注名
	Email       string
	GroupIDs    []string
	CanCredit   bool
	CanForecast bool
	CanSub      bool
	Account
}
type Account struct {
	ID            string        `json:"id"`
	Name          string        `json:"name"`
	GroupIDs      []string      `json:"groupIds"`
	Plan          string        `json:"plan"`
	Status        string        `json:"status"` // normal,rate_limited,quota_paused,quota_exhausted,error,disabled
	Available     bool          `json:"available"`
	Recovery      *Recovery     `json:"recovery"`
	UsedSlots     *int          `json:"usedSlots"`
	TotalSlots    *int          `json:"totalSlots"` // 0 unlimited, nil unknown
	Queue         *AccountQueue `json:"queue,omitempty"`
	Subscription  *Subscription `json:"subscription,omitempty"`
	Tokens        *int64        `json:"tokens"`
	CostUSD       *float64      `json:"costUsd"`
	RequestCount  *int64        `json:"requestCount"`
	CacheHitRate  *float64      `json:"cacheHitRate"` // 0..100
	HourlyBuckets []Hour        `json:"hourlyBuckets"`
	LastUsedAt    string        `json:"lastUsedAt"` // ISO8601, all dates as such
	Windows       []Window      `json:"windows"`    // last primary
	Credits       Credits       `json:"resetCredits"`
	Forecast      Forecast      `json:"forecast"`
}
type QueueCounts struct {
	Waiting  *int `json:"waiting"`
	InFlight *int `json:"inFlight"`
}
type AccountQueue struct {
	Ordinary QueueCounts `json:"ordinary"`
	Reserved QueueCounts `json:"reserved"`
}
type Subscription struct {
	Supported       bool   `json:"supported"`
	SyncedAt        string `json:"syncedAt"`
	Stale           bool   `json:"stale"`
	PlanType        string `json:"planType,omitempty"`
	IsActive        *bool  `json:"isActive"`
	IsDelinquent    *bool  `json:"isDelinquent"`
	DelinquentSince string `json:"delinquentSince,omitempty"`
	GraceEndsAt     string `json:"graceEndsAt,omitempty"`
	StartsAt        string `json:"startsAt,omitempty"`
	ExpiresAt       string `json:"expiresAt,omitempty"`
	WillRenew       *bool  `json:"willRenew"`
	BillingPeriod   string `json:"billingPeriod,omitempty"`
}
type Hour struct {
	Label string `json:"label"`
	Count int64  `json:"count"`
}
type Recovery struct {
	Reason      string       `json:"reason"`
	Until       string       `json:"until"`
	ModelLimits []ModelLimit `json:"modelLimits"`
}
type ModelLimit struct {
	Model string `json:"model"`
	Until string `json:"until"`
}
type Window struct {
	Label       string   `json:"label"`
	UsedPercent *float64 `json:"usedPercent"`
	ResetAt     string   `json:"resetAt"`
	Tokens      *int64   `json:"tokens"`
	CostUSD     *float64 `json:"costUsd"`
}
type Credits struct {
	Supported      bool     `json:"supported"`
	SyncedAt       string   `json:"syncedAt"`
	Stale          bool     `json:"stale"`
	AvailableCount *int     `json:"availableCount"`
	Items          []Credit `json:"items"`
}
type Credit struct {
	Title     string `json:"title"`
	ExpiresAt string `json:"expiresAt"`
}
type Forecast struct {
	Weekly  Projection `json:"weekly"`
	Monthly Projection `json:"monthly"`
}
type Projection struct {
	Tokens    *int64   `json:"tokens"`
	USD       *float64 `json:"usdNum"`
	LowSample bool     `json:"lowSample"`
	Reason    string   `json:"reason"`
}
type Metrics struct {
	CostUSD      *float64 `json:"costUsd"`
	Delta        *float64 `json:"costDeltaPct"`
	Requests     *int64   `json:"requests"`
	Tokens       *int64   `json:"tokens"`
	CurrentRPM   *float64 `json:"currentRpm"`
	PeakRPM      *float64 `json:"peakRpm"`
	Availability *float64 `json:"availability"`
	TTFT         *float64 `json:"ttftMs"`
	P50          *float64 `json:"p50Tps"`
	CacheHitRate *float64 `json:"cacheHitRate"`
	UsedSlots    *int     `json:"usedSlots"`
	TotalSlots   *int     `json:"totalSlots"`
	Timeline     []Point  `json:"timeline"`
}
type Point struct {
	Time    string   `json:"time"`
	Range   string   `json:"range"`
	Status  string   `json:"status"` // idle/low_sample/stable/degraded/outage
	OK      int64    `json:"ok"`
	Fail    int64    `json:"fail"`
	RPM     *float64 `json:"rpm"`
	TokensM *float64 `json:"tokensM"`
}

func ptr[T any](v T) *T { return &v }

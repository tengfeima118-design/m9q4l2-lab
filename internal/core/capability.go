// Package core: 功能能力接口（每个功能一个接口，可独立替换）。
// 一个 agent 能装几个就装几个（capability 容器，不是大接口）。
package core

import (
	"context"
	"time"
)

// ===== 数据结构 =====

type Account struct {
	UID      string            `json:"uid"`
	Label    string            `json:"label"`
	Region   string            `json:"region"` // cn / global
	Enabled  bool              `json:"enabled"`
	Creds    map[string]string `json:"creds"`
	Metadata map[string]string `json:"metadata"`
}

type LoginSession struct {
	SessionID      string
	AuthURL        string
	AuthURL2       string
	UserCode       string
	NeedLoginFirst bool
	Message        string
}

type Balance struct {
	Available float64   `json:"available"`
	Used      float64   `json:"used"`
	Unit      string    `json:"unit"`
	ResetAt   time.Time `json:"reset_at,omitempty"`
	FetchedAt time.Time `json:"fetched_at"`
	Note      string    `json:"note,omitempty"`
}

type ModelInfo struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	ContextWindow int64   `json:"context_window"`
	MaxOutput     int64   `json:"max_output"`
	Description   string  `json:"description,omitempty"`
	InputPrice    float64 `json:"input_price,omitempty"`
	OutputPrice   float64 `json:"output_price,omitempty"`
}

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type ChatRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Stream   bool      `json:"stream"`
}

type ChatResponse struct {
	ID      string `json:"id"`
	Model   string `json:"model"`
	Content string `json:"content"`
	Usage   Usage  `json:"usage"`
}

type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
}

type CheckinResult struct {
	Status  string    `json:"status"`
	Message string    `json:"message"`
	At      time.Time `json:"at"`
}

const (
	CheckinOK      = "ok"
	CheckinAlready = "already"
	CheckinNoTask  = "no_task"
	CheckinFailed  = "failed"
)

// ===== 能力接口 =====

type Loginner interface {
	// StartLogin 生成授权 URL（回调统一指向网关 17864）。
	StartLogin(ctx context.Context, acc *Account) (LoginSession, error)
	// PollLogin 检查登录是否完成（回调参数已写入 acc.Metadata）。
	PollLogin(ctx context.Context, sessionID string, acc *Account) (done bool, err error)
	// Region 支持 cn/global（用能力声明）
	SupportsRegion(region string) bool
}

type Checkiner interface {
	// Checkin 执行一次签到（幂等：已签则返回 already）。
	Checkin(ctx context.Context, acc *Account) (CheckinResult, error)
}

type Balancer interface {
	Balance(ctx context.Context, acc *Account) (Balance, error)
}

type ModelLister interface {
	Models(ctx context.Context, acc *Account) ([]ModelInfo, error)
}

type Relayer interface {
	Relay(ctx context.Context, acc *Account, req ChatRequest) (ChatResponse, error)
}

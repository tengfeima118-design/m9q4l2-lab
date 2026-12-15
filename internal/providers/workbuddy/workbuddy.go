// Package workbuddy：WorkBuddy（国内 www.workbuddy.cn / 国际 www.workbuddy.ai）。
//
// 协议事实（与上游 codebuddy2api/ideauth、SigninHub 对齐）：
//
//	· auth/state → 拿 state + authUrl（浏览器登录）
//	· auth/token?state= 轮询（pending=11217 “login ing...”）→ accessToken/refreshToken/domain
//	· login/account?state= 带 Bearer → 拿官方 uid/nickname
//	· 签到：POST {billing}/v2/billing/meter/checkin-activity-status → daily-checkin
//	· 余额：POST {billing}/v2/billing/meter/get-user-resource（按包求和）
//	· 模型：GET {ep}/v3/config
//	· 反代：POST {ep}/v2/chat/completions
//	billing: CN=www.codebuddy.cn, GLOBAL=www.workbuddy.ai
package workbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"ah5/internal/core"
)

const (
	epCN     = "https://www.workbuddy.cn"
	epGlobal = "https://www.workbuddy.ai"
	prefix   = "/v2/plugin"

	billingCN     = "https://www.codebuddy.cn"
	billingGlobal = "https://www.workbuddy.ai"
	billingPrefix = "/v2/billing/meter"

	loginPendingToken   = 11217
	loginPendingAccount = 12151
)

func New() *core.Agent {
	a := core.NewAgent("workbuddy", "WorkBuddy")
	a.ModelPrefix = "workbuddy:"
	c := &client{http: core.NewHTTPClient(120 * time.Second)}
	a.Use(core.CapLogin, c).Use(core.CapCheckin, c).Use(core.CapBalance, c).Use(core.CapModels, c).Use(core.CapRelay, c)
	return a
}

type client struct{ http *http.Client }

func endpoint(acc *core.Account) string {
	if acc.Region == "global" {
		return epGlobal
	}
	if v := acc.Metadata["endpoint"]; v != "" {
		return strings.TrimRight(v, "/")
	}
	return epCN
}

func billingEndpoint(acc *core.Account) string {
	if acc.Region == "global" {
		return billingGlobal
	}
	return billingCN
}

func (c *client) authHeaders(acc *core.Account) http.Header {
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	if tok := acc.Creds["access_token"]; tok != "" {
		h.Set("Authorization", "Bearer "+tok)
	}
	if rt := acc.Creds["refresh_token"]; rt != "" {
		h.Set("X-Refresh-Token", rt)
	}
	if d := acc.Creds["domain"]; d != "" {
		h.Set("X-Domain", d)
	}
	h.Set("X-No-User-Id", "true")
	h.Set("X-No-Enterprise-Id", "true")
	h.Set("X-No-Department-Info", "true")
	return h
}

type wbResp struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func (c *client) doAbs(ctx context.Context, method, fullURL string, h http.Header, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, rdr)
	if err != nil {
		return 0, nil, err
	}
	for k, vs := range h {
		for _, v := range vs {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	return resp.StatusCode, raw, nil
}

func (c *client) callAbs(ctx context.Context, acc *core.Account, method, fullURL string, body []byte) (*wbResp, error) {
	st, raw, err := c.doAbs(ctx, method, fullURL, c.authHeaders(acc), body)
	if err != nil {
		return nil, err
	}
	if st == 401 || st == 403 {
		return nil, fmt.Errorf("workbuddy 凭证失效 HTTP %d", st)
	}
	var r wbResp
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("workbuddy 非 JSON 响应 HTTP %d: %s", st, truncate(string(raw), 120))
	}
	return &r, nil
}

// ===== 登录 =====

func (c *client) SupportsRegion(region string) bool {
	return region == "cn" || region == "global" || region == ""
}

// StartLogin: POST /v2/plugin/auth/state?platform=workbuddy → state + authUrl。
func (c *client) StartLogin(ctx context.Context, acc *core.Account) (core.LoginSession, error) {
	ep := endpoint(acc)
	u := ep + prefix + "/auth/state?platform=workbuddy"
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("X-No-Authorization", "true")
	h.Set("X-No-User-Id", "true")
	h.Set("X-No-Enterprise-Id", "true")
	st, raw, err := c.doAbs(ctx, http.MethodPost, u, h, []byte("{}"))
	if err != nil {
		return core.LoginSession{}, err
	}
	var r struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			State   string `json:"state"`
			AuthURL string `json:"authUrl"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &r)
	if st != 200 || r.Code != 0 || r.Data.State == "" {
		return core.LoginSession{}, fmt.Errorf("workbuddy auth/state 失败 HTTP %d code=%d %s", st, r.Code, r.Msg)
	}
	if acc.Metadata == nil {
		acc.Metadata = map[string]string{}
	}
	acc.Metadata["login_state"] = r.Data.State
	return core.LoginSession{
		SessionID: r.Data.State, AuthURL: r.Data.AuthURL,
		Message: "请在浏览器完成 WorkBuddy 登录",
	}, nil
}

// PollLogin: GET /v2/plugin/auth/token?state=（pending 码 11217）→ 拿 token → login/account 拿 uid。
func (c *client) PollLogin(ctx context.Context, sessionID string, acc *core.Account) (bool, error) {
	ep := endpoint(acc)
	u := ep + prefix + "/auth/token?state=" + sessionID
	h := http.Header{}
	h.Set("X-No-Authorization", "true")
	h.Set("X-No-User-Id", "true")
	h.Set("X-No-Enterprise-Id", "true")
	st, raw, err := c.doAbs(ctx, http.MethodGet, u, h, nil)
	if err != nil {
		return false, err
	}
	var r struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			Domain       string `json:"domain"`
			ExpiresAt    int64  `json:"expiresAt"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &r)
	if st == 200 && (r.Code == loginPendingToken || r.Code == 1) {
		return false, nil
	}
	if r.Code != 0 {
		return true, fmt.Errorf("workbuddy auth/token 失败 HTTP %d code=%d %s", st, r.Code, r.Msg)
	}
	if r.Data.AccessToken == "" {
		return false, nil
	}
	if acc.Creds == nil {
		acc.Creds = map[string]string{}
	}
	acc.Creds["access_token"] = r.Data.AccessToken
	acc.Creds["refresh_token"] = r.Data.RefreshToken
	if r.Data.Domain != "" {
		acc.Creds["domain"] = r.Data.Domain
	}
	if r.Data.ExpiresAt > 0 {
		acc.Metadata["expires_at"] = fmt.Sprintf("%d", r.Data.ExpiresAt)
	}

	// 拿官方 uid（login/account）
	if err := c.fetchLoginAccount(ctx, acc, sessionID, r.Data.AccessToken, r.Data.Domain); err != nil {
		return true, err
	}
	return true, nil
}

func (c *client) fetchLoginAccount(ctx context.Context, acc *core.Account, state, token, domain string) error {
	u := endpoint(acc) + prefix + "/login/account?state=" + state
	h := http.Header{}
	h.Set("Authorization", "Bearer "+token)
	if domain != "" {
		h.Set("X-Domain", domain)
	}
	h.Set("X-No-Authorization", "true")
	h.Set("X-No-User-Id", "true")
	h.Set("X-No-Enterprise-Id", "true")
	st, raw, err := c.doAbs(ctx, http.MethodGet, u, h, nil)
	if err != nil {
		return err
	}
	var r struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			UID      string `json:"uid"`
			Nickname string `json:"nickname"`
			Uin      any    `json:"uin"`
			Phone    string `json:"phoneNumber"`
			Type     string `json:"type"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &r)
	if st != 200 || r.Data.UID == "" {
		return fmt.Errorf("workbuddy login/account 未返 uid HTTP %d code=%d %s", st, r.Code, r.Msg)
	}
	acc.UID = r.Data.UID
	acc.Label = r.Data.Nickname
	if acc.Metadata == nil {
		acc.Metadata = map[string]string{}
	}
	acc.Metadata["uid"] = r.Data.UID
	acc.Metadata["nickname"] = r.Data.Nickname
	if r.Data.Uin != nil {
		acc.Metadata["uin"] = fmt.Sprintf("%v", r.Data.Uin)
	}
	if r.Data.Type != "" {
		acc.Metadata["account_type"] = r.Data.Type
	}
	return nil
}

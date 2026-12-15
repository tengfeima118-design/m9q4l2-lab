package trae

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"ah5/internal/core"
)

func pkce() (verifier, challenge string) {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return
}

func (c *client) SupportsRegion(region string) bool {
	return region == "cn" || region == "global" || region == ""
}

// StartLogin：对齐 trae2api traectl oauth：
//
//	/authorization?client_id=ono9krqynydwx5&...&code_challenge=...&auth_callback_url=<统一回调>
//
// 第一步登录页（CN www.trae.cn/login；INTL www.trae.ai/login），第二步授权页 AuthURL2。
func (c *client) StartLogin(ctx context.Context, acc *core.Account) (core.LoginSession, error) {
	verifier, challenge := pkce()
	state := uuid()
	if acc.Metadata == nil {
		acc.Metadata = map[string]string{}
	}
	acc.Metadata["pkce_verifier"] = verifier
	acc.Metadata["oauth_state"] = state
	if acc.Metadata["machine_id"] == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		acc.Metadata["machine_id"] = hex.EncodeToString(b)
	}
	if acc.Metadata["device_id"] == "" {
		n := 16
		if acc.Region == "global" {
			n = 19
		}
		b := make([]byte, n)
		_, _ = rand.Read(b)
		sb := make([]byte, n)
		sb[0] = byte('1' + b[0]%9)
		for i := 1; i < n; i++ {
			sb[i] = byte('0' + b[i]%10)
		}
		acc.Metadata["device_id"] = string(sb)
	}

	authBase := "https://www.trae.cn/authorization"
	loginURL := "https://www.trae.cn/login"
	appVer := "3.3.100"
	if acc.Region == "global" {
		authBase = "https://www.trae.ai/authorization"
		loginURL = "https://www.trae.ai/login"
		appVer = "3.5.51"
	}
	callback := acc.Metadata["callback_url"]
	if callback == "" {
		callback = "http://127.0.0.1:17864/login/callback"
	}

	q := url.Values{}
	for k, v := range map[string]string{
		"client_id": oauthID, "login_version": "1", "auth_from": "trae",
		"login_channel": "native_ide", "plugin_version": pluginVer, "auth_type": "local",
		"hide_saas_login": "true", "redirect": "0", "login_trace_id": state,
		"auth_callback_url": callback, "machine_id": acc.Metadata["machine_id"],
		"device_id": acc.Metadata["device_id"], "x_device_id": acc.Metadata["device_id"],
		"x_machine_id": acc.Metadata["machine_id"], "x_device_type": "windows",
		"x_device_brand": "PC", "x_os_version": "windows", "x_env": "",
		"x_app_version": appVer, "x_app_type": "stable",
		"code_challenge": challenge, "code_challenge_method": "S256", "channel_name": "common",
	} {
		q.Set(k, v)
	}
	return core.LoginSession{
		SessionID:      state,
		AuthURL:        loginURL,
		AuthURL2:       authBase + "?" + q.Encode(),
		NeedLoginFirst: true,
		Message:        "① 先在打开的页面登录 Trae；② 登录成功后回到授权页完成授权；③ 回来等待结果",
	}, nil
}

// PollLogin：回调收到 code → POST {account}/trae/api/v3/oauth/ExchangeToken。
func (c *client) PollLogin(ctx context.Context, sessionID string, acc *core.Account) (bool, error) {
	code := acc.Metadata["oauth_code"]
	if code == "" {
		return false, nil
	}
	r := realm(acc)
	payload, _ := json.Marshal(map[string]any{
		"ClientID": oauthID, "AuthCode": code,
		"CodeVerifier": acc.Metadata["pkce_verifier"],
		"DeviceInfo":   map[string]any{"device_id": acc.Metadata["device_id"], "machine_id": acc.Metadata["machine_id"]},
		"IDEVersion":   r.ua,
	})
	st, raw, err := c.doJSON(ctx, http.MethodPost, r.account+"/trae/api/v3/oauth/ExchangeToken", c.ugHeaders(acc), payload)
	if err != nil {
		return true, err
	}
	var out struct {
		Token        string `json:"Token"`
		AccessToken  string `json:"AccessToken"`
		RefreshToken string `json:"RefreshToken"`
		UserID       string `json:"UserID"`
		Message      string `json:"message"`
	}
	_ = json.Unmarshal(raw, &out)
	tok := out.Token
	if tok == "" {
		tok = out.AccessToken
	}
	if st != 200 || tok == "" {
		return true, fmt.Errorf("trae ExchangeToken 失败 HTTP %d %s", st, out.Message)
	}
	if acc.Creds == nil {
		acc.Creds = map[string]string{}
	}
	acc.Creds["access_token"] = tok
	acc.Creds["refresh_token"] = out.RefreshToken
	if out.UserID != "" {
		acc.UID = out.UserID
	}
	if name := c.getUserInfo(ctx, acc, tok); name != "" {
		acc.Label = name
	}
	delete(acc.Metadata, "oauth_code")
	return true, nil
}

// getUserInfo：POST {account}/cloudide/api/v3/trae/GetUserInfo（Authorization 无 Bearer）。
func (c *client) getUserInfo(ctx context.Context, acc *core.Account, tok string) string {
	r := realm(acc)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Authorization", tok)
	h.Set("Accept", "*/*")
	h.Set("User-Agent", r.ua)
	st, raw, err := c.doJSON(ctx, http.MethodPost, r.account+"/cloudide/api/v3/trae/GetUserInfo", h, []byte("{}"))
	if err != nil || st != 200 {
		return ""
	}
	var out struct {
		Data struct {
			UserID   string `json:"user_id"`
			UserIDUp string `json:"UserID"`
			UserIDC  string `json:"userId"`
			Name     string `json:"name"`
			UserName string `json:"user_name"`
			Nickname string `json:"nickname"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &out)
	d := out.Data
	if uid := firstNonEmpty(d.UserID, firstNonEmpty(d.UserIDUp, d.UserIDC)); uid != "" && acc.UID == "" {
		acc.UID = uid
	}
	return firstNonEmpty(d.Name, firstNonEmpty(d.UserName, d.Nickname))
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// Package minimax：MiniMax（国内 account.minimax.cn / 国际 account.minimax.io）。
//
// 协议事实（对齐 minimax2api / SigninHub）：
//
//	· 登录：OAuth Device Authorization Grant + S256 PKCE（form-urlencoded）
//	· 签到：/minimax-cloud/api/v1/signin/status + /signin/claim（需签名）
//	· 余额：/minimax-cloud/api/v1/credit/details（需签名）
//	· 模型：{base}/models；反代：{base}/llm/v1/messages（Anthropic 格式）
package minimax

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ah5/internal/core"
)

const (
	baseCN       = "https://agent.minimax.cn/mavis/api/v1"
	baseGlobal   = "https://agent.minimax.io/mavis/api/v1"
	oauthCN      = "https://account.minimax.cn"
	oauthGlobal  = "https://account.minimax.io"
	cloudSuffix  = "/minimax-cloud/api/v1"
	anthropicVer = "2023-06-01"
)

func New() *core.Agent {
	a := core.NewAgent("minimax", "MiniMax")
	a.ModelPrefix = "minimax:"
	c := &client{http: core.NewHTTPClient(120 * time.Second)}
	a.Use(core.CapLogin, c).Use(core.CapCheckin, c).Use(core.CapBalance, c).Use(core.CapModels, c).Use(core.CapRelay, c)
	return a
}

type client struct{ http *http.Client }

func baseOf(acc *core.Account) string {
	if acc.Region == "global" {
		return baseGlobal
	}
	return baseCN
}

func oauthOf(acc *core.Account) string {
	if acc.Region == "global" {
		return oauthGlobal
	}
	return oauthCN
}

func tokenOf(acc *core.Account) string { return acc.Creds["access_token"] }

func (c *client) postForm(ctx context.Context, fullURL string, form url.Values) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewBufferString(form.Encode()))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, raw, nil
}

func (c *client) do(ctx context.Context, method, fullURL, token string, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if len(body) > 0 {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, raw, nil
}

func pkcePair() (verifier, challenge string, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return
	}
	verifier = base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return
}

func (c *client) SupportsRegion(region string) bool {
	return region == "cn" || region == "global" || region == ""
}

// StartLogin：POST {origin}/oauth2/device/code （form + S256 PKCE）。
func (c *client) StartLogin(ctx context.Context, acc *core.Account) (core.LoginSession, error) {
	verifier, challenge, err := pkcePair()
	if err != nil {
		return core.LoginSession{}, err
	}
	form := url.Values{}
	form.Set("client_id", "mcode-public")
	form.Set("scope", "agent.default")
	form.Set("audience", "agent-backend")
	form.Set("code_challenge", challenge)
	form.Set("code_challenge_method", "S256")
	st, raw, err := c.postForm(ctx, oauthOf(acc)+"/oauth2/device/code", form)
	if err != nil {
		return core.LoginSession{}, err
	}
	if st != 200 {
		return core.LoginSession{}, fmt.Errorf("minimax device code HTTP %d: %s", st, truncate(string(raw), 160))
	}
	var dev struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		VerifyComplete  string `json:"verification_uri_complete"`
		Interval        int    `json:"interval"`
	}
	if err := json.Unmarshal(raw, &dev); err != nil || dev.DeviceCode == "" {
		return core.LoginSession{}, fmt.Errorf("minimax device code 失败: %s", truncate(string(raw), 160))
	}
	if acc.Metadata == nil {
		acc.Metadata = map[string]string{}
	}
	acc.Metadata["device_code"] = dev.DeviceCode
	acc.Metadata["pkce_verifier"] = verifier
	verifyURL := dev.VerifyComplete
	if verifyURL == "" {
		verifyURL = dev.VerificationURI
	}
	return core.LoginSession{
		SessionID: dev.DeviceCode, AuthURL: verifyURL, UserCode: dev.UserCode,
		Message: "请在浏览器打开链接并输入验证码完成授权",
	}, nil
}

// PollLogin：POST {origin}/oauth2/token（form）轮询。
func (c *client) PollLogin(ctx context.Context, sessionID string, acc *core.Account) (bool, error) {
	tf := url.Values{}
	tf.Set("client_id", "mcode-public")
	tf.Set("device_code", sessionID)
	tf.Set("grant_type", "urn:ietf:params:oauth:grant-type:device_code")
	if v := acc.Metadata["pkce_verifier"]; v != "" {
		tf.Set("code_verifier", v)
	}
	st, raw, err := c.postForm(ctx, oauthOf(acc)+"/oauth2/token", tf)
	if err != nil {
		return false, err
	}
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		Error        string `json:"error"`
	}
	_ = json.Unmarshal(raw, &tok)
	if st == 200 && tok.AccessToken != "" {
		if acc.Creds == nil {
			acc.Creds = map[string]string{}
		}
		acc.Creds["access_token"] = tok.AccessToken
		acc.Creds["refresh_token"] = tok.RefreshToken
		if p, perr := c.fetchProfile(ctx, acc, tok.AccessToken); perr == nil && p != nil {
			if p.UserID != "" {
				acc.UID = "u" + p.UserID
				acc.Metadata["userId"] = p.UserID
			}
			if p.UserName != "" {
				acc.Label = p.UserName
				acc.Metadata["nickname"] = p.UserName
			}
		}
		return true, nil
	}
	if tok.Error == "authorization_pending" || tok.Error == "slow_down" {
		return false, nil
	}
	if tok.Error != "" {
		return true, fmt.Errorf("minimax oauth: %s", tok.Error)
	}
	return false, nil
}

type mmProfile struct {
	UserID   string `json:"user_id"`
	UserName string `json:"user_name"`
	Email    string `json:"email"`
	Avatar   string `json:"avatar_url"`
}

func (c *client) fetchProfile(ctx context.Context, acc *core.Account, token string) (*mmProfile, error) {
	base := baseOf(acc)
	if i := strings.Index(base, "/mavis/api/"); i >= 0 {
		base = base[:i]
	}
	u := strings.TrimRight(base, "/") + "/matrix/api/v1/user/profile"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("profile HTTP %d", resp.StatusCode)
	}
	var p mmProfile
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

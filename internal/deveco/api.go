package deveco

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ===== 换票 =====

// ExchangeTempToken: tempToken → jwtToken → accessToken/refreshToken。
func (c *Client) ExchangeTempToken(ctx context.Context, tempToken string) (jwtToken, access, refresh string, expAt time.Time, realName string, err error) {
	if i := strings.Index(tempToken, "&"); i >= 0 {
		tempToken = tempToken[:i]
	}
	q := url.Values{}
	q.Set("tempToken", tempToken)
	q.Set("site", "CN")
	q.Set("version", "1.0.0")
	q.Set("appid", AppID)
	st, raw, err := c.authGet(ctx, StudioBase+"/authrouter/auth/api/temptoken/check?"+q.Encode(), nil)
	if err != nil {
		return "", "", "", time.Time{}, "", fmt.Errorf("deveco: 交换 JWT 请求失败: %w", err)
	}
	if st != http.StatusOK {
		return "", "", "", time.Time{}, "", fmt.Errorf("deveco: 交换 JWT 失败 HTTP %d: %s", st, truncate(string(raw), 160))
	}
	jwtToken = strings.TrimSpace(string(raw))
	if len(strings.Split(jwtToken, ".")) != 3 {
		return "", "", "", time.Time{}, "", fmt.Errorf("deveco: 未返回合法 JWT（前 80 字节: %s）", truncate(jwtToken, 80))
	}
	access, refresh, expAt, realName, err = c.RefreshWith(ctx, jwtToken, false)
	if err != nil {
		return jwtToken, "", "", time.Time{}, "", err
	}
	return jwtToken, access, refresh, expAt, realName, nil
}

// RefreshWith 用 jwtToken 换 accessToken（refresh=true 用于续期）。
func (c *Client) RefreshWith(ctx context.Context, jwtToken string, refresh bool) (access, refreshTok string, expAt time.Time, realName string, err error) {
	h := http.Header{}
	h.Set("jwtToken", jwtToken)
	if refresh {
		h.Set("refresh", "true")
	} else {
		h.Set("refresh", "false")
	}
	st, raw, err := c.authGet(ctx, StudioBase+"/authrouter/auth/api/jwToken/check", h)
	if err != nil {
		return "", "", time.Time{}, "", fmt.Errorf("deveco: 校验 JWT 请求失败: %w", err)
	}
	if st == http.StatusUnauthorized || st == http.StatusForbidden {
		return "", "", time.Time{}, "", fmt.Errorf("deveco: 华为登录已失效（HTTP %d），请重新登录", st)
	}
	if st != http.StatusOK {
		return "", "", time.Time{}, "", fmt.Errorf("deveco: 校验 JWT 失败 HTTP %d: %s", st, truncate(string(raw), 160))
	}
	var out struct {
		Status   bool `json:"status"`
		UserInfo struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			RealName     any    `json:"realName"`
		} `json:"userInfo"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", "", time.Time{}, "", fmt.Errorf("deveco: 解析 JWT 校验响应失败: %w", err)
	}
	if out.UserInfo.AccessToken == "" {
		return "", "", time.Time{}, "", fmt.Errorf("deveco: JWT 校验未返回 accessToken（status=%v）", out.Status)
	}
	return out.UserInfo.AccessToken, out.UserInfo.RefreshToken, time.Now().Add(28 * time.Minute), fmt.Sprintf("%v", out.UserInfo.RealName), nil
}

// ensureToken 在 accessToken 缺失/临期时用 jwtToken 续期，并回写账号。
func (c *Client) ensureToken(ctx context.Context, acc *Account) (string, error) {
	if acc.AccessToken != "" && acc.AccessExpMs > 0 && time.Now().UnixMilli() < acc.AccessExpMs {
		return acc.AccessToken, nil
	}
	if acc.JWTToken == "" {
		return "", fmt.Errorf("deveco: 未登录（缺 jwt_token），请先在面板完成浏览器登录")
	}
	access, refresh, expAt, realName, err := c.RefreshWith(ctx, acc.JWTToken, true)
	if err != nil {
		return "", err
	}
	acc.AccessToken = access
	if refresh != "" {
		acc.RefreshToken = refresh
	}
	acc.AccessExpMs = expAt.UnixMilli()
	if realName != "" {
		acc.RealName = realName
	}
	// 回写号池（同 id 更新）
	_ = UpdatePool(func(f *PoolFile) error {
		for _, a := range f.Accounts {
			if a != nil && a.ID == acc.ID {
				a.AccessToken = acc.AccessToken
				a.RefreshToken = acc.RefreshToken
				a.AccessExpMs = acc.AccessExpMs
				if acc.RealName != "" {
					a.RealName = acc.RealName
				}
				return nil
			}
		}
		return nil
	})
	return access, nil
}

func (c *Client) authGet(ctx context.Context, u string, h http.Header) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", authUA)
	req.Header.Set("accept-language", "zh-CN")
	for k, vs := range h {
		for _, v := range vs {
			req.Header.Set(k, v)
		}
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw, nil
}

// apiHeaders 数据面请求头（推理/额度/模型共用）。
func (c *Client) apiHeaders(acc *Account, tok string) http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+tok)
	h.Set("Content-Type", "application/json")
	h.Set("lang", "cn")
	h.Set("User-Agent", "deveco/"+ClientVersion)
	h.Set("x-deveco-client", "deveco-code@"+ClientVersion)
	h.Set("x-deveco-agent", "build")
	h.Set("Chat-Id", hexN(16))
	sess := hexN(16)
	if len(sess) > 32 {
		sess = sess[:32]
	}
	h.Set("Session-Id", sess)
	return h
}

func (c *Client) doJSON(ctx context.Context, method, u string, h http.Header, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header = h
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, raw, nil
}

// ===== 额度 =====

// Usage 账号额度快照。
type Usage struct {
	Kind      string    `json:"kind"` // hourly | credit
	Available float64   `json:"available"`
	Used      float64   `json:"used"`
	Total     float64   `json:"total"`
	Unit      string    `json:"unit"`
	ResetAt   string    `json:"reset_at,omitempty"`
	FetchedAt time.Time `json:"fetched_at"`
}

// QueryUsage 查额度：优先 token 池（queryUsageQuota.userHourly），回退积分。
func (c *Client) QueryUsage(ctx context.Context, acc *Account) (*Usage, error) {
	tok, err := c.ensureToken(ctx, acc)
	if err != nil {
		return nil, err
	}
	h := c.apiHeaders(acc, tok)
	st, raw, err := c.doJSON(ctx, http.MethodPost, StudioBase+"/sse/codeGenie/queryUsageQuota", h, []byte("{}"))
	if err == nil && st == http.StatusOK {
		if u, ok := parseQuota(raw); ok {
			return u, nil
		}
	}
	st, raw, err = c.doJSON(ctx, http.MethodPost, StudioBase+"/codeGenie/credit/query", h, []byte("{}"))
	if err != nil {
		return nil, fmt.Errorf("deveco: 额度查询失败: %w", err)
	}
	if st != http.StatusOK {
		return nil, fmt.Errorf("deveco: 额度查询 HTTP %d: %s", st, truncate(string(raw), 160))
	}
	var cc struct {
		Code int `json:"code"`
		Data struct {
			AvailableCredit    json.Number `json:"availableCredit"`
			TotalUsedCredit    json.Number `json:"totalUsedCredit"`
			TotalGrantedCredit json.Number `json:"totalGrantedCredit"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &cc); err != nil {
		return nil, fmt.Errorf("deveco: 解析积分响应失败: %w", err)
	}
	avail, _ := cc.Data.AvailableCredit.Float64()
	used, _ := cc.Data.TotalUsedCredit.Float64()
	total, _ := cc.Data.TotalGrantedCredit.Float64()
	return &Usage{Kind: "credit", Available: avail, Used: used, Total: total, Unit: "积分", FetchedAt: time.Now()}, nil
}

func parseQuota(raw []byte) (*Usage, bool) {
	var out struct {
		Data struct {
			UserHourly struct {
				Enabled bool                      `json:"enabled"`
				Usage   map[string]map[string]any `json:"usage"`
				Next    string                    `json:"nextResetTime"`
			} `json:"userHourly"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, false
	}
	w := out.Data.UserHourly
	if !w.Enabled {
		return nil, false
	}
	var total, used float64
	for _, m := range w.Usage {
		if t, ok := num(m["total"]); ok && t > total {
			total = t
		}
		if u, ok := num(m["used"]); ok && u > used {
			used = u
		}
	}
	if total <= 0 {
		return nil, false
	}
	return &Usage{Kind: "hourly", Available: total - used, Used: used, Total: total, Unit: "token", ResetAt: w.Next, FetchedAt: time.Now()}, true
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	}
	return 0, false
}

// ===== 模型清单 =====

type Model struct {
	ID            string `json:"id"`
	ContextWindow int64  `json:"context_length,omitempty"`
	MaxOutput     int64  `json:"max_output_tokens,omitempty"`
}

// Models 动态拉 modelConfig。
func (c *Client) Models(ctx context.Context, acc *Account) ([]Model, error) {
	tok, err := c.ensureToken(ctx, acc)
	if err != nil {
		return nil, err
	}
	h := c.apiHeaders(acc, tok)
	u := StudioBase + "/codeGenie/modelConfig?localVersion=0&pluginVersion=CLI." + ClientVersion
	st, raw, err := c.doJSON(ctx, http.MethodGet, u, h, nil)
	if err != nil {
		return nil, fmt.Errorf("deveco: 拉模型清单失败: %w", err)
	}
	if st != http.StatusOK {
		return nil, fmt.Errorf("deveco: 模型清单 HTTP %d: %s", st, truncate(string(raw), 160))
	}
	var out struct {
		Body struct {
			InnerModels []struct {
				Protocol  string `json:"protocol"`
				ModelCfgs []struct {
					ModelID       string `json:"model_id"`
					ContextWindow int64  `json:"context_window"`
					Output        any    `json:"output"`
				} `json:"model_configs"`
			} `json:"inner_models"`
		} `json:"body"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("deveco: 解析模型清单失败: %w", err)
	}
	var models []Model
	for _, im := range out.Body.InnerModels {
		for _, mc := range im.ModelCfgs {
			if mc.ModelID == "" {
				continue
			}
			m := Model{ID: mc.ModelID, ContextWindow: mc.ContextWindow}
			if f, ok := num(mc.Output); ok {
				m.MaxOutput = int64(f)
			}
			models = append(models, m)
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("deveco: modelConfig 未返回任何模型（可能需要实名/中国区账号）")
	}
	return models, nil
}

// ===== 推理 =====

// ChatOptions 推理参数。
type ChatOptions struct {
	Model    string
	Messages []map[string]any
	Stream   bool
}

// Chat 转发到 DevEco OpenAI 兼容端点（上游强制 SSE，统一走流式路径，内部拼完整响应）。
func (c *Client) Chat(ctx context.Context, acc *Account, opt ChatOptions) (string, string, error) {
	tok, err := c.ensureToken(ctx, acc)
	if err != nil {
		return "", "", err
	}
	payload, _ := json.Marshal(map[string]any{
		"model":    opt.Model,
		"messages": opt.Messages,
		"stream":   true,
	})
	h := c.apiHeaders(acc, tok)
	h.Set("Accept", "text/event-stream")
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, maasBase+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return "", "", err
	}
	httpReq.Header = h
	resp, err := c.httpClient().Do(httpReq)
	if err != nil {
		return "", "", fmt.Errorf("deveco: 推理请求失败: %w", err)
	}
	defer resp.Body.Close()
	defer c.exitQueue(acc, opt.Model, tok)
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusUnauthorized {
			return "", "", fmt.Errorf("deveco: 登录态失效（401），请重新登录: %s", truncate(string(raw), 120))
		}
		return "", "", fmt.Errorf("deveco: 推理 HTTP %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}
	var text strings.Builder
	var respID string
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if data == "" || data == "[DONE]" {
			continue
		}
		var ev map[string]any
		if json.Unmarshal([]byte(data), &ev) != nil {
			continue
		}
		if id, ok := ev["id"].(string); ok && id != "" {
			respID = id
		}
		if chs, ok := ev["choices"].([]any); ok && len(chs) > 0 {
			if ch, ok := chs[0].(map[string]any); ok {
				if d, ok := ch["delta"].(map[string]any); ok {
					if s, ok := d["content"].(string); ok {
						text.WriteString(s)
					}
					if s, ok := d["reasoning_content"].(string); ok {
						text.WriteString(s)
					}
				}
				if msg, ok := ch["message"].(map[string]any); ok {
					if s, ok := msg["content"].(string); ok {
						text.WriteString(s)
					}
				}
			}
		}
	}
	return respID, text.String(), nil
}

func (c *Client) exitQueue(acc *Account, model, tok string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	u := StudioBase + "/sse/codeGenie/exitSessionQueue?modelId=" + url.QueryEscape(model)
	_, _, _ = c.doJSON(ctx, http.MethodPost, u, c.apiHeaders(acc, tok), []byte("{}"))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

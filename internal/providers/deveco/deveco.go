// Package deveco 是华为 DevEco Code（CodeGenie）的 provider。
//
// 协议事实来源（只取原理，不搬代码；2026-12-13 实测/源码核实）：
//   - 登录：浏览器打开 https://cn.devecostudio.huawei.com/console/DevEcoIDE/apply?port=&appid=&code=
//     官方前端（consent-efd4e863.js）实测确认：端口只校验 /^[0-9]*$/，
//     完成后 POST/GET 到 http://localhost:<port>/callback?tempToken=&siteId=[&code=]，
//     siteId 必须为 1（仅中国大陆账号），且需已实名。
//   - 换 JWT：GET /authrouter/auth/api/temptoken/check?tempToken=&site=CN&version=1.0.0&appid=1008
//     返回体为纯 JWT（3 段）。
//   - 换 accessToken：GET /authrouter/auth/api/jwToken/check，头 jwtToken + refresh:false
//     -> { status, userInfo:{ accessToken, refreshToken, realName } }；30 分钟有效。
//   - 续期：同一端点，refresh:true（提前 5 分钟刷新）。
//   - 模型清单：GET /codeGenie/modelConfig?localVersion=0&pluginVersion=CLI.<ver>
//   - 额度：POST /sse/codeGenie/queryUsageQuota，body {}，
//     -> data.userHourly.usage.<model>.{used,total,remaining} + nextResetTime（每天 00:00 重置）
//     （账号若走积分制则 /codeGenie/credit/query -> data.availableCredit/totalUsedCredit/totalGrantedCredit）
//   - 推理：POST /sse/codeGenie/maas/v2/chat/completions（必须 stream:true）
//          非流式 POST /sse/codeGenie/maas/v2/no-stream/chat/completions
//     头：Authorization: Bearer <access>、Chat-Id 32hex、Session-Id ≤32 字符、
//         x-deveco-client、x-deveco-agent、User-Agent: deveco/<ver>、lang: cn
//   - 每轮结束/流中断：POST /sse/codeGenie/exitSessionQueue?modelId=<model>（释放并发槽）
//
// 本 provider 无签到概念（额度每天自动重置），故不装配 Checkiner。
package deveco

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ah4/internal/core"
)

const (
	// studioBase 是 DevEco 统一网关（登录、模型、额度、推理全在同一个域下）。
	studioBase = "https://cn.devecostudio.huawei.com"
	// appID 取自官方前端/CLI 实际使用的值。
	appID = "1008"
	// clientVersion 同时用于 x-deveco-client 与 modelConfig 的 pluginVersion。
	clientVersion = "0.2.6"
	// authUA 是登录换票时官方 CLI 使用的 UA（换票接口对 UA 敏感）。
	authUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

	maasBase = studioBase + "/sse/codeGenie/maas/v2"
)

// New 装配 DevEco provider：登录/余额/模型/反代（无签到）。
func New() *core.Agent {
	a := core.NewAgent("deveco", "华为 DevEco Code")
	a.ModelPrefix = "deveco:"
	c := &client{http: core.NewHTTPClient(120 * time.Second)}
	a.Use(core.CapLogin, c)
	a.Use(core.CapBalance, c)
	a.Use(core.CapModels, c)
	a.Use(core.CapRelay, c)
	a.SetMeta("name", "华为 DevEco Code")
	a.SetMeta("regions", "cn")
	return a
}

type client struct{ http *http.Client }
func (c *client) SupportsRegion(region string) bool { return region == "cn" || region == "" }


func tokenOf(acc *core.Account) string { return acc.Creds["access_token"] }

// hexN 生成 n 字节随机数的 hex（用于 state / Chat-Id）。
func hexN(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ===== 登录（两阶段：给授权 URL，等本地回调解出 token）=====

// StartLogin 返回华为账号授权页。端口由 panel 传入的 metadata["callback_port"] 决定，
// 缺省用 17865（不与官方 CLI 的 10101/34567-34570 抢，避免"一个账号只能一人刷新"的冲突）。
// 回调主机必须是 localhost（官方前端硬编码 "http://localhost:"）。
func (c *client) StartLogin(ctx context.Context, acc *core.Account) (core.LoginSession, error) {
	if acc.Metadata == nil {
		acc.Metadata = map[string]string{}
	}
	port := acc.Metadata["callback_port"]
	if port == "" {
		port = "17865"
	}
	if _, err := strconv.Atoi(port); err != nil {
		return core.LoginSession{}, fmt.Errorf("deveco.StartLogin: callback_port 必须是数字: %q", port)
	}
	state := hexN(16)
	acc.Metadata["oauth_state"] = state
	acc.Metadata["callback_port"] = port
	// 记录本次授权完成后的回跳页（官方要求回调 302 到这两个页面之一，仅影响浏览器观感）
	acc.Metadata["site_id"] = "1"

	q := url.Values{}
	q.Set("port", port)
	q.Set("appid", appID)
	q.Set("code", state)
	authURL := studioBase + "/console/DevEcoIDE/apply?" + q.Encode()

	return core.LoginSession{
		SessionID: state,
		AuthURL:   authURL,
		Message:   "在打开的页面用中国大陆华为账号登录（需已实名）。登录完成后浏览器会提示成功，回到此页点「检查登录」。",
	}, nil
}

// PollLogin 读取回调写入的 tempToken，解出 access_token。
// 回调由 core.LoginManager 的 /login/callback 接收，字段写进 acc.Metadata。
func (c *client) PollLogin(ctx context.Context, sessionID string, acc *core.Account) (bool, error) {
	if tokenOf(acc) != "" {
		return true, nil
	}
	tempToken := acc.Metadata["temp_token"]
	if tempToken == "" {
		return false, nil // 用户还没完成浏览器授权
	}
	if acc.Metadata["site_id_done"] != "1" {
		return true, fmt.Errorf("deveco: 仅支持中国大陆华为账号（siteId=%q）", acc.Metadata["site_id"])
	}
	if err := c.exchange(ctx, acc, tempToken); err != nil {
		return true, err
	}
	acc.Metadata["access_expires_at"] = strconv.FormatInt(time.Now().Add(28*time.Minute).Unix(), 10)
	return true, nil
}

// exchange：tempToken -> jwtToken -> accessToken/refreshToken。
func (c *client) exchange(ctx context.Context, acc *core.Account, tempToken string) error {
	// 官方回调里 tempToken 可能带 "&" 后缀，只取第一段（实测项目一致做法）。
	if i := strings.Index(tempToken, "&"); i >= 0 {
		tempToken = tempToken[:i]
	}
	q := url.Values{}
	q.Set("tempToken", tempToken)
	q.Set("site", "CN")
	q.Set("version", "1.0.0")
	q.Set("appid", appID)
	st, raw, err := c.authGet(ctx, studioBase+"/authrouter/auth/api/temptoken/check?"+q.Encode(), nil)
	if err != nil {
		return fmt.Errorf("deveco: 交换 JWT 请求失败: %w", err)
	}
	if st != http.StatusOK {
		return fmt.Errorf("deveco: 交换 JWT 失败 HTTP %d: %s", st, truncate(string(raw), 160))
	}
	jwtToken := strings.TrimSpace(string(raw))
	if len(strings.Split(jwtToken, ".")) != 3 {
		return fmt.Errorf("deveco: 未返回合法 JWT（前 80 字节: %s）", truncate(jwtToken, 80))
	}
	acc.Creds["jwt_token"] = jwtToken
	return c.refreshWith(ctx, acc, jwtToken, false)
}

// refreshWith 用 jwtToken 换 accessToken。refresh=true 用于续期。
func (c *client) refreshWith(ctx context.Context, acc *core.Account, jwtToken string, refresh bool) error {
	h := http.Header{}
	h.Set("jwtToken", jwtToken)
	if refresh {
		h.Set("refresh", "true")
	} else {
		h.Set("refresh", "false")
	}
	st, raw, err := c.authGet(ctx, studioBase+"/authrouter/auth/api/jwToken/check", h)
	if err != nil {
		return fmt.Errorf("deveco: 校验 JWT 请求失败: %w", err)
	}
	if st == http.StatusUnauthorized || st == http.StatusForbidden {
		return fmt.Errorf("deveco: 华为登录已失效（HTTP %d），请重新登录", st)
	}
	if st != http.StatusOK {
		return fmt.Errorf("deveco: 校验 JWT 失败 HTTP %d: %s", st, truncate(string(raw), 160))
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
		return fmt.Errorf("deveco: 解析 JWT 校验响应失败: %w", err)
	}
	if out.UserInfo.AccessToken == "" {
		return fmt.Errorf("deveco: JWT 校验未返回 accessToken（status=%v）", out.Status)
	}
	if acc.Creds == nil {
		acc.Creds = map[string]string{}
	}
	acc.Creds["access_token"] = out.UserInfo.AccessToken
	if out.UserInfo.RefreshToken != "" {
		acc.Creds["refresh_token"] = out.UserInfo.RefreshToken
	}
	acc.Metadata["real_name"] = fmt.Sprintf("%v", out.UserInfo.RealName)
	return nil
}

// ensureToken 在 accessToken 缺失/临近过期时用 jwtToken 续期。
func (c *client) ensureToken(ctx context.Context, acc *core.Account) (string, error) {
	tok := tokenOf(acc)
	exp, _ := strconv.ParseInt(acc.Metadata["access_expires_at"], 10, 64)
	if tok != "" && (exp == 0 || time.Now().Unix() < exp) {
		return tok, nil
	}
	jwtToken := acc.Creds["jwt_token"]
	if jwtToken == "" {
		return "", fmt.Errorf("deveco: 未登录（缺 jwt_token），请先在面板完成浏览器登录")
	}
	if err := c.refreshWith(ctx, acc, jwtToken, true); err != nil {
		return "", err
	}
	acc.Metadata["access_expires_at"] = strconv.FormatInt(time.Now().Add(28*time.Minute).Unix(), 10)
	return tokenOf(acc), nil
}

// authGet 是换票类接口的 GET（需要登录专用 UA 与语言头）。
func (c *client) authGet(ctx context.Context, u string, h http.Header) (int, []byte, error) {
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
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, raw, nil
}

// apiHeaders 构造数据面请求头（推理/额度/模型共用）。
func (c *client) apiHeaders(acc *core.Account, tok string) http.Header {
	h := http.Header{}
	h.Set("Authorization", "Bearer "+tok)
	h.Set("Content-Type", "application/json")
	h.Set("lang", "cn")
	h.Set("User-Agent", "deveco/"+clientVersion)
	h.Set("x-deveco-client", "deveco-code@"+clientVersion)
	h.Set("x-deveco-agent", "build")
	// Chat-Id 固定 32 hex；Session-Id 上限 32 字符，超长会 400。
	chatID := acc.Metadata["chat_id"]
	if chatID == "" {
		chatID = hexN(16)
		acc.Metadata["chat_id"] = chatID
	}
	h.Set("Chat-Id", chatID)
	sess := acc.Metadata["session_id"]
	if sess == "" {
		sess = hexN(16)
		acc.Metadata["session_id"] = sess
	}
	if len(sess) > 32 {
		sess = sess[:32]
	}
	h.Set("Session-Id", sess)
	return h
}

// doJSON 发 JSON 请求并读回包。
func (c *client) doJSON(ctx context.Context, method, u string, h http.Header, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header = h
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, raw, nil
}

// ===== 余额/额度 =====

// Balance 查额度：优先 token 池（queryUsageQuota.userHourly），
// 若账号未启用该窗口则回退积分（credit/query.availableCredit）。
func (c *client) Balance(ctx context.Context, acc *core.Account) (core.Balance, error) {
	tok, err := c.ensureToken(ctx, acc)
	if err != nil {
		return core.Balance{}, err
	}
	h := c.apiHeaders(acc, tok)

	// 1) token 池
	st, raw, err := c.doJSON(ctx, http.MethodPost, studioBase+"/sse/codeGenie/queryUsageQuota", h, []byte("{}"))
	if err == nil && st == http.StatusOK {
		if b, ok := parseQuota(raw); ok {
			b.FetchedAt = time.Now()
			return b, nil
		}
	}

	// 2) 积分制账号
	st, raw, err = c.doJSON(ctx, http.MethodPost, studioBase+"/codeGenie/credit/query", h, []byte("{}"))
	if err != nil {
		return core.Balance{}, fmt.Errorf("deveco: 额度查询失败: %w", err)
	}
	if st != http.StatusOK {
		return core.Balance{}, fmt.Errorf("deveco: 额度查询 HTTP %d: %s", st, truncate(string(raw), 160))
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
		return core.Balance{}, fmt.Errorf("deveco: 解析积分响应失败: %w", err)
	}
	avail, _ := cc.Data.AvailableCredit.Float64()
	used, _ := cc.Data.TotalUsedCredit.Float64()
	return core.Balance{Available: avail, Used: used, Unit: "积分", FetchedAt: time.Now()}, nil
}

// parseQuota 解析 queryUsageQuota 的 userHourly 窗口。
// 结构：data.userHourly.enabled / usage.<任意模型 key>.{used,total,remaining} / nextResetTime
// 注意 used 是绝对量，不是百分比（直接当百分比会显示成天文数字）。
func parseQuota(raw []byte) (core.Balance, bool) {
	var out struct {
		Data struct {
			UserHourly struct {
				Enabled bool                     `json:"enabled"`
				Usage   map[string]map[string]any `json:"usage"`
				Next    string                   `json:"nextResetTime"`
			} `json:"userHourly"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return core.Balance{}, false
	}
	w := out.Data.UserHourly
	if !w.Enabled {
		return core.Balance{}, false
	}
	// 共享池：取任意一个模型项的 total 作为池大小，used 取最大值近似已用。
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
		return core.Balance{}, false
	}
	b := core.Balance{
		Available: total - used,
		Used:      used,
		Unit:      "token",
		FetchedAt: time.Now(),
	}
	if t, ok := parseResetTime(w.Next); ok {
		b.ResetAt = t
	}
	return b, true
}

// parseResetTime 解析 "2026-12-14 00:00:00"（东八区墙钟）。
func parseResetTime(s string) (time.Time, bool) {
	if s == "" {
		return time.Time{}, false
	}
	loc := time.FixedZone("CST", 8*3600)
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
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

// Models 动态拉 modelConfig（官方会增删模型，不能硬编码）。
func (c *client) Models(ctx context.Context, acc *core.Account) ([]core.ModelInfo, error) {
	tok, err := c.ensureToken(ctx, acc)
	if err != nil {
		return nil, err
	}
	h := c.apiHeaders(acc, tok)
	u := studioBase + "/codeGenie/modelConfig?localVersion=0&pluginVersion=CLI." + clientVersion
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
				Protocol   string `json:"protocol"`
				GroupName  string `json:"group_name"`
				ModelCfgs  []struct {
					ModelID        string `json:"model_id"`
					ThinkingMode   string `json:"thinking_mode"`
					ContextWindow  int64  `json:"context_window"`
					Output         any    `json:"output"`
					InputModality  []string `json:"input_modalities"`
				} `json:"model_configs"`
			} `json:"inner_models"`
		} `json:"body"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("deveco: 解析模型清单失败: %w", err)
	}
	var models []core.ModelInfo
	for _, im := range out.Body.InnerModels {
		for _, mc := range im.ModelCfgs {
			if mc.ModelID == "" {
				continue
			}
			mi := core.ModelInfo{
				ID:            "deveco:" + mc.ModelID,
				Name:          mc.ModelID,
				ContextWindow: mc.ContextWindow,
			}
			if mi.ContextWindow == 0 {
				mi.ContextWindow = 32768
			}
			if f, ok := num(mc.Output); ok {
				mi.MaxOutput = int64(f)
			}
			if mi.MaxOutput == 0 {
				mi.MaxOutput = 8192
			}
			if len(mc.InputModality) > 0 {
				mi.Description = "输入: " + strings.Join(mc.InputModality, "/")
			}
			if im.Protocol != "" {
				mi.Description = strings.TrimSpace(mi.Description + " 协议:" + im.Protocol)
			}
			models = append(models, mi)
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("deveco: modelConfig 未返回任何模型（可能需要实名/中国区账号）")
	}
	return models, nil
}

// ===== 反代 =====

// Relay 转发到 DevEco 的 OpenAI 兼容端点。
// 上游强制 SSE（stream:true），故统一走流式路径，内部拼成完整响应返回。
func (c *client) Relay(ctx context.Context, acc *core.Account, req core.ChatRequest) (core.ChatResponse, error) {
	tok, err := c.ensureToken(ctx, acc)
	if err != nil {
		return core.ChatResponse{}, err
	}
	model := strings.TrimPrefix(req.Model, "deveco:")

	msgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		role := m.Role
		switch role {
		case "system", "assistant", "user":
		default:
			role = "user"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": m.Content})
	}
	payload, _ := json.Marshal(map[string]any{
		"model":    model,
		"messages": msgs,
		"stream":   true,
	})

	h := c.apiHeaders(acc, tok)
	h.Set("Accept", "text/event-stream")
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, maasBase+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		return core.ChatResponse{}, err
	}
	httpReq.Header = h
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return core.ChatResponse{}, fmt.Errorf("deveco: 推理请求失败: %w", err)
	}
	defer resp.Body.Close()
	// 无论成败都要释放并发槽，否则会占住该模型的队列位
	defer c.exitQueue(acc, model, tok)

	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusUnauthorized {
			return core.ChatResponse{}, fmt.Errorf("deveco: 登录态失效（401），请重新登录: %s", truncate(string(raw), 120))
		}
		return core.ChatResponse{}, fmt.Errorf("deveco: 推理 HTTP %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}

	var text strings.Builder
	var respID, respModel string
	var usage core.Usage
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
		if m, ok := ev["model"].(string); ok && m != "" {
			respModel = m
		}
		if u, ok := ev["usage"].(map[string]any); ok {
			if v, ok := num(u["prompt_tokens"]); ok {
				usage.PromptTokens = int(v)
			}
			if v, ok := num(u["completion_tokens"]); ok {
				usage.CompletionTokens = int(v)
			}
		}
		if chs, ok := ev["choices"].([]any); ok && len(chs) > 0 {
			if ch, ok := chs[0].(map[string]any); ok {
				if d, ok := ch["delta"].(map[string]any); ok {
					if s, ok := d["content"].(string); ok {
						text.WriteString(s)
					}
					// 部分模型把推理内容放在 reasoning_content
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
	if respModel == "" {
		respModel = model
	}
	return core.ChatResponse{ID: respID, Model: respModel, Content: text.String(), Usage: usage}, nil
}

// exitQueue 释放上游并发槽（官方 CLI 每轮结束都会调）。
func (c *client) exitQueue(acc *core.Account, model, tok string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	u := studioBase + "/sse/codeGenie/exitSessionQueue?modelId=" + url.QueryEscape(model)
	_, _, _ = c.doJSON(ctx, http.MethodPost, u, c.apiHeaders(acc, tok), []byte("{}"))
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

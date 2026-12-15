package minimax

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

// Checkin：签名 GET /signin/status → 未领则签名 POST /signin/claim。
func (c *client) Checkin(ctx context.Context, acc *core.Account) (core.CheckinResult, error) {
	if tokenOf(acc) == "" {
		return core.CheckinResult{}, fmt.Errorf("minimax: 未登录（缺 access_token）")
	}
	st, raw, err := c.signedRequest(ctx, acc, http.MethodGet, cloudSuffix+"/signin/status", "")
	if err != nil {
		return core.CheckinResult{}, err
	}
	if st != 200 {
		return core.CheckinResult{}, fmt.Errorf("signin/status HTTP %d: %s", st, truncate(string(raw), 120))
	}
	var status struct {
		Data struct {
			Days []struct {
				Today  bool `json:"is_today"`
				Status int  `json:"status"`
			} `json:"days"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &status)
	for _, d := range status.Data.Days {
		if d.Today && d.Status == 3 {
			return core.CheckinResult{Status: core.CheckinAlready, Message: "今日已领取", At: time.Now()}, nil
		}
	}
	st, raw, err = c.signedRequest(ctx, acc, http.MethodPost, cloudSuffix+"/signin/claim", "{}")
	if err != nil {
		return core.CheckinResult{}, err
	}
	if st != 200 {
		return core.CheckinResult{}, fmt.Errorf("signin/claim HTTP %d: %s", st, truncate(string(raw), 120))
	}
	var claim struct {
		Data struct {
			ClaimResult int     `json:"claim_result"`
			Points      float64 `json:"points"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &claim)
	switch claim.Data.ClaimResult {
	case 1:
		return core.CheckinResult{Status: core.CheckinOK, Message: fmt.Sprintf("签到成功 +%.0f 积分", claim.Data.Points), At: time.Now()}, nil
	case 2:
		return core.CheckinResult{Status: core.CheckinAlready, Message: "今日已领取", At: time.Now()}, nil
	default:
		return core.CheckinResult{Status: core.CheckinFailed, Message: fmt.Sprintf("未知领取结果 %d", claim.Data.ClaimResult), At: time.Now()}, nil
	}
}

// Balance：签名 GET /credit/details。
func (c *client) Balance(ctx context.Context, acc *core.Account) (core.Balance, error) {
	st, raw, err := c.signedRequest(ctx, acc, http.MethodGet, cloudSuffix+"/credit/details", "")
	if err != nil {
		return core.Balance{}, err
	}
	if st != 200 {
		return core.Balance{}, fmt.Errorf("credit/details HTTP %d", st)
	}
	var r struct {
		Details []struct {
			Remaining string `json:"remaining_amount"`
			ExpireAt  int64  `json:"expire_at_ms"`
		} `json:"details"`
	}
	_ = json.Unmarshal(raw, &r)
	b := core.Balance{Unit: "credit", FetchedAt: time.Now()}
	for _, d := range r.Details {
		var f float64
		fmt.Sscanf(strings.TrimSpace(d.Remaining), "%f", &f)
		b.Available += f
		if d.ExpireAt > 0 && (b.ResetAt.IsZero() || time.UnixMilli(d.ExpireAt).Before(b.ResetAt)) {
			b.ResetAt = time.UnixMilli(d.ExpireAt)
		}
	}
	return b, nil
}

// Models：GET {base}/models。
func (c *client) Models(ctx context.Context, acc *core.Account) ([]core.ModelInfo, error) {
	st, raw, err := c.do(ctx, http.MethodGet, baseOf(acc)+"/models", tokenOf(acc), nil)
	if err != nil {
		return nil, err
	}
	if st != 200 {
		return nil, fmt.Errorf("minimax /models HTTP %d", st)
	}
	var r struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
		Providers []struct {
			Config struct {
				Models map[string]json.RawMessage `json:"models"`
			} `json:"config"`
		} `json:"providers"`
	}
	_ = json.Unmarshal(raw, &r)
	seen := map[string]bool{}
	var out []core.ModelInfo
	for _, m := range r.Models {
		if m.ID != "" && !seen[m.ID] {
			seen[m.ID] = true
			out = append(out, core.ModelInfo{ID: "minimax:" + m.ID, Name: m.ID})
		}
	}
	for _, p := range r.Providers {
		for id := range p.Config.Models {
			if !seen[id] {
				seen[id] = true
				out = append(out, core.ModelInfo{ID: "minimax:" + id, Name: id})
			}
		}
	}
	return out, nil
}

// Relay：POST {base}/llm/v1/messages（Anthropic 格式）。
func (c *client) Relay(ctx context.Context, acc *core.Account, req core.ChatRequest) (core.ChatResponse, error) {
	model := strings.TrimPrefix(req.Model, "minimax:")
	msgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		msgs = append(msgs, map[string]any{"role": m.Role, "content": m.Content})
	}
	payload, _ := json.Marshal(map[string]any{"model": model, "messages": msgs, "max_tokens": 4096, "stream": false})
	hreq, _ := http.NewRequestWithContext(ctx, http.MethodPost, baseOf(acc)+"/llm/v1/messages", bytes.NewReader(payload))
	hreq.Header.Set("Content-Type", "application/json")
	hreq.Header.Set("Authorization", "Bearer "+tokenOf(acc))
	hreq.Header.Set("anthropic-version", anthropicVer)
	resp, err := c.http.Do(hreq)
	if err != nil {
		return core.ChatResponse{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if resp.StatusCode != 200 {
		return core.ChatResponse{}, fmt.Errorf("minimax relay HTTP %d: %s", resp.StatusCode, truncate(string(body), 160))
	}
	var ar struct {
		ID      string                        `json:"id"`
		Model   string                        `json:"model"`
		Content []struct{ Type, Text string } `json:"content"`
		Usage   struct {
			InputTokens  int `json:"input_tokens"`
			OutputTokens int `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(body, &ar); err != nil {
		return core.ChatResponse{}, err
	}
	var text strings.Builder
	for _, b := range ar.Content {
		if b.Type == "text" {
			text.WriteString(b.Text)
		}
	}
	return core.ChatResponse{ID: ar.ID, Model: ar.Model, Content: text.String(),
		Usage: core.Usage{PromptTokens: ar.Usage.InputTokens, CompletionTokens: ar.Usage.OutputTokens}}, nil
}

package workbuddy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"ah5/internal/core"
)

// Checkin：billing 域 checkin-activity-status 预检，未签才 daily-checkin。
func (c *client) Checkin(ctx context.Context, acc *core.Account) (core.CheckinResult, error) {
	base := billingEndpoint(acc)
	r, err := c.callAbs(ctx, acc, http.MethodPost, base+billingPrefix+"/checkin-activity-status", []byte("{}"))
	if err != nil {
		return core.CheckinResult{}, err
	}
	if r.Code != 0 {
		return core.CheckinResult{Status: core.CheckinFailed, Message: r.Msg, At: time.Now()}, nil
	}
	var st struct {
		TodayCheckedIn bool `json:"today_checked_in"`
	}
	_ = json.Unmarshal(r.Data, &st)
	if st.TodayCheckedIn {
		return core.CheckinResult{Status: core.CheckinAlready, Message: "今日已签到", At: time.Now()}, nil
	}
	cr, err := c.callAbs(ctx, acc, http.MethodPost, base+billingPrefix+"/daily-checkin", []byte("{}"))
	if err != nil {
		return core.CheckinResult{}, err
	}
	if cr.Code == 0 {
		var cl struct {
			Credit int `json:"credit"`
		}
		_ = json.Unmarshal(cr.Data, &cl)
		return core.CheckinResult{Status: core.CheckinOK, Message: fmt.Sprintf("签到成功 +%d 积分", cl.Credit), At: time.Now()}, nil
	}
	return core.CheckinResult{Status: core.CheckinFailed, Message: cr.Msg, At: time.Now()}, nil
}

// Balance：billing get-user-resource，按包 min(CapacityRemainPrecise, CycleCapacityRemainPrecise) 求和。
func (c *client) Balance(ctx context.Context, acc *core.Account) (core.Balance, error) {
	base := billingEndpoint(acc)
	r, err := c.callAbs(ctx, acc, http.MethodPost, base+billingPrefix+"/get-user-resource", []byte("{}"))
	if err != nil {
		return core.Balance{}, err
	}
	if r.Code != 0 {
		return core.Balance{}, fmt.Errorf("workbuddy get-user-resource code=%d %s", r.Code, r.Msg)
	}
	type acct struct {
		CapacityRemainPrecise      float64 `json:"CapacityRemainPrecise"`
		CycleCapacityRemainPrecise float64 `json:"CycleCapacityRemainPrecise"`
		CycleCapacitySizePrecise   float64 `json:"CycleCapacitySizePrecise"`
		CapacityUsedPrecise        float64 `json:"CapacityUsedPrecise"`
	}
	var wrap struct {
		Response struct {
			Data struct {
				Accounts []acct `json:"Accounts"`
			} `json:"Data"`
		} `json:"Response"`
		Accounts []acct `json:"Accounts"`
	}
	_ = json.Unmarshal(r.Data, &wrap)
	accs := wrap.Response.Data.Accounts
	if len(accs) == 0 {
		accs = wrap.Accounts
	}
	var remain, used float64
	for _, a := range accs {
		usable := a.CapacityRemainPrecise
		if a.CycleCapacitySizePrecise > 0 && a.CycleCapacityRemainPrecise < usable {
			usable = a.CycleCapacityRemainPrecise
		}
		remain += usable
		used += a.CapacityUsedPrecise
	}
	return core.Balance{Available: remain, Used: used, Unit: "credit", FetchedAt: time.Now()}, nil
}

// Models：GET {ep}/v3/config → data.models[]。
func (c *client) Models(ctx context.Context, acc *core.Account) ([]core.ModelInfo, error) {
	h := c.authHeaders(acc)
	h.Set("User-Agent", "CodeBuddy/1.0")
	st, raw, err := c.doAbs(ctx, http.MethodGet, endpoint(acc)+"/v3/config", h, nil)
	if err != nil {
		return nil, err
	}
	if st != 200 {
		return nil, fmt.Errorf("workbuddy /v3/config HTTP %d", st)
	}
	var cfg struct {
		Data struct {
			Models []struct {
				ID          string `json:"id"`
				Name        string `json:"name"`
				Description string `json:"description"`
			} `json:"models"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &cfg)
	out := make([]core.ModelInfo, 0, len(cfg.Data.Models))
	for _, m := range cfg.Data.Models {
		if m.ID != "" {
			out = append(out, core.ModelInfo{ID: "workbuddy:" + m.ID, Name: m.Name, Description: m.Description})
		}
	}
	return out, nil
}

// Relay：POST {ep}/v2/chat/completions（OpenAI 兼容）。
func (c *client) Relay(ctx context.Context, acc *core.Account, req core.ChatRequest) (core.ChatResponse, error) {
	model := strings.TrimPrefix(req.Model, "workbuddy:")
	model = strings.TrimPrefix(model, "wb:")
	msgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		msgs = append(msgs, map[string]any{"role": m.Role, "content": m.Content})
	}
	payload, _ := json.Marshal(map[string]any{"model": model, "messages": msgs, "stream": false})
	h := c.authHeaders(acc)
	st, raw, err := c.doAbs(ctx, http.MethodPost, endpoint(acc)+"/v2/chat/completions", h, payload)
	if err != nil {
		return core.ChatResponse{}, err
	}
	if st != 200 {
		return core.ChatResponse{}, fmt.Errorf("workbuddy relay HTTP %d: %s", st, truncate(string(raw), 160))
	}
	var r struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return core.ChatResponse{}, err
	}
	var text string
	if len(r.Choices) > 0 {
		text = r.Choices[0].Message.Content
	}
	return core.ChatResponse{ID: r.ID, Model: r.Model, Content: text,
		Usage: core.Usage{PromptTokens: r.Usage.PromptTokens, CompletionTokens: r.Usage.CompletionTokens}}, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

var _ = bytes.NewReader

package trae

import (
	"bufio"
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

// Checkin：仅国内；国际 404 → NoTask。
// 先 POST {ug}/trae/api/v2/ug/checkin_credits/status，未签则 claim。
func (c *client) Checkin(ctx context.Context, acc *core.Account) (core.CheckinResult, error) {
	if acc.Region == "global" {
		return core.CheckinResult{Status: core.CheckinNoTask, Message: "Trae 国际版无签到接口", At: time.Now()}, nil
	}
	r := realm(acc)
	_, raw, err := c.doJSON(ctx, http.MethodPost, r.ug+"/trae/api/v2/ug/checkin_credits/status", c.ugHeaders(acc), []byte("{}"))
	if err != nil {
		return core.CheckinResult{}, err
	}
	var s struct {
		Code      int             `json:"code"`
		CheckedIn bool            `json:"checked_in"`
		Credits   json.RawMessage `json:"credits"`
		Message   string          `json:"message"`
	}
	_ = json.Unmarshal(raw, &s)
	if s.Code == 4014 || s.Code == 401 || s.Code == 403 {
		return core.CheckinResult{Status: core.CheckinFailed, Message: "凭证失效，需重登", At: time.Now()}, nil
	}
	if s.Code != 0 {
		return core.CheckinResult{Status: core.CheckinFailed, Message: s.Message, At: time.Now()}, nil
	}
	if s.CheckedIn {
		return core.CheckinResult{Status: core.CheckinAlready, Message: "今日已签到", At: time.Now()}, nil
	}
	_, raw, err = c.doJSON(ctx, http.MethodPost, r.ug+"/trae/api/v2/ug/checkin_credits/claim", c.ugHeaders(acc), []byte("{}"))
	if err != nil {
		return core.CheckinResult{}, err
	}
	var cr struct {
		Code    int     `json:"code"`
		Credits float64 `json:"credits"`
		Message string  `json:"message"`
	}
	_ = json.Unmarshal(raw, &cr)
	if cr.Code == 0 {
		return core.CheckinResult{Status: core.CheckinOK, Message: fmt.Sprintf("签到成功 +%.0f 积分", cr.Credits), At: time.Now()}, nil
	}
	return core.CheckinResult{Status: core.CheckinFailed, Message: cr.Message, At: time.Now()}, nil
}

// Balance：POST {pay}/trae/api/v2/pay/ide_user_ent_usage {require_usage:true}
func (c *client) Balance(ctx context.Context, acc *core.Account) (core.Balance, error) {
	r := realm(acc)
	_, raw, err := c.doJSON(ctx, http.MethodPost, r.pay+"/trae/api/v2/pay/ide_user_ent_usage", c.ugHeaders(acc), []byte(`{"require_usage":true}`))
	if err != nil {
		return core.Balance{}, err
	}
	var g map[string]any
	_ = json.Unmarshal(raw, &g)
	b := core.Balance{Unit: "credit", FetchedAt: time.Now()}
	extractCredits(g, &b)
	return b, nil
}

func extractCredits(v any, b *core.Balance) {
	switch x := v.(type) {
	case map[string]any:
		if lim, ok := num(x["credits_limit"]); ok {
			used, _ := num(x["usage"])
			if u2, ok2 := num(x["used"]); ok2 {
				used = u2
			}
			if lim > used {
				b.Available += lim - used
			}
			b.Used += used
		} else if rem, ok := num(x["remaining"]); ok {
			b.Available += rem
		}
		for _, vv := range x {
			extractCredits(vv, b)
		}
	case []any:
		for _, vv := range x {
			extractCredits(vv, b)
		}
	}
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(x), "%f", &f); err == nil {
			return f, true
		}
	}
	return 0, false
}

// Models：国内 POST {core}/api/ide/v1/model_list。
func (c *client) Models(ctx context.Context, acc *core.Account) ([]core.ModelInfo, error) {
	r := realm(acc)
	st, raw, err := c.doJSON(ctx, http.MethodPost, r.core+pathModels, c.ideHeaders(acc), []byte("{}"))
	if err != nil || st != 200 {
		return nil, fmt.Errorf("trae models HTTP %d %v", st, err)
	}
	var out struct {
		Data   []struct{ Name, ID string } `json:"data"`
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	_ = json.Unmarshal(raw, &out)
	var res []core.ModelInfo
	for _, m := range out.Data {
		id := m.Name
		if id == "" {
			id = m.ID
		}
		if id != "" {
			res = append(res, core.ModelInfo{ID: "trae:" + id, Name: id})
		}
	}
	for _, m := range out.Models {
		if m.Name != "" {
			res = append(res, core.ModelInfo{ID: "trae:" + m.Name, Name: m.Name})
		}
	}
	return res, nil
}

// Relay：{core}/api/ide/v1/llm_raw_chat，上游永远 SSE。
func (c *client) Relay(ctx context.Context, acc *core.Account, req core.ChatRequest) (core.ChatResponse, error) {
	r := realm(acc)
	model := strings.TrimPrefix(req.Model, "trae:")
	msgs := make([]map[string]any, 0, len(req.Messages))
	for _, m := range req.Messages {
		role := m.Role
		if role != "system" && role != "assistant" {
			role = "user"
		}
		msgs = append(msgs, map[string]any{"role": role, "content": []map[string]any{{"type": "text", "text": m.Content}}})
	}
	payload, _ := json.Marshal(map[string]any{"model_name": model, "messages": msgs, "stream": true})
	hreq, _ := http.NewRequestWithContext(ctx, http.MethodPost, r.core+pathChat, bytes.NewReader(payload))
	hreq.Header = c.ideHeaders(acc)
	hreq.Header.Set("Accept", "text/event-stream")
	resp, err := c.http.Do(hreq)
	if err != nil {
		return core.ChatResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return core.ChatResponse{}, fmt.Errorf("trae relay HTTP %d: %s", resp.StatusCode, truncate(string(raw), 160))
	}
	var text strings.Builder
	var respID, respModel string
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64*1024), 4<<20)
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
		if id, ok := ev["id"].(string); ok {
			respID = id
		}
		if m, ok := ev["model"].(string); ok {
			respModel = m
		}
		appendText(ev, &text)
	}
	if respModel == "" {
		respModel = model
	}
	return core.ChatResponse{ID: respID, Model: respModel, Content: text.String()}, nil
}

func appendText(ev map[string]any, sb *strings.Builder) {
	for _, k := range []string{"text", "content", "delta"} {
		if v, ok := ev[k]; ok {
			switch x := v.(type) {
			case string:
				sb.WriteString(x)
			case map[string]any:
				if s, ok := x["content"].(string); ok {
					sb.WriteString(s)
				}
				if s, ok := x["text"].(string); ok {
					sb.WriteString(s)
				}
			}
		}
	}
	if chs, ok := ev["choices"].([]any); ok && len(chs) > 0 {
		if c0, ok := chs[0].(map[string]any); ok {
			if d, ok := c0["delta"].(map[string]any); ok {
				if s, ok := d["content"].(string); ok {
					sb.WriteString(s)
				}
			}
		}
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

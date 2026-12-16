// deveco.go: 把 DevEco Code 渠道接到 /v1/chat/completions 与 /v1/models。
//
// 路由协议与其他渠道一致：模型名带 "deveco:" 前缀 → 走 internal/deveco 的号池账号。
// 选号：号池里第一个可用账号（有 jwt_token）；失败换下一个（最多 3 个）。
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/deveco"
)

// devecoModels 返回 DevEco 侧模型名单（纯动态；无账号/不可用 → 空）。
func (h *Handler) devecoModels() []map[string]any {
	f, err := deveco.LoadPool()
	if err != nil || len(f.Accounts) == 0 {
		return nil
	}
	cl := deveco.New()
	for _, a := range f.Accounts {
		if a == nil || a.JWTToken == "" {
			continue
		}
		models, err := cl.Models(h.baseCtx(), a)
		if err != nil || len(models) == 0 {
			continue
		}
		out := make([]map[string]any, 0, len(models))
		for _, m := range models {
			entry := map[string]any{
				"id":       deveco.ModelPrefix + m.ID,
				"object":   "model",
				"created":  1753600000,
				"owned_by": "deveco",
			}
			if m.ContextWindow > 0 {
				entry["context_length"] = m.ContextWindow
			}
			if m.MaxOutput > 0 {
				entry["max_output_tokens"] = m.MaxOutput
			}
			out = append(out, entry)
		}
		return out
	}
	return nil
}

// devecoChat 处理 deveco: 前缀的对话请求。
func (h *Handler) devecoChat(w http.ResponseWriter, r *http.Request, body []byte, bareModel string, st *chatStat) {
	f, err := deveco.LoadPool()
	if err != nil || len(f.Accounts) == 0 {
		writeOpenAIError(w, http.StatusServiceUnavailable, "deveco_disabled", "DevEco 号池为空（请先在面板登录华为账号）")
		return
	}
	var req struct {
		Model    string           `json:"model"`
		Messages []map[string]any `json:"messages"`
		Stream   bool             `json:"stream"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "解析请求体失败: "+err.Error())
		return
	}
	cl := deveco.New()
	var lastErr error
	tried := 0
	for _, a := range f.Accounts {
		if a == nil || a.JWTToken == "" {
			continue
		}
		if tried >= 3 {
			break
		}
		tried++
		t0 := time.Now()
		id, text, err := cl.Chat(r.Context(), a, deveco.ChatOptions{Model: bareModel, Messages: req.Messages, Stream: true})
		if st != nil {
			st.ttfb = time.Since(t0)
		}
		if err != nil {
			lastErr = err
			continue
		}
		if st != nil {
			st.status = http.StatusOK
			st.outcome = "ok"
		}
		if req.Stream {
			h.devecoWriteStream(w, req.Model, id, text)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":      firstNonEmptyStr(id, "deveco-"+fmt.Sprint(time.Now().UnixNano())),
			"object":  "chat.completion",
			"created": time.Now().Unix(),
			"model":   deveco.ModelPrefix + bareModel,
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": text},
				"finish_reason": "stop",
			}},
		})
		return
	}
	if lastErr == nil {
		lastErr = errors.New("deveco: 没有可用账号")
	}
	writeOpenAIError(w, http.StatusBadGateway, "deveco_error", lastErr.Error())
}

// devecoWriteStream 把已经拼好的文本按 OpenAI SSE 格式吐出（上游强制流式，这里已读完）。
func (h *Handler) devecoWriteStream(w http.ResponseWriter, model, id, text string) {
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	created := time.Now().Unix()
	chunk := map[string]any{
		"id": firstNonEmptyStr(id, fmt.Sprintf("chatcmpl-deveco-%d", created)), "object": "chat.completion.chunk",
		"created": created, "model": deveco.ModelPrefix + strings.TrimPrefix(model, deveco.ModelPrefix),
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{"role": "assistant", "content": text}, "finish_reason": nil}},
	}
	buf, _ := json.Marshal(chunk)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", buf)
	if flusher != nil {
		flusher.Flush()
	}
	done := map[string]any{
		"id": chunk["id"], "object": "chat.completion.chunk", "created": created, "model": chunk["model"],
		"choices": []map[string]any{{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}},
	}
	buf, _ = json.Marshal(done)
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", buf)
	if flusher != nil {
		flusher.Flush()
	}
}

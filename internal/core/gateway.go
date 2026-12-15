package core

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Gateway：/v1/* 反代（OpenAI 兼容）+ /v1/models。
// 路由规则：model 以 "<agent>:" 开头 → 路由到对应 agent 的 Relay。
type Gateway struct {
	reg   *Registry
	store *Store
	http  *http.Client
}

func NewGateway(reg *Registry, store *Store) *Gateway {
	return &Gateway{reg: reg, store: store, http: NewHTTPClient(120 * 1e9)}
}

func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/models", g.models)
	mux.HandleFunc("/v1/chat/completions", g.chatCompletions)
	mux.HandleFunc("/v1/", g.notFound)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	return mux
}

func (g *Gateway) notFound(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 404, map[string]any{"error": "not found: " + r.URL.Path})
}

func (g *Gateway) models(w http.ResponseWriter, r *http.Request) {
	out := []ModelInfo{}
	for _, a := range g.reg.All() {
		ml, ok := a.ModelLister()
		if !ok { continue }
		acc := g.store.Pick(a.ID, "")
		if acc == nil { continue }
		ms, err := ml.Models(r.Context(), acc)
		if err != nil { continue }
		out = append(out, ms...)
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": out})
}

func (g *Gateway) chatCompletions(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<20))
	var req ChatRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, 400, map[string]any{"error": "invalid json"})
		return
	}
	a, model, err := g.reg.FindByPrefix(req.Model)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	rl, ok := a.Relayer()
	if !ok {
		writeJSON(w, 400, map[string]any{"error": a.ID + " 不支持反代"})
		return
	}
	acc := g.store.Pick(a.ID, "")
	if acc == nil {
		writeJSON(w, 400, map[string]any{"error": a.ID + " 没有可用账号"})
		return
	}
	req.Model = model
	resp, err := rl.Relay(r.Context(), acc, req)
	if err != nil {
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	// OpenAI 兼容响应
	writeJSON(w, 200, map[string]any{
		"id": resp.ID, "object": "chat.completion", "model": req.Model,
		"choices": []map[string]any{{
			"index": 0, "message": map[string]any{"role": "assistant", "content": resp.Content},
			"finish_reason": "stop",
		}},
		"usage": map[string]any{
			"prompt_tokens": resp.Usage.PromptTokens, "completion_tokens": resp.Usage.CompletionTokens,
			"total_tokens": resp.Usage.PromptTokens + resp.Usage.CompletionTokens,
		},
	})
}

func trimPrefix(s, p string) string { return strings.TrimPrefix(s, p) }

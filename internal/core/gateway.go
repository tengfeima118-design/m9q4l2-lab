package core

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// Gateway：/v1/* 反代（OpenAI 兼容）+ /v1/models。
// 路由：model 以 "<agent>:" 开头 → 对应 agent 的 Relayer。
// 叠层：Pool 选号（轮换/冷却）→ 失败分类 → 换号重试（最多 3 个号）。
type Gateway struct {
	reg   *Registry
	store *Store
	pool  *Pool
	http  *http.Client
}

func NewGateway(reg *Registry, store *Store, pool *Pool) *Gateway {
	return &Gateway{reg: reg, store: store, pool: pool, http: NewHTTPClient(120 * time.Second)}
}

const maxRelayAttempts = 3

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
		if !ok {
			continue
		}
		acc := g.pick(a.ID, "")
		if acc == nil {
			continue
		}
		ctx, cancel := timeoutCtx(r.Context(), 20*time.Second)
		ms, err := ml.Models(ctx, acc)
		cancel()
		if err != nil {
			g.pool.MarkFailure(a.ID, acc.UID, classifyErr(err), err.Error())
			continue
		}
		for i := range ms {
			if !strings.Contains(ms[i].ID, ":") {
				ms[i].ID = a.ModelPrefix + ms[i].ID
			}
		}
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
	req.Model = model

	var lastErr error
	tried := map[string]bool{}
	for attempt := 0; attempt < maxRelayAttempts; attempt++ {
		acc := g.pickExcept(a.ID, "", tried)
		if acc == nil {
			break
		}
		tried[acc.UID] = true
		resp, err := rl.Relay(r.Context(), acc, req)
		if err != nil {
			lastErr = err
			g.pool.MarkFailure(a.ID, acc.UID, classifyErr(err), err.Error())
			continue
		}
		g.pool.MarkSuccess(a.ID, acc.UID)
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
		return
	}
	if lastErr == nil {
		lastErr = errors.New(a.ID + " 没有可用账号（全部冷却或未登录）")
	}
	writeJSON(w, 502, map[string]any{"error": lastErr.Error()})
}

// pick：优先可用号，无可用则返回任意启用号（池空时给一次机会）。
func (g *Gateway) pick(agentID, region string) *Account {
	if a := g.pool.Pick(agentID, region); a != nil {
		return a
	}
	for _, x := range g.store.ByAgent(agentID) {
		if x.Enabled && x.UID != "" {
			return x
		}
	}
	return nil
}

func (g *Gateway) pickExcept(agentID, region string, tried map[string]bool) *Account {
	g.pool.mu.Lock()
	defer g.pool.mu.Unlock()
	accs := g.pool.usableLocked(agentID, region)
	for _, a := range accs {
		if !tried[a.UID] {
			return a
		}
	}
	return nil
}

// classifyErr 从错误文本粗分 401/403→auth，429→rate，其余 other。
func classifyErr(err error) string {
	if err == nil {
		return "other"
	}
	s := err.Error()
	switch {
	case strings.Contains(s, "401") || strings.Contains(s, "403") || strings.Contains(s, "失效") || strings.Contains(s, "invalid token"):
		return "auth"
	case strings.Contains(s, "429") || strings.Contains(s, "rate limit") || strings.Contains(s, "限流"):
		return "rate"
	}
	return "other"
}

func trimPrefix(s, p string) string { return strings.TrimPrefix(s, p) }

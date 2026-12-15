package core

import (
	"encoding/json"
	"net/http"
	"time"
)

// MCP：最小诊断服务（streamable-http, JSON-RPC）。
// 工具：status / accounts / login_diag / diag。
type MCP struct {
	http    http.Handler
	reg     *Registry
	store   *Store
	lm      *LoginManager
	sched   *Scheduler
	pool    *Pool
	started time.Time
}

func NewMCP(reg *Registry, store *Store, lm *LoginManager, sch *Scheduler, pool *Pool) *MCP {
	m := &MCP{reg: reg, store: store, lm: lm, sched: sch, pool: pool, started: time.Now()}
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", m.handle)
	m.http = mux
	return m
}

func (m *MCP) Handler() http.Handler { return m.http }

func (m *MCP) handle(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{"service": "agenthub-mcp", "transport": "streamable-http"})
		return
	}
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      any             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "parse error"}})
		return
	}
	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	switch req.Method {
	case "initialize":
		resp["result"] = map[string]any{
			"protocolVersion": "2024-11-05",
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "agenthub", "version": "4.0"},
		}
	case "tools/list":
		resp["result"] = map[string]any{"tools": []map[string]any{
			{"name": "status", "description": "网关与 agent 状态", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
			{"name": "accounts", "description": "账号概要", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
			{"name": "login_diag", "description": "登录会话与回调记录", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
			{"name": "balances", "description": "各账号余额缓存", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
			{"name": "pool", "description": "号池调度状态（冷却/失败计数）", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
		},
		}
	case "tools/call":
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(req.Params, &p)
		var text string
		switch p.Name {
		case "status":
			b, _ := json.Marshal(m.status())
			text = string(b)
		case "accounts":
			b, _ := json.Marshal(m.accounts())
			text = string(b)
		case "login_diag":
			b, _ := json.Marshal(m.lm.Diagnose())
			text = string(b)
		case "balances":
			b, _ := json.Marshal(m.sched.bal.All())
			text = string(b)
		case "pool":
			b, _ := json.Marshal(m.pool.State())
			text = string(b)
		default:
			text = "unknown tool"
		}
		resp["result"] = map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
	default:
		resp["error"] = map[string]any{"code": -32601, "message": "method not found"}
	}
	writeJSON(w, 200, resp)
}

func (m *MCP) status() map[string]any {
	as := []map[string]any{}
	for _, a := range m.reg.All() {
		as = append(as, map[string]any{"id": a.ID, "caps": a.CapNames(), "accounts": len(m.store.ByAgent(a.ID))})
	}
	return map[string]any{"ok": true, "uptime_s": int(time.Since(m.started).Seconds()), "agents": as}
}

func (m *MCP) accounts() []map[string]any {
	out := []map[string]any{}
	for _, a := range m.store.All() {
		out = append(out, map[string]any{
			"agent": a.Metadata["agent"], "uid": a.UID, "label": a.Label,
			"region": a.Region, "enabled": a.Enabled, "cred_keys": len(a.Creds),
		})
	}
	return out
}

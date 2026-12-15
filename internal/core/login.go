package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// LoginManager 管理进行中的登录会话（统一端口 17864）。
// 流程：POST /login/start → {session_id, auth_url}；前端打开 auth_url；
// 回调到 /login/callback?state=&code=；前端轮询 GET /login/poll?session_id=。
type LoginManager struct {
	reg   *Registry
	store *Store
	mu    sync.Mutex
	sess  map[string]*loginCtx

	cbLog []cbEntry
}

type loginCtx struct {
	AgentID   string
	Provider  Loginner
	Acc       *Account
	CreatedAt time.Time
	Done      bool
	Err       string
	PollCount int
}

type cbEntry struct {
	At     string            `json:"at"`
	Agent  string            `json:"agent"`
	Params map[string]string `json:"params"`
}

func NewLoginManager(reg *Registry, store *Store) *LoginManager {
	return &LoginManager{reg: reg, store: store, sess: map[string]*loginCtx{}}
}

func (m *LoginManager) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/login/start", m.handleStart)
	mux.HandleFunc("/login/poll", m.handlePoll)
	mux.HandleFunc("/login/callback", m.handleCallback)
	mux.HandleFunc("/callback", m.handleCallback) // DevEco 官方回调（根路径）
	return mux
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func requestPort(r *http.Request) string {
	h := r.Host
	if i := strings.LastIndex(h, ":"); i >= 0 {
		p := h[i+1:]
		if _, err := strconv.Atoi(p); err == nil {
			return p
		}
	}
	return "17864"
}

func (m *LoginManager) handleStart(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Agent  string `json:"agent"`
		Region string `json:"region"`
		UID    string `json:"uid"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.Agent == "" {
		writeJSON(w, 400, map[string]any{"error": "missing agent"})
		return
	}
	agent, ok := m.reg.Get(req.Agent)
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "unknown agent: " + req.Agent})
		return
	}
	login, ok := agent.Loginner()
	if !ok {
		writeJSON(w, 400, map[string]any{"error": req.Agent + " 不支持登录"})
		return
	}
	if req.Region == "" {
		req.Region = "cn"
	}
	acc := m.store.Find(req.Agent, req.UID)
	if acc == nil {
		acc = &Account{UID: req.UID, Region: req.Region, Enabled: true,
			Creds: map[string]string{}, Metadata: map[string]string{"agent": req.Agent}}
	}
	if acc.Metadata == nil {
		acc.Metadata = map[string]string{}
	}
	acc.Metadata["agent"] = req.Agent
	acc.Metadata["callback_port"] = requestPort(r)
	acc.Metadata["callback_url"] = "http://127.0.0.1:" + requestPort(r) + "/login/callback"

	sess, err := login.StartLogin(r.Context(), acc)
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	m.mu.Lock()
	m.sess[sess.SessionID] = &loginCtx{AgentID: req.Agent, Provider: login, Acc: acc, CreatedAt: time.Now()}
	m.mu.Unlock()
	writeJSON(w, 200, map[string]any{
		"session_id": sess.SessionID, "auth_url": sess.AuthURL, "auth_url2": sess.AuthURL2,
		"user_code": sess.UserCode, "need_login_first": sess.NeedLoginFirst, "message": sess.Message,
	})
}

func (m *LoginManager) handlePoll(w http.ResponseWriter, r *http.Request) {
	sid := r.URL.Query().Get("session_id")
	m.mu.Lock()
	lc, ok := m.sess[sid]
	m.mu.Unlock()
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "unknown session"})
		return
	}
	lc.PollCount++
	if lc.Done {
		writeJSON(w, 200, map[string]any{"done": true, "error": lc.Err, "uid": lc.Acc.UID})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	done, err := lc.Provider.PollLogin(ctx, sid, lc.Acc)
	if err != nil {
		lc.Err = err.Error()
	}
	if done {
		lc.Done = true
		lc.Acc.Metadata["agent"] = lc.AgentID
		m.store.AddAccount(lc.AgentID, lc.Acc)
		if e := m.store.Save(); e != nil {
			log.Printf("[login] save config failed: %v", e)
		}
	}
	writeJSON(w, 200, map[string]any{"done": done, "error": lc.Err, "uid": lc.Acc.UID})
}

// handleCallback 拿回调参数（query 或 POST form）写入 acc.Metadata，由 poll 时 provider 消化。
func (m *LoginManager) handleCallback(w http.ResponseWriter, r *http.Request) {
	params := map[string]string{}
	for k, vs := range r.URL.Query() {
		if len(vs) > 0 {
			params[k] = vs[0]
		}
	}
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		for k, vs := range r.PostForm {
			if len(vs) > 0 {
				params[k] = vs[0]
			}
		}
	}
	state := params["state"]
	if state == "" {
		state = params["login_trace_id"]
	}
	m.mu.Lock()
	lc := m.sess[state]
	if lc == nil && len(m.sess) == 1 {
		// DevEco 回调不带 state（只有 tempToken/siteId）
		for _, v := range m.sess {
			lc = v
		}
	}
	if lc != nil {
		if lc.Acc.Metadata == nil {
			lc.Acc.Metadata = map[string]string{}
		}
		for k, v := range params {
			lc.Acc.Metadata["cb_"+k] = v
		}
		if c := params["code"]; c != "" {
			lc.Acc.Metadata["oauth_code"] = c
		}
		if t := params["tempToken"]; t != "" {
			lc.Acc.Metadata["temp_token"] = t
		}
		if s := params["siteId"]; s != "" {
			lc.Acc.Metadata["site_id"] = s
		}
	}
	m.cbLog = append(m.cbLog, cbEntry{At: time.Now().Format(time.RFC3339), Agent: agentOf(lc), Params: params})
	if len(m.cbLog) > 50 {
		m.cbLog = m.cbLog[len(m.cbLog)-50:]
	}
	m.mu.Unlock()
	if lc == nil {
		writeJSON(w, 404, map[string]any{"error": "unknown session"})
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<html><head><meta charset=utf-8></head><body style=\"font-family:sans-serif;padding:24px\">登录回调已收到，可以关闭此页面，回到 AgentHub 等待结果。</body></html>"))
}

func agentOf(lc *loginCtx) string {
	if lc == nil {
		return "?"
	}
	return lc.AgentID
}

func (m *LoginManager) Diagnose() map[string]any {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess := []map[string]any{}
	for id, lc := range m.sess {
		sess = append(sess, map[string]any{
			"session_id": id, "agent": lc.AgentID, "uid": lc.Acc.UID,
			"done": lc.Done, "err": lc.Err, "polls": lc.PollCount,
			"age_s": int(time.Since(lc.CreatedAt).Seconds()),
		})
	}
	return map[string]any{"sessions": sess, "callbacks": m.cbLog}
}

// Cleanup 清理超时会话。
func (m *LoginManager) Cleanup(ctx context.Context, ttl time.Duration) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.mu.Lock()
			for id, lc := range m.sess {
				if time.Since(lc.CreatedAt) > ttl {
					delete(m.sess, id)
				}
			}
			m.mu.Unlock()
		}
	}
}

func (m *LoginManager) fmt() string { return fmt.Sprintf("%d sessions", len(m.sess)) }

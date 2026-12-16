// ide_deveco.go 面板「华为 DevEco Code（CodeGenie）」：号池 + 浏览器登录 + 额度/模型。
//
// 接口（按本面板既有 ide/* 约定）：
//   - GET  /panel/api/ide/deveco/accounts   号池账号
//   - POST /panel/api/ide/deveco/login/start  发起登录 → {state, auth_url, port}
//   - GET  /panel/api/ide/deveco/login/poll?state=  轮询 → {done, account?}
//   - POST /panel/api/ide/deveco/remove      移除 {"id":"..."}
//   - POST /panel/api/ide/deveco/usage       查额度 {"id":"..."}（缺省全部）
//   - POST /panel/api/ide/deveco/checkin     无签到（额度每日自动重置），返回 no_task
package panel

import (
	"encoding/json"
	"net/http"

	"github.com/linguo2625469/workbuddy2api-panel/internal/deveco"
)

func (p *Panel) devecoAccounts(w http.ResponseWriter, r *http.Request) {
	f, err := deveco.LoadPool()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "deveco_pool_read_failed: "+err.Error())
		return
	}
	type item struct {
		ID          string `json:"id"`
		Label       string `json:"label"`
		RealName    string `json:"real_name,omitempty"`
		SavedAt     string `json:"saved_at,omitempty"`
		HasAccess   bool   `json:"has_access"`
		AccessExpMs int64  `json:"access_exp_ms,omitempty"`
	}
	out := make([]item, 0, len(f.Accounts))
	for _, a := range f.Accounts {
		if a == nil {
			continue
		}
		out = append(out, item{ID: a.ID, Label: a.Label, RealName: a.RealName, SavedAt: a.SavedAt,
			HasAccess: a.AccessToken != "", AccessExpMs: a.AccessExpMs})
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "accounts": out, "pool_path": deveco.PoolPath()})
}

func (p *Panel) devecoLoginStart(w http.ResponseWriter, r *http.Request) {
	state, authURL, port, err := deveco.StartLogin()
	if err != nil {
		writeErr(w, http.StatusBadGateway, "deveco_login_start_failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "state": state, "auth_url": authURL, "port": port})
}

func (p *Panel) devecoLoginPoll(w http.ResponseWriter, r *http.Request) {
	state := r.URL.Query().Get("state")
	if state == "" {
		writeErr(w, http.StatusBadRequest, "missing state")
		return
	}
	res := deveco.PollLogin(state)
	if res.Err != "" && !res.Done {
		writeErr(w, http.StatusNotFound, res.Err)
		return
	}
	if !res.Done {
		writeJSON(w, http.StatusOK, map[string]any{"done": false})
		return
	}
	if res.Err != "" {
		writeJSON(w, http.StatusOK, map[string]any{"done": false, "error": res.Err, "fatal": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"done": true, "id": res.Account.ID, "label": res.Account.Label, "added": res.Added,
		"msg": "已加入号池：" + res.Account.Label,
	})
}

func (p *Panel) devecoRemove(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	if req.ID == "" {
		writeErr(w, http.StatusBadRequest, "missing id")
		return
	}
	removed := false
	err := deveco.UpdatePool(func(f *deveco.PoolFile) error {
		out := f.Accounts[:0]
		for _, a := range f.Accounts {
			if a != nil && a.ID == req.ID {
				removed = true
				continue
			}
			out = append(out, a)
		}
		f.Accounts = out
		return nil
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "deveco_remove_failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}

func (p *Panel) devecoUsage(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	f, err := deveco.LoadPool()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "deveco_pool_read_failed: "+err.Error())
		return
	}
	cl := deveco.New()
	type row struct {
		ID    string        `json:"id"`
		Label string        `json:"label"`
		Usage *deveco.Usage `json:"usage,omitempty"`
		Error string        `json:"error,omitempty"`
	}
	rows := []row{}
	for _, a := range f.Accounts {
		if a == nil || (req.ID != "" && a.ID != req.ID) {
			continue
		}
		u, err := cl.QueryUsage(r.Context(), a)
		rr := row{ID: a.ID, Label: a.Label}
		if err != nil {
			rr.Error = err.Error()
		} else {
			rr.Usage = u
		}
		rows = append(rows, rr)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "usage": rows})
}

func (p *Panel) devecoCheckin(w http.ResponseWriter, r *http.Request) {
	// DevEco 无签到概念（额度每日 00:00 自动重置），接口保留以统一前端行为。
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "status": "no_task", "msg": "DevEco 无签到（额度每日自动重置）",
	})
}

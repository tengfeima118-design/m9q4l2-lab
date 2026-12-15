package core

import (
	"net/http"
	"time"
)

// Panel：统一单页面板（无 iframe）。数据接口：
//   GET /api/agents    → 每个 agent 的能力 + 账号数
//   GET /api/accounts  → 账号概要（不含凭证明文）
//   GET /api/status    → 健康
//   POST /api/login/start|poll|callback 已由 LoginManager
//   POST /api/checkin?agent=
//   GET  /api/balance?agent=&uid=
//   GET  /api/models?agent=
//   GET  /api/diag
//   POST /api/relay-test {model,messages} → 走 Gateway

type Panel struct {
	reg   *Registry
	store *Store
	gw    *Gateway
	lm    *LoginManager
	sched *Scheduler
}

func NewPanel(reg *Registry, store *Store, gw *Gateway, lm *LoginManager, sch *Scheduler) *Panel {
	return &Panel{reg: reg, store: store, gw: gw, lm: lm, sched: sch}
}

func (p *Panel) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", p.index)
	mux.HandleFunc("/api/agents", p.apiAgents)
	mux.HandleFunc("/api/accounts", p.apiAccounts)
	mux.HandleFunc("/api/status", p.apiStatus)
	mux.HandleFunc("/api/diag", p.apiDiag)
	mux.HandleFunc("/api/checkin", p.apiCheckin)
	mux.HandleFunc("/api/balance", p.apiBalance)
	mux.HandleFunc("/api/models", p.apiModels)
	return mux
}

func (p *Panel) index(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(panelHTML))
}

func (p *Panel) apiAgents(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	for _, a := range p.reg.All() {
		accs := p.store.ByAgent(a.ID)
		out = append(out, map[string]any{
			"id": a.ID, "name": a.Name, "model_prefix": a.ModelPrefix,
			"caps": a.CapNames(), "accounts": len(accs),
		})
	}
	writeJSON(w, 200, out)
}

func (p *Panel) apiAccounts(w http.ResponseWriter, r *http.Request) {
	out := []map[string]any{}
	for _, acc := range p.store.All() {
		out = append(out, map[string]any{
			"agent": acc.Metadata["agent"], "uid": acc.UID, "label": acc.Label,
			"region": acc.Region, "enabled": acc.Enabled,
			"has_token": acc.Creds["access_token"] != "" || acc.Creds["token"] != "",
			"cred_keys": len(acc.Creds),
		})
	}
	writeJSON(w, 200, out)
}

func (p *Panel) apiStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"ok": true, "time": time.Now().Format(time.RFC3339), "accounts": len(p.store.All())})
}

func (p *Panel) apiDiag(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"login": p.lm.Diagnose(), "accounts": len(p.store.All())})
}

func (p *Panel) apiCheckin(w http.ResponseWriter, r *http.Request) {
	aid := r.URL.Query().Get("agent")
	if aid == "" {
		writeJSON(w, 400, map[string]any{"error": "missing agent"})
		return
	}
	a, ok := p.reg.Get(aid)
	if !ok { writeJSON(w, 404, map[string]any{"error": "unknown agent"}); return }
	ck, ok := a.Checkiner()
	if !ok { writeJSON(w, 400, map[string]any{"error": aid + " 无签到"}); return }
	acc := p.store.Pick(aid, "")
	if acc == nil { writeJSON(w, 400, map[string]any{"error": "无可用账号"}); return }
	res, err := ck.Checkin(r.Context(), acc)
	if err != nil { writeJSON(w, 502, map[string]any{"error": err.Error()}); return }
	writeJSON(w, 200, res)
}

func (p *Panel) apiBalance(w http.ResponseWriter, r *http.Request) {
	aid := r.URL.Query().Get("agent")
	a, ok := p.reg.Get(aid)
	if !ok { writeJSON(w, 404, map[string]any{"error": "unknown agent"}); return }
	b, ok := a.Balancer()
	if !ok { writeJSON(w, 400, map[string]any{"error": aid + " 无余额查询"}); return }
	acc := p.store.Pick(aid, r.URL.Query().Get("region"))
	if acc == nil { writeJSON(w, 400, map[string]any{"error": "无可用账号"}); return }
	bal, err := b.Balance(r.Context(), acc)
	if err != nil { writeJSON(w, 502, map[string]any{"error": err.Error()}); return }
	writeJSON(w, 200, bal)
}

func (p *Panel) apiModels(w http.ResponseWriter, r *http.Request) {
	aid := r.URL.Query().Get("agent")
	a, ok := p.reg.Get(aid)
	if !ok { writeJSON(w, 404, map[string]any{"error": "unknown agent"}); return }
	ml, ok := a.ModelLister()
	if !ok { writeJSON(w, 400, map[string]any{"error": aid + " 无模型清单"}); return }
	acc := p.store.Pick(aid, "")
	if acc == nil { writeJSON(w, 400, map[string]any{"error": "无可用账号"}); return }
	ms, err := ml.Models(r.Context(), acc)
	if err != nil { writeJSON(w, 502, map[string]any{"error": err.Error()}); return }
	writeJSON(w, 200, map[string]any{"models": ms})
}

const panelHTML = `<!DOCTYPE html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>AgentHub</title>
<style>
body{font-family:system-ui,sans-serif;margin:0;background:#0f1115;color:#e6e6e6}
header{padding:12px 16px;background:#181b22;border-bottom:1px solid #2a2e39}h1{font-size:18px;margin:0}
.tabs{display:flex;gap:8px;padding:10px 16px;flex-wrap:wrap}
.tab{padding:8px 14px;border-radius:8px;background:#222733;cursor:pointer;border:1px solid #333a49}
.tab.on{background:#3b6fd4;border-color:#3b6fd4}
.card{margin:10px 16px;padding:12px;border:1px solid #2a2e39;border-radius:10px;background:#161a21}
table{border-collapse:collapse;width:100%}td,th{padding:6px 10px;border-bottom:1px solid #2a2e39;text-align:left}
.on{color:#4ade80}.off{color:#f87171}button{padding:6px 12px;border-radius:6px;background:#3b6fd4;border:0;color:#fff;cursor:pointer}
</style></head><body>
<header><h1>AgentHub — 统一网关</h1></header>
<div class="tabs" id="tabs"></div>
<div class="card" id="overview"><h3>总览</h3><div id="status">加载中…</div></div>
<div class="card" id="detail" style="display:none"></div>
<script>
let agents=[];
async function load(){
  agents=await (await fetch('/api/agents')).json();
  const tabs=document.getElementById('tabs');
  tabs.innerHTML='<div class="tab on" onclick="show(\'overview\')">总览</div>'+
    agents.map(a=>'<div class="tab" onclick="show(\''+a.id+'\')">'+a.name+'</div>').join('');
  const acc=await (await fetch('/api/accounts')).json();
  document.getElementById('status').innerHTML='<table><tr><th>Agent</th><th>能力</th><th>账号</th><th>模型前缀</th></tr>'+
    agents.map(a=>'<tr><td>'+a.name+'</td><td>'+a.caps.join('/')+'</td><td>'+(a.accounts||0)+'</td><td>'+a.model_prefix+'</td></tr>').join('')+'</table>';
}
function show(id){
  document.querySelectorAll('.tab').forEach(t=>t.classList.remove('on'));
  event.target.classList.add('on');
  document.getElementById('overview').style.display='none';
  const d=document.getElementById('detail');
  if(id==='overview'){document.getElementById('overview').style.display='block';return}
  const a=agents.find(x=>x.id===id);
  d.style.display='block';
  d.innerHTML='<h3>'+a.name+'</h3><div id="ops"></div>';
  let html='<button onclick="doLogin(\''+id+'\')">开始登录</button> ';
  if(a.caps.includes('checkin')) html+='<button onclick="call(\'/api/checkin?agent='+id+'\')">签到</button> ';
  if(a.caps.includes('balance')) html+='<button onclick="call(\'/api/balance?agent='+id+'\')">余额</button> ';
  if(a.caps.includes('models')) html+='<button onclick="call(\'/api/models?agent='+id+'\')">模型</button> ';
  document.getElementById('ops').innerHTML=html+'<pre id="out"></pre>';
}
async function call(u){
  const r=await fetch(u); document.getElementById('out').textContent=await r.text();
}
async function doLogin(id){
  const r=await fetch('/login/start',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({agent:id,region:'cn'})});
  const j=await r.json();
  document.getElementById('out').textContent=JSON.stringify(j,null,1);
  if(j.auth_url) window.open(j.auth_url,'_blank');
  if(j.auth_url2) window.open(j.auth_url2,'_blank');
  const sid=j.session_id;
  if(sid){
    const t=setInterval(async()=>{
      const p=await (await fetch('/login/poll?session_id='+encodeURIComponent(sid))).json();
      if(p.done){clearInterval(t); document.getElementById('out').textContent='登录结果: '+JSON.stringify(p);}
    },3000);
  }
}
load();setInterval(load,15000);
</script></body></html>`

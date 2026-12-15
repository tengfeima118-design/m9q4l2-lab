package core

import (
	"context"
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
	pool  *Pool
}

func NewPanel(reg *Registry, store *Store, gw *Gateway, lm *LoginManager, sch *Scheduler, pool *Pool) *Panel {
	return &Panel{reg: reg, store: store, gw: gw, lm: lm, sched: sch, pool: pool}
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
	mux.HandleFunc("/api/pool", p.apiPool)
	mux.HandleFunc("/api/balances", p.apiBalances)
	mux.HandleFunc("/api/checkin_now", p.apiCheckinNow)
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

func (p *Panel) apiPool(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"accounts": p.pool.State()})
}

// apiCheckinNow 立即跑一轮巡检（同步返回，供面板/排查用）。
// apiBalances 返回缓存的余额（定时刷新 / 登录后刷新）。无缓存时当场查。
func (p *Panel) apiBalances(w http.ResponseWriter, r *http.Request) {
	if q := r.URL.Query().Get("refresh"); q == "1" {
		ctx, cancel := timeoutCtx(r.Context(), 30*time.Second)
		p.sched.RefreshBalances(ctx)
		cancel()
	}
	writeJSON(w, 200, map[string]any{"balances": p.sched.bal.All()})
}

func (p *Panel) apiCheckinNow(w http.ResponseWriter, r *http.Request) {
	go p.sched.RunOnce(context.Background())
	writeJSON(w, 200, map[string]any{"ok": true, "started": true})
}

func (p *Panel) apiStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"ok": true, "time": time.Now().Format(time.RFC3339), "accounts": len(p.store.All()), "pool": p.pool.State()})
}

func (p *Panel) apiDiag(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"login": p.lm.Diagnose(), "accounts": len(p.store.All())})
}

// accountOf：?uid= 精确指定账号；否则按 ?region= 从号池选。
func (p *Panel) accountOf(agentID string, r *http.Request) *Account {
	if uid := r.URL.Query().Get("uid"); uid != "" {
		for _, a := range p.store.ByAgent(agentID) {
			if a.UID == uid {
				return a
			}
		}
		return nil
	}
	if acc := p.pool.Pick(agentID, r.URL.Query().Get("region")); acc != nil {
		return acc
	}
	return p.store.Pick(agentID, r.URL.Query().Get("region"))
}

func (p *Panel) apiCheckin(w http.ResponseWriter, r *http.Request) {
	aid := r.URL.Query().Get("agent")
	if aid == "" {
		writeJSON(w, 400, map[string]any{"error": "missing agent"})
		return
	}
	a, ok := p.reg.Get(aid)
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "unknown agent"})
		return
	}
	ck, ok := a.Checkiner()
	if !ok {
		writeJSON(w, 400, map[string]any{"error": aid + " 无签到"})
		return
	}
	acc := p.accountOf(aid, r)
	if acc == nil {
		writeJSON(w, 400, map[string]any{"error": "无可用账号"})
		return
	}
	res, err := ck.Checkin(r.Context(), acc)
	if err != nil {
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, res)
}

func (p *Panel) apiBalance(w http.ResponseWriter, r *http.Request) {
	aid := r.URL.Query().Get("agent")
	a, ok := p.reg.Get(aid)
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "unknown agent"})
		return
	}
	b, ok := a.Balancer()
	if !ok {
		writeJSON(w, 400, map[string]any{"error": aid + " 无余额查询"})
		return
	}
	acc := p.accountOf(aid, r)
	if acc == nil {
		writeJSON(w, 400, map[string]any{"error": "无可用账号"})
		return
	}
	if r.URL.Query().Get("refresh") != "1" {
		if e, ok := p.sched.bal.Get(aid, acc.UID); ok && e.Err == "" && time.Since(e.FetchedAt) < 10*time.Minute {
			writeJSON(w, 200, e.Balance)
			return
		}
	}
	ctx, cancel := timeoutCtx(r.Context(), 30*time.Second)
	bal, err := b.Balance(ctx, acc)
	cancel()
	if err != nil {
		p.sched.bal.Set(aid, acc.UID, BalEntry{Agent: aid, UID: acc.UID, Err: err.Error(), FetchedAt: time.Now()})
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	p.sched.bal.Set(aid, acc.UID, BalEntry{Agent: aid, UID: acc.UID, Balance: bal, FetchedAt: time.Now()})
	writeJSON(w, 200, bal)
}

func (p *Panel) apiModels(w http.ResponseWriter, r *http.Request) {
	aid := r.URL.Query().Get("agent")
	a, ok := p.reg.Get(aid)
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "unknown agent"})
		return
	}
	ml, ok := a.ModelLister()
	if !ok {
		writeJSON(w, 400, map[string]any{"error": aid + " 无模型清单"})
		return
	}
	acc := p.store.Pick(aid, "")
	if acc == nil {
		writeJSON(w, 400, map[string]any{"error": "无可用账号"})
		return
	}
	ms, err := ml.Models(r.Context(), acc)
	if err != nil {
		writeJSON(w, 502, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"models": ms})
}

const panelHTML = `<!DOCTYPE html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>AgentHub</title>
<style>
body{font-family:system-ui,sans-serif;margin:0;background:#0f1115;color:#e6e6e6}
header{padding:12px 16px;background:#181b22;border-bottom:1px solid #2a2e39}h1{font-size:18px;margin:0}
.tabs{display:flex;gap:8px;padding:10px 16px;flex-wrap:wrap}
.tab{padding:8px 14px;border-radius:8px;background:#222733;cursor:pointer;border:1px solid #333a49;font-size:14px}
.tab.on{background:#3b6fd4;border-color:#3b6fd4}
.card{margin:10px 16px;padding:12px;border:1px solid #2a2e39;border-radius:10px;background:#161a21}
.small{font-size:12px;color:#9aa4b2}
table{border-collapse:collapse;width:100%;font-size:13px}td,th{padding:6px 8px;border-bottom:1px solid #2a2e39;text-align:left;vertical-align:top}
.ok{color:#4ade80}.bad{color:#f87171}.dim{color:#9aa4b2}
button{padding:6px 12px;border-radius:6px;background:#3b6fd4;border:0;color:#fff;cursor:pointer;margin:2px 2px}
button.g{background:#2e7d32}button.o{background:#b26a00}button.r{background:#8b2e2e}
pre{white-space:pre-wrap;word-break:break-all;background:#0c0e12;padding:10px;border-radius:8px;max-height:260px;overflow:auto;font-size:12px}
input,select{background:#0c0e12;color:#ddd;border:1px solid #333a49;border-radius:6px;padding:6px}
</style></head><body>
<header><h1>AgentHub — 统一网关 <span class="small" id="ver"></span></h1></header>
<div class="tabs" id="tabs"></div>
<div class="card" id="overview"><h3>总览</h3><div id="status">加载中…</div></div>
<div class="card" id="detail" style="display:none"></div>
<div class="card"><h3>操作结果</h3><pre id="out">—</pre></div>
<script>
let agents=[];
function esc(s){return String(s==null?'':s).replace(/[&<>]/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;'}[c]));}
async function j(u,opt){const r=await fetch(u,opt);const t=await r.text();try{return JSON.parse(t)}catch(e){return {raw:t,status:r.status}}}
function showOut(x){document.getElementById('out').textContent=typeof x==='string'?x:JSON.stringify(x,null,1)}
async function load(){
  agents=await j('/api/agents');
  const st=await j('/api/status');
  document.getElementById('tabs').innerHTML='<div class="tab on" onclick="show('overview',this)">总览</div>'+
    agents.map(a=>'<div class="tab" onclick="show(''+a.id+'',this)">'+esc(a.name)+' <span class="dim">('+(a.accounts||0)+')</span></div>').join('');
  document.getElementById('status').innerHTML='<table><tr><th>Agent</th><th>能力</th><th>账号</th><th>模型前缀</th></tr>'+
    agents.map(a=>'<tr><td>'+esc(a.name)+'</td><td>'+a.caps.join('/')+'</td><td>'+(a.accounts||0)+'</td><td><code>'+esc(a.model_prefix)+'</code></td></tr>').join('')+
    '</table><p class="small">时间 '+esc(st.time||'')+'</p>';
}
async function show(id,el){
  if(el){document.querySelectorAll('.tab').forEach(t=>t.classList.remove('on'));el.classList.add('on');}
  document.getElementById('overview').style.display=id==='overview'?'block':'none';
  const d=document.getElementById('detail');
  if(id==='overview'){d.style.display='none';return}
  const a=agents.find(x=>x.id===id);
  if(!a){d.style.display='none';return}
  d.style.display='block';
  let html='<h3>'+esc(a.name)+'</h3><div class="small">模型前缀 '+esc(a.model_prefix)+' ｜ 能力 '+(a.caps.join('/')||'无')+'</div>';
  html+='<div style="margin:8px 0"><input id="rg" value="cn" size="5" title="region cn/global"> ';
  html+='<button onclick="doLogin(''+id+'')">登录</button>';
  if(a.caps.includes('checkin')) html+='<button class="g" onclick="call('/api/checkin?agent='+id+'')">签到(池首号)</button>';
  if(a.caps.includes('balance')) html+='<button onclick="call('/api/balance?agent='+id+'&refresh=1')">余额(池首号)</button>';
  html+='<button onclick="call('/api/models?agent='+id+'')">模型</button>';
  html+='<button class="o" onclick="call('/api/checkin_now')">立即巡检</button>';
  html+='<button onclick="call('/api/balances?refresh=1')">刷新全部余额</button>';
  html+=' <span class="small" id="loginmsg"></span></div>';
  html+='<div id="accbox">账号加载中…</div>';
  d.innerHTML=html;
  renderAcc(id);
}
async function renderAcc(id){
  const box=document.getElementById('accbox');
  if(!box) return;
  const all=await j('/api/pool');
  const bal=await j('/api/balances');
  const bmap={}; (bal.balances||[]).forEach(b=>bmap[b.agent+'/'+b.uid]=b);
  const rows=(all.accounts||[]).filter(x=>x.agent===id);
  if(!rows.length){box.innerHTML='<p class="dim">暂无账号</p>';return;}
  box.innerHTML='<table><tr><th>UID/昵称</th><th>区域</th><th>状态</th><th>余额</th><th>操作</th></tr>'+
    rows.map(x=>{
      const b=bmap[id+'/'+x.uid];
      let btxt='—';
      if(b){ btxt=b.error?('<span class="bad">'+esc(b.error)+'</span>'):('<span class="ok">'+esc(b.balance.available)+'</span> '+esc(b.balance.unit||'')); }
      const stt=x.cooling?('<span class="bad">冷却 '+x.cooldown_s+'s</span>'):(x.enabled?'<span class="ok">可用</span>':'<span class="dim">停用</span>');
      return '<tr><td>'+esc(x.label||x.uid)+'</td><td>'+esc(x.region)+'</td><td>'+stt+(x.fails?' <span class="dim">fails='+x.fails+'</span>':'')+'</td><td>'+btxt+'</td>'+
        '<td><button onclick="call('/api/checkin?agent='+id+'&uid='+encodeURIComponent(x.uid)+'')">签到</button>'+
        '<button onclick="call('/api/balance?agent='+id+'&uid='+encodeURIComponent(x.uid)+'&refresh=1')">余额</button></td></tr>';
    }).join('')+'</table>';
}
async function call(u){
  showOut('请求 '+u+' ...');
  const r=await j(u); showOut(r);
  const d=document.getElementById('detail');
  if(d && d.style.display!=='none'){const m=document.querySelector('.tab.on');if(m)renderAcc(m.textContent.split(' ')[0]);}
}
async function doLogin(id){
  const rg=document.getElementById('rg').value||'cn';
  const r=await j('/login/start',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({agent:id,region:rg})});
  showOut(r);
  const msg=document.getElementById('loginmsg');
  if(msg) msg.textContent=r.message||'';
  if(r.auth_url){ try{window.open(r.auth_url,'_blank')}catch(e){} }
  if(r.auth_url2){ try{window.open(r.auth_url2,'_blank')}catch(e){} }
  if(r.user_code && msg) msg.textContent += '  验证码: '+r.user_code;
  const sid=r.session_id;
  if(sid){
    const t=setInterval(async()=>{
      const p=await j('/login/poll?session_id='+encodeURIComponent(sid));
      if(p.done){clearInterval(t); showOut('登录结果: '+JSON.stringify(p)); load(); renderAcc(id);}
    },3000);
  }
}
load();setInterval(load,20000);
</script></body></html>
`

package core

import (
	"sync"
	"time"
)

// Pool：号池调度层（架构分层参考 wb2api-panel 的 pool 层，代码本文件独立重写）。
// 职责：轮换选号、失败冷却、连续失败熔断、按域（cn/global）过滤。
// 只依赖 Store（账号表）；provider 不感知这一层。
type Pool struct {
	store *Store

	mu       sync.Mutex
	cursor   map[string]int       // agentID → 下一个起始下标
	cooldown map[string]time.Time // agentID + "/" + uid → 冷却截止
	fails    map[string]int       // 连续失败计数
	lastErr  map[string]string
}

func NewPool(store *Store) *Pool {
	return &Pool{store: store, cursor: map[string]int{}, cooldown: map[string]time.Time{},
		fails: map[string]int{}, lastErr: map[string]string{}}
}

func poolKey(agentID, uid string) string { return agentID + "/" + uid }

// Pick 选一个可用账号：跳过禁用、区域不符、冷却中；可用账号按轮换游标选。
func (p *Pool) Pick(agentID, region string) *Account {
	p.mu.Lock()
	defer p.mu.Unlock()
	accs := p.usableLocked(agentID, region)
	if len(accs) == 0 {
		return nil
	}
	start := p.cursor[agentID] % len(accs)
	p.cursor[agentID] = (start + 1) % len(accs)
	return accs[start]
}

func (p *Pool) usableLocked(agentID, region string) []*Account {
	now := time.Now()
	out := []*Account{}
	for _, a := range p.store.ByAgent(agentID) {
		if a == nil || !a.Enabled || a.UID == "" {
			continue
		}
		if region != "" && a.Region != region {
			continue
		}
		if until, ok := p.cooldown[poolKey(agentID, a.UID)]; ok && until.After(now) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// MarkFailure 记录一次失败并施加冷却。kind: auth（凭证失效→长冷却）/ rate（限流）/ other。
func (p *Pool) MarkFailure(agentID, uid, kind, msg string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := poolKey(agentID, uid)
	p.fails[k]++
	p.lastErr[k] = msg
	cool := time.Minute
	switch kind {
	case "auth":
		cool = 30 * time.Minute
	case "rate":
		cool = 5 * time.Minute
	}
	if p.fails[k] >= 3 && cool < 10*time.Minute {
		cool = 10 * time.Minute
	}
	p.cooldown[k] = time.Now().Add(cool)
}

// MarkSuccess 清除该号的失败状态与冷却。
func (p *Pool) MarkSuccess(agentID, uid string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := poolKey(agentID, uid)
	delete(p.fails, k)
	delete(p.cooldown, k)
	delete(p.lastErr, k)
}

// PoolState 供面板 / MCP 读：每个号的冷却与失败计数。
type PoolState struct {
	Agent     string `json:"agent"`
	UID       string `json:"uid"`
	Label     string `json:"label"`
	Region    string `json:"region"`
	Enabled   bool   `json:"enabled"`
	Cooling   bool   `json:"cooling"`
	CooldownS int    `json:"cooldown_s"`
	Fails     int    `json:"fails"`
	LastErr   string `json:"last_err,omitempty"`
}

func (p *Pool) State() []PoolState {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	out := []PoolState{}
	for _, a := range p.store.All() {
		ag := a.Metadata["agent"]
		k := poolKey(ag, a.UID)
		st := PoolState{Agent: ag, UID: a.UID, Label: a.Label, Region: a.Region, Enabled: a.Enabled,
			Fails: p.fails[k], LastErr: p.lastErr[k]}
		if until, ok := p.cooldown[k]; ok && until.After(now) {
			st.Cooling = true
			st.CooldownS = int(time.Until(until).Seconds())
		}
		out = append(out, st)
	}
	return out
}

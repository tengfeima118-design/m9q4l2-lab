package core

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Scheduler：签到巡检。runstamp 文件记录“今天已签到”（按 agent+uid+日期）。
// 每天只跑一次；没有检查器的 agent 跳过（能力容器）。
type Scheduler struct {
	reg   *Registry
	store *Store
	dir   string
	bal   *BalanceCache
}

func NewScheduler(reg *Registry, store *Store, dir string) *Scheduler {
	_ = os.MkdirAll(dir, 0o755)
	return &Scheduler{reg: reg, store: store, dir: dir, bal: NewBalanceCache()}
}

func (s *Scheduler) stampPath(agentID, uid string) string {
	return filepath.Join(s.dir, agentID+"_"+uid+".stamp")
}

func (s *Scheduler) doneToday(agentID, uid string) bool {
	b, err := os.ReadFile(s.stampPath(agentID, uid))
	if err != nil {
		return false
	}
	return string(b) == time.Now().Format("2006-01-02")
}

func (s *Scheduler) mark(agentID, uid string) {
	_ = os.WriteFile(s.stampPath(agentID, uid), []byte(time.Now().Format("2006-01-02")), 0o600)
}

// RunOnce 巡更一遍。
func (s *Scheduler) RunOnce(ctx context.Context) {
	for _, a := range s.reg.All() {
		ck, ok := a.Checkiner()
		if !ok {
			continue
		}
		for _, acc := range s.store.ByAgent(a.ID) {
			if !acc.Enabled || acc.UID == "" || s.doneToday(a.ID, acc.UID) {
				continue
			}
			cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
			res, err := ck.Checkin(cctx, acc)
			cancel()
			if err != nil {
				log.Printf("[checkin] %s/%s 失败: %v", a.ID, acc.UID, err)
				continue
			}
			log.Printf("[checkin] %s/%s => %s %s", a.ID, acc.UID, res.Status, res.Message)
			if res.Status == CheckinOK || res.Status == CheckinAlready || res.Status == CheckinNoTask {
				s.mark(a.ID, acc.UID)
			}
		}
	}
}

func (s *Scheduler) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	s.RunOnce(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.RunOnce(ctx)
		}
	}
}

// ===== 余额刷新（缓存 + 定期）=====

type BalEntry struct {
	Agent     string    `json:"agent"`
	UID       string    `json:"uid"`
	Balance   Balance   `json:"balance"`
	Err       string    `json:"error,omitempty"`
	FetchedAt time.Time `json:"fetched_at"`
}

type BalanceCache struct {
	mu   sync.RWMutex
	data map[string]BalEntry
}

func NewBalanceCache() *BalanceCache { return &BalanceCache{data: map[string]BalEntry{}} }

func (c *BalanceCache) Get(agent, uid string) (BalEntry, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	e, ok := c.data[agent+"/"+uid]
	return e, ok
}

func (c *BalanceCache) Set(agent, uid string, e BalEntry) {
	c.mu.Lock()
	c.data[agent+"/"+uid] = e
	c.mu.Unlock()
}

func (c *BalanceCache) All() []BalEntry {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]BalEntry, 0, len(c.data))
	for _, e := range c.data {
		out = append(out, e)
	}
	return out
}

// RefreshBalances 刷新所有账号余额；失败的记录错误但不阻塞。
func (s *Scheduler) RefreshBalances(ctx context.Context) {
	for _, a := range s.reg.All() {
		bl, ok := a.Balancer()
		if !ok {
			continue
		}
		for _, acc := range s.store.ByAgent(a.ID) {
			if !acc.Enabled || acc.UID == "" {
				continue
			}
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			b, err := bl.Balance(cctx, acc)
			cancel()
			e := BalEntry{Agent: a.ID, UID: acc.UID, FetchedAt: time.Now()}
			if err != nil {
				e.Err = err.Error()
			} else {
				e.Balance = b
			}
			s.bal.Set(a.ID, acc.UID, e)
		}
	}
}

func (s *Scheduler) RunBalances(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	s.RefreshBalances(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.RefreshBalances(ctx)
		}
	}
}

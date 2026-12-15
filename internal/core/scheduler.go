package core

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"
)

// Scheduler：签到巡检。runstamp 文件记录“今天已签到”（按 agent+uid+日期）。
// 每天只跑一次；没有检查器的 agent 跳过（能力容器）。
type Scheduler struct {
	reg   *Registry
	store *Store
	dir   string
}

func NewScheduler(reg *Registry, store *Store, dir string) *Scheduler {
	_ = os.MkdirAll(dir, 0o755)
	return &Scheduler{reg: reg, store: store, dir: dir}
}

func (s *Scheduler) stampPath(agentID, uid string) string {
	return filepath.Join(s.dir, agentID+"_"+uid+".stamp")
}

func (s *Scheduler) doneToday(agentID, uid string) bool {
	b, err := os.ReadFile(s.stampPath(agentID, uid))
	if err != nil { return false }
	return string(b) == time.Now().Format("2006-01-02")
}

func (s *Scheduler) mark(agentID, uid string) {
	_ = os.WriteFile(s.stampPath(agentID, uid), []byte(time.Now().Format("2006-01-02")), 0o600)
}

// RunOnce 巡更一遍。
func (s *Scheduler) RunOnce(ctx context.Context) {
	for _, a := range s.reg.All() {
		ck, ok := a.Checkiner()
		if !ok { continue }
		for _, acc := range s.store.ByAgent(a.ID) {
			if !acc.Enabled || acc.UID == "" || s.doneToday(a.ID, acc.UID) { continue }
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
	if interval <= 0 { interval = 30 * time.Minute }
	t := time.NewTicker(interval)
	defer t.Stop()
	s.RunOnce(ctx)
	for {
		select {
		case <-ctx.Done(): return
		case <-t.C:
			s.RunOnce(ctx)
		}
	}
}

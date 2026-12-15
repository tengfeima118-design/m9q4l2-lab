package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

// Config 是持久化配置（账号列表）。
// 登录成功必须写盘（否则进程重启账号丢失）。
type Config struct {
	Accounts []*Account `json:"accounts"`
}

type Store struct {
	mu   sync.Mutex
	path string
	cfg  Config
}

func LoadStore(path string) (*Store, error) {
	s := &Store{path: path}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return s, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return s, err
	}
	_ = json.Unmarshal(b, &s.cfg)
	s.normalize()
	return s, nil
}

func (s *Store) normalize() {
	for _, a := range s.cfg.Accounts {
		if a.Creds == nil {
			a.Creds = map[string]string{}
		}
		if a.Metadata == nil {
			a.Metadata = map[string]string{}
		}
	}
}

func (s *Store) Save() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, _ := json.MarshalIndent(&s.cfg, "", "  ")
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// AddAccount 新增或替换（按 agentID+UID）。
func (s *Store) AddAccount(agentID string, a *Account) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.Creds == nil {
		a.Creds = map[string]string{}
	}
	if a.Metadata == nil {
		a.Metadata = map[string]string{}
	}
	for i, x := range s.cfg.Accounts {
		if x.UID == a.UID && x.Metadata["agent"] == agentID {
			s.cfg.Accounts[i] = a
			return
		}
	}
	s.cfg.Accounts = append(s.cfg.Accounts, a)
}

func (s *Store) Find(agentID, uid string) *Account {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.cfg.Accounts {
		if x.UID == uid && x.Metadata["agent"] == agentID {
			return x
		}
	}
	return nil
}

func (s *Store) ByAgent(agentID string) []*Account {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []*Account{}
	for _, x := range s.cfg.Accounts {
		if x.Metadata["agent"] == agentID {
			out = append(out, x)
		}
	}
	return out
}

func (s *Store) All() []*Account {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Account, len(s.cfg.Accounts))
	copy(out, s.cfg.Accounts)
	return out
}

// Pick 选一个可用账号（region 可选；空则第一个可用）。
func (s *Store) Pick(agentID, region string) *Account {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.cfg.Accounts {
		if x.Metadata["agent"] != agentID || !x.Enabled {
			continue
		}
		if region != "" && x.Region != region {
			continue
		}
		return x
	}
	return nil
}

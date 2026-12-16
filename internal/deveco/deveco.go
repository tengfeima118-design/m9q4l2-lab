// Package deveco: 华为 DevEco Code（CodeGenie）渠道模块。
//
// 按本基座既有渠道的接口约定接入（与 internal/codearts、internal/minimax 同构）：
// 自己管号池（data/ide_accounts/deveco_accounts.json）、自己管登录（授权页 + 本地回调）、
// 自己管额度/模型/推理，对外只暴露 Go 方法，由 panel / server / scheduler 挂接。
//
// 协议事实（2026-12-13 实测/源码核实）：
//   - 登录：https://cn.devecostudio.huawei.com/console/DevEcoIDE/apply?port=<port>&appid=1008&code=<state>
//     完成后回调 http://localhost:<port>/callback?tempToken=&siteId=1&code=
//     siteId 必须为 1（仅中国大陆账号），需已实名。
//   - 换 JWT：GET /authrouter/auth/api/temptoken/check?tempToken=&site=CN&version=1.0.0&appid=1008 → 纯 JWT
//   - 换 accessToken：GET /authrouter/auth/api/jwToken/check（头 jwtToken + refresh:false|true）
//     → { status, userInfo:{ accessToken, refreshToken, realName } }；30 分钟有效。
//   - 模型清单：GET /codeGenie/modelConfig?localVersion=0&pluginVersion=CLI.<ver>
//   - 额度：POST /sse/codeGenie/queryUsageQuota {} → data.userHourly.{enabled,usage,nextResetTime}
//     回退 POST /codeGenie/credit/query → availableCredit/totalUsedCredit/totalGrantedCredit
//   - 推理：POST /sse/codeGenie/maas/v2/chat/completions（上游强制 stream:true）
//     头 Authorization: Bearer、Chat-Id 32hex、Session-Id ≤32、x-deveco-client、x-deveco-agent、lang cn
//     结束必 POST /sse/codeGenie/exitSessionQueue?modelId=<model>（释放并发槽）
//   - 无签到（额度每日 00:00 自动重置）。
package deveco

import (
	"crypto/rand"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/appdir"
)

const (
	StudioBase    = "https://cn.devecostudio.huawei.com"
	AppID         = "1008"
	ClientVersion = "0.2.6"
	ModelPrefix   = "deveco:"
	authUA        = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	maasBase      = StudioBase + "/sse/codeGenie/maas/v2"
)

// Account 号池中的一个 DevEco 账号。
type Account struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	JWTToken     string `json:"jwt_token,omitempty"`
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	AccessExpMs  int64  `json:"access_exp_ms,omitempty"`
	RealName     string `json:"real_name,omitempty"`
	SavedAt      string `json:"saved_at,omitempty"`
}

// PoolFile 号池文件。
type PoolFile struct {
	Accounts []*Account `json:"accounts"`
}

// PoolPath 号池路径（DEVECO_POOL_FILE 可覆盖；默认 data/ide_accounts/deveco_accounts.json，
// 与 codearts 同目录约定）。
func PoolPath() string {
	if v := strings.TrimSpace(os.Getenv("DEVECO_POOL_FILE")); v != "" {
		return v
	}
	return appdir.Resolve(filepath.Join("data", "ide_accounts", "deveco_accounts.json"))
}

var poolMu sync.Mutex

func LoadPool() (*PoolFile, error) {
	raw, err := os.ReadFile(PoolPath())
	if err != nil {
		if os.IsNotExist(err) {
			return &PoolFile{}, nil
		}
		return nil, err
	}
	var f PoolFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("deveco 号池文件损坏: %w", err)
	}
	return &f, nil
}

func SavePool(f *PoolFile) error {
	poolMu.Lock()
	defer poolMu.Unlock()
	return savePoolLocked(f)
}

func savePoolLocked(f *PoolFile) error {
	if f == nil {
		return nil
	}
	p := PoolPath()
	if dir := filepath.Dir(p); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}
	buf, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, buf, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// UpdatePool 读-改-写（持锁，避免并发覆盖）。
func UpdatePool(fn func(*PoolFile) error) error {
	poolMu.Lock()
	defer poolMu.Unlock()
	f, err := LoadPool()
	if err != nil {
		return err
	}
	if err := fn(f); err != nil {
		return err
	}
	return savePoolLocked(f)
}

// ===== 客户端 =====

// Client 无状态客户端（凭证由调用方按账号传入）。
type Client struct {
	HTTP *http.Client
}

func New() *Client { return &Client{HTTP: &http.Client{Timeout: 120 * time.Second}} }

func (c *Client) httpClient() *http.Client {
	if c != nil && c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func hexN(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Fingerprint 由 jwt 派生稳定短 id（同一账号同一 id）。
func Fingerprint(tok string) string {
	sum := sha1.Sum([]byte(tok))
	return "dv" + hex.EncodeToString(sum[:5])
}

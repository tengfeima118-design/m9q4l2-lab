package deveco

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 登录流程：授权页（华为账号，需中国大陆实名）→ 浏览器回调到本机 /callback
// （官方前端硬编码 http://localhost:<port>/callback?tempToken=&siteId=1&code=）→
// tempToken 换 JWT → 换 access/refresh → 写入号池。
//
// 回调端口：DEVECO_CALLBACK_PORT 可覆盖；默认 17389（避开 Trae 的 17388 与官方 CLI 的
// 10101/34567-34570）。监听 ":port" 双栈，覆盖 localhost 解析成 ::1 的情况。

const defaultCallbackPort = 17389

func CallbackPort() int {
	if v := strings.TrimSpace(os.Getenv("DEVECO_CALLBACK_PORT")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 && n < 65536 {
			return n
		}
	}
	return defaultCallbackPort
}

// LoginResult 一次登录会话的终态。
type LoginResult struct {
	Done    bool
	Err     string
	Account *Account
	Added   bool
}

type loginSession struct {
	State   string
	Created time.Time
	Done    bool
	Err     string
	Account *Account
	Added   bool
}

var (
	loginMu    sync.Mutex
	loginSess  *loginSession // 同一时刻只保留一次 DevEco 授权（回调端口固定）
	cbListener net.Listener
	cbServer   *http.Server
)

// StartLogin 发起一次 DevEco 授权，返回 state 与授权页 URL。
func StartLogin() (state, authURL string, port int, err error) {
	if err := ensureCallbackServer(); err != nil {
		return "", "", 0, err
	}
	state = hexN(16)
	loginMu.Lock()
	loginSess = &loginSession{State: state, Created: time.Now()}
	loginMu.Unlock()
	port = CallbackPort()
	authURL = fmt.Sprintf("%s/console/DevEcoIDE/apply?port=%d&appid=%s&code=%s", StudioBase, port, AppID, state)
	log.Printf("deveco: 发起登录 state=%s port=%d", state, port)
	return state, authURL, port, nil
}

// PollLogin 查询授权是否完成。
func PollLogin(state string) LoginResult {
	loginMu.Lock()
	defer loginMu.Unlock()
	if loginSess == nil || loginSess.State != state {
		return LoginResult{Err: "登录会话不存在或已过期（请重新发起登录）"}
	}
	if !loginSess.Done {
		if time.Since(loginSess.Created) > 15*time.Minute {
			loginSess = nil
			return LoginResult{Err: "登录会话已超时（15 分钟），请重新发起"}
		}
		return LoginResult{}
	}
	res := LoginResult{Done: true, Err: loginSess.Err, Account: loginSess.Account, Added: loginSess.Added}
	return res
}

func ensureCallbackServer() error {
	loginMu.Lock()
	defer loginMu.Unlock()
	if cbListener != nil {
		return nil
	}
	port := CallbackPort()
	ln, err := net.Listen("tcp", fmt.Sprintf(":%d", port))
	if err != nil {
		return fmt.Errorf("deveco 回调端口 %d 绑定失败: %v", port, err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", handleCallback)
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	cbListener = ln
	cbServer = srv
	go func() { _ = srv.Serve(ln) }()
	log.Printf("deveco: 登录回调服务器已启动 :%d/callback", port)
	return nil
}

func handleCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tempToken := q.Get("tempToken")
	siteID := q.Get("siteId")
	code := q.Get("code")
	if tempToken == "" {
		// 可能只是浏览器预探测
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte("ok"))
		return
	}
	log.Printf("deveco: 收到登录回调 siteId=%s code=%s tempToken=%s...", siteID, code, truncate(tempToken, 16))
	if siteID != "1" {
		finishLogin(code, nil, false, fmt.Sprintf("仅支持中国大陆华为账号（siteId=%q）", siteID))
		htmlPage(w, "登录失败", "仅支持中国大陆华为账号（需已实名）。")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cl := New()
	jwtToken, access, refresh, expAt, realName, err := cl.ExchangeTempToken(ctx, tempToken)
	if err != nil {
		finishLogin(code, nil, false, err.Error())
		htmlPage(w, "登录失败", err.Error())
		return
	}
	acc, added, err := addAccount(jwtToken, access, refresh, expAt, realName)
	if err != nil {
		finishLogin(code, nil, false, err.Error())
		htmlPage(w, "登录失败", err.Error())
		return
	}
	finishLogin(code, acc, added, "")
	htmlPage(w, "登录成功", "账号 "+acc.Label+" 已加入号池，可以关闭此页面回到管理面板。")
}

func finishLogin(state string, acc *Account, added bool, errMsg string) {
	loginMu.Lock()
	defer loginMu.Unlock()
	if loginSess == nil {
		return
	}
	if state != "" && loginSess.State != state {
		// 回调没带 state 或带了不同 state：以当前会话为准（同一时刻只有一次授权）
	}
	loginSess.Done = true
	loginSess.Account = acc
	loginSess.Added = added
	loginSess.Err = errMsg
}

func htmlPage(w http.ResponseWriter, title, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = fmt.Fprintf(w, "<!DOCTYPE html><html><head><meta charset=utf-8><meta name=viewport content=\"width=device-width,initial-scale=1\"><title>%s</title></head><body style=\"font-family:system-ui,sans-serif;padding:24px;background:#0f1115;color:#e6e6e6\"><h3>%s</h3><p>%s</p></body></html>", title, title, msg)
}

// addAccount 把登录得到的凭证写入号池（按 jwt 指纹去重）。
func addAccount(jwtToken, access, refresh string, expAt time.Time, realName string) (*Account, bool, error) {
	id := Fingerprint(jwtToken)
	label := strings.TrimSpace(realName)
	if label == "" {
		label = "DevEco 账号"
	}
	var acc *Account
	added := false
	err := UpdatePool(func(f *PoolFile) error {
		for _, a := range f.Accounts {
			if a != nil && a.ID == id {
				a.JWTToken = jwtToken
				a.AccessToken = access
				a.RefreshToken = refresh
				a.AccessExpMs = expAt.UnixMilli()
				a.RealName = realName
				a.Label = label
				a.SavedAt = time.Now().Format(time.RFC3339)
				acc = a
				return nil
			}
		}
		acc = &Account{
			ID: id, Label: label, JWTToken: jwtToken, AccessToken: access, RefreshToken: refresh,
			AccessExpMs: expAt.UnixMilli(), RealName: realName, SavedAt: time.Now().Format(time.RFC3339),
		}
		f.Accounts = append(f.Accounts, acc)
		added = true
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	return acc, added, nil
}

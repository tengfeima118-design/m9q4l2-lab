package minimax

// MiniMax 签到/余额请求签名 —— 逐字照搬 SigninHub/backend/signbot/minimax.py
// （Ayanguser/SigninHub ★122，2026-12-15 更新，逆向+抓包实测）。
// 关键：Python urlencode 保序、quote(safe="") 全编码，Go 若用 map 排序会导致签名不符，
// 因此这里用有序参数列表 + 自定义 pyQuote，确保与 Python 逐字节一致。
//
// 原项目常量（不可改）：
//   SIGNATURE_SALT = "I*7Cf%WZ#S&%1RlZJ&C2"
//   YY_SUFFIX      = "ooui"
//   DESKTOP_VERSION= "3.1.16"; APP_VERSION_CODE = "22201"
//   UA = "MiniMaxAgent Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) MiniMax/3.1.16 Chrome/148.0.7778.280 Safari/537.36"

import (
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ah5/internal/core"
)

const (
	signSalt       = "I*7Cf%WZ#S&%1RlZJ&C2"
	yySuffix       = "ooui"
	desktopVersion = "3.1.16"
	appVersionCode = "22201"
	minimaxUA      = "MiniMaxAgent Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) MiniMax/3.1.16 Chrome/148.0.7778.280 Safari/537.36"
)

func md5hex(s string) string {
	h := md5.Sum([]byte(s))
	return hex.EncodeToString(h[:])
}

// pyQuote 等价 Python urllib.parse.quote(s, safe="")：
// unreserved(A-Z a-z 0-9 _ . - ~) 保留，其余字节 %XX 大写（空格是 %20 不是 +）。
func pyQuote(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '-' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// dnsNS 是 Python uuid.NAMESPACE_DNS = 6ba7b810-9dad-11d1-80b4-00c04fd430c8
var dnsNS = [16]byte{0x6b, 0xa7, 0xb8, 0x10, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}

// uuid5 等价 Python uuid.uuid5(NAMESPACE_DNS, name)。
func uuid5(name string) string {
	h := sha1.New()
	h.Write(dnsNS[:])
	h.Write([]byte(name))
	b := h.Sum(nil)[:16]
	b[6] = (b[6] & 0x0f) | 0x50 // version 5
	b[8] = (b[8] & 0x3f) | 0x80 // variant
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// deviceID 等价 str(int(sha256("signhub-device:"+seed)[:15],16)).zfill(16)[:16]。
func deviceID(seed string) string {
	h := sha256.Sum256([]byte("signhub-device:" + seed))
	n := new(big.Int).SetBytes(h[:15])
	s := n.String()
	for len(s) < 16 {
		s = "0" + s
	}
	if len(s) > 16 {
		s = s[:16]
	}
	return s
}

// fingerprintSeed 等价 _fingerprint_seed：优先 userId/uid(非"0")，其次 token[:32]，兜底 "minimax"。
func fingerprintSeed(acc *core.Account, tok string) string {
	if v := strings.TrimSpace(acc.Metadata["userId"]); v != "" && v != "0" {
		return v
	}
	if v := strings.TrimSpace(acc.Metadata["uid"]); v != "" && v != "0" {
		return v
	}
	if tok != "" {
		if len(tok) > 32 {
			return tok[:32]
		}
		return tok
	}
	return "minimax"
}

// signedRequest 复刻 SigninHub._signed_request：构造带签名的 GET/POST。
// path 形如 "/minimax-cloud/api/v1/signin/status"（不含 query、不含 host）。
// body: GET 传 ""（x-signature 用空），POST 传 "{}"。
func (c *client) signedRequest(ctx context.Context, acc *core.Account, method, path, body string) (int, []byte, error) {
	now := time.Now().UnixMilli()
	second := now / 1000
	tok := tokenOf(acc)
	seed := fingerprintSeed(acc, tok)
	devUUID := uuid5("signhub-minimax:" + seed)
	devID := deviceID(seed)
	userID := strings.TrimSpace(acc.Metadata["userId"])
	if userID == "" {
		userID = "0"
	}

	// 顺序必须与 Python dict 插入顺序完全一致（urlencode 保序）
	params := [][2]string{
		{"device_platform", "web"},
		{"biz_id", "3"},
		{"app_id", "3001"},
		{"version_code", appVersionCode},
		{"unix", strconv.FormatInt(now, 10)},
		{"timezone_offset", "28800"},
		{"is_desktop", "1"},
		{"desktop_version", desktopVersion},
		{"sys_language", "zh"},
		{"lang", "zh"},
		{"uuid", devUUID},
		{"device_id", devID},
		{"os_name", "Windows"},
		{"browser_name", "Chrome"},
		{"device_memory", "16"},
		{"cpu_core_num", "20"},
		{"browser_language", "zh-CN"},
		{"browser_platform", "Win32"},
		{"user_id", userID},
		{"screen_width", "1920"},
		{"screen_height", "1080"},
		{"client", "desktop"},
	}
	parts := make([]string, 0, len(params))
	for _, p := range params {
		// Python urlencode 用 quote_plus（空格→+），这些值无空格，QueryEscape 等价
		parts = append(parts, url.QueryEscape(p[0])+"="+url.QueryEscape(p[1]))
	}
	query := strings.Join(parts, "&")
	full := path + "?" + query

	yyBody := body
	if yyBody == "" {
		yyBody = "{}"
	}
	yy := md5hex(pyQuote(full) + "_" + yyBody + md5hex(strconv.FormatInt(now, 10)) + yySuffix)
	sig := md5hex(strconv.FormatInt(second, 10) + signSalt + body)

	base := "https://agent.minimax.cn"
	if acc.Region == "global" {
		base = "https://agent.minimax.io"
	}

	var rdr io.Reader
	if method == http.MethodPost {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+full, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("User-Agent", minimaxUA)
	req.Header.Set("Origin", base)
	req.Header.Set("Referer", base+"/")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("yy", yy)
	req.Header.Set("x-timestamp", strconv.FormatInt(second, 10))
	req.Header.Set("x-signature", sig)
	// 两条认证通道按 token 形态二选一（SigninHub 注释）：mmoat_ 开头用 Bearer，否则用 token 头
	req.Header.Set("token", tok)
	if strings.HasPrefix(tok, "mmoat_") {
		req.Header.Set("Authorization", "Bearer "+tok)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 60000))
	return resp.StatusCode, raw, nil
}

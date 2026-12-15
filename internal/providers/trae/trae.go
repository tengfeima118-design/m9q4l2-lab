// Package trae：Trae 国内/国际双区（协议事实来自 trae2api 源码）。
//
// 国内 CN : core=trae-api-cn.mchost.guru, account/pay=api.trae.com.cn, ug=api.trae.cn
// 国际 INTL: core=core-normal.traeapi.us, account=grow-normal.trae.ai,
//            pay/ug=grow-normal.traeapi.us
package trae

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"ah4/internal/core"
)

const (
	appID      = "6eefa01c-1036-4c7e-9ca5-d891f63bfcd8"
	pluginChan = "icube-ai"
	ideVersion = "20260212"
	pathChat   = "/api/ide/v1/llm_raw_chat"
	pathModels = "/api/ide/v1/model_list"
	oauthID    = "ono9krqynydwx5"
	pluginVer  = "2.3.83560"
)

type realmCfg struct {
	core, account, pay, ug, ua, region, aiRegion string
	modelListOK                                  bool
}

func realm(acc *core.Account) realmCfg {
	if acc.Region == "global" {
		return realmCfg{
			core: "https://core-normal.traeapi.us", account: "https://grow-normal.trae.ai",
			pay: "https://grow-normal.traeapi.us", ug: "https://grow-normal.traeapi.us",
			ua: "Trae/3.6.2", region: "US", aiRegion: "US",
		}
	}
	return realmCfg{
		core: "https://trae-api-cn.mchost.guru", account: "https://api.trae.com.cn",
		pay: "https://api.trae.com.cn", ug: "https://api.trae.cn",
		ua: "Trae CN/3.4.3", region: "CN", aiRegion: "CN", modelListOK: true,
	}
}

func New() *core.Agent {
	a := core.NewAgent("trae", "Trae")
	a.ModelPrefix = "trae:"
	c := &client{http: core.NewHTTPClient(120 * time.Second)}
	a.Use(core.CapLogin, c).Use(core.CapCheckin, c).Use(core.CapBalance, c).Use(core.CapModels, c).Use(core.CapRelay, c)
	return a
}

type client struct{ http *http.Client }

func tokenOf(acc *core.Account) string { return acc.Creds["access_token"] }

func uuid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func (c *client) ideHeaders(acc *core.Account) http.Header {
	r := realm(acc)
	h := http.Header{}
	h.Set("X-App-Id", appID)
	h.Set("x-plugin-channel", pluginChan)
	h.Set("x-ide-version-code", ideVersion)
	h.Set("x-ide-token", tokenOf(acc))
	h.Set("Authorization", "Cloud-IDE-JWT "+tokenOf(acc))
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json")
	h.Set("User-Agent", r.ua)
	h.Set("X-Device-Id", acc.Metadata["device_id"])
	h.Set("X-Machine-Id", acc.Metadata["machine_id"])
	h.Set("X-Request-Id", uuid())
	return h
}

func (c *client) ugHeaders(acc *core.Account) http.Header {
	r := realm(acc)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Authorization", "Cloud-IDE-JWT "+tokenOf(acc))
	h.Set("x-user-region", r.region)
	h.Set("User-Agent", r.ua)
	h.Set("X-Device-Id", acc.Metadata["device_id"])
	return h
}

func (c *client) doJSON(ctx context.Context, method, u string, h http.Header, body []byte) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		rdr = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rdr)
	if err != nil {
		return 0, nil, err
	}
	h.Set("accept-encoding", "gzip, deflate")
	req.Header = h
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	var r io.Reader = resp.Body
	if strings.Contains(strings.ToLower(resp.Header.Get("Content-Encoding")), "gzip") {
		if gr, gerr := gzip.NewReader(resp.Body); gerr == nil {
			defer gr.Close()
			r = gr
		}
	}
	raw, _ := io.ReadAll(io.LimitReader(r, 8<<20))
	return resp.StatusCode, raw, nil
}

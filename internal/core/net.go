// Package core: 唯一网络出口。
//
// 两个 Android 上踩过的坑（实测）在此一次修掉，所有 provider 共用：
//   1. Android 没有 /etc/resolv.conf → Go 默认 resolver 走 [::1]:53 → look嗑失败。
//      修法：net.Resolver{PreferGo:true, Dial ↔ 公共 DNS}。
//   2. CGO_ENABLED=0 的 Go 二进制在 Android 上 x509.SystemCertPool() 返回
//      “不报错但空”的池 → 所有 HTTPS 报 certificate signed by unknown authority。
//      修法：先试系统池，只有 len(Subjects())>0 才用；否则扫 /system/etc/security/cacerts。
package core

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"os"
	"time"
)

var publicDNS = []string{"223.5.5.5", "119.29.29.29", "8.8.8.8"}

func newDialer() *net.Dialer {
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	d.Resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var lastErr error
		for _, s := range publicDNS {
			addr := net.JoinHostPort(s, "53")
			dd := net.Dialer{Timeout: 5 * time.Second}
			c, err := dd.DialContext(ctx, network, addr)
			if err == nil {
				return c, nil
			}
			lastErr = err
		}
		if lastErr == nil {
			lastErr = errors.New("dns: no servers")
		}
		return nil, lastErr
	}}
	return d
}

func androidRootPool() *x509.CertPool {
	if pool, err := x509.SystemCertPool(); err == nil && pool != nil && len(pool.Subjects()) > 0 {
		return pool
	}
	dirs := []string{
		"/system/etc/security/cacerts",
		"/apex/com.android.conscrypt/cacerts",
		"/data/misc/user/0/cacerts-added",
	}
	pool := x509.NewCertPool()
	loaded := 0
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			pem, err := os.ReadFile(dir + "/" + e.Name())
			if err != nil {
				continue
			}
			if pool.AppendCertsFromPEM(pem) {
				loaded++
			}
		}
	}
	if loaded == 0 {
		return nil
	}
	return pool
}

// NewHTTPClient 返回全网关唯一的 HTTP client。
func NewHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext:         newDialer().DialContext,
			MaxIdleConns:        100,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: 15 * time.Second,
			TLSClientConfig:     &tls.Config{RootCAs: androidRootPool()},
		},
	}
}

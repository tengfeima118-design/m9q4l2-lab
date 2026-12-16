// Package netfix: Android 上 Go 出站网络的两个必需修复（真机实测）。
//
//  1. Android 没有 /etc/resolv.conf → Go 默认 resolver 走 [::1]:53 → 所有域名解析失败。
//     修法：net.Resolver{PreferGo:true, Dial ↔ 公共 DNS}。
//  2. CGO_ENABLED=0 的 Go 二进制在 Android 上 x509.SystemCertPool() 返回
//     “不报错但空”的池 → 所有 HTTPS 报 certificate signed by unknown authority。
//     修法：系统池 len(Subjects())>0 才用；否则扫系统 cacerts 目录。
//
// 接入方式：Init() 在进程启动最早处替换 http.DefaultTransport（覆盖 30 处
// `&http.Client{}` 默认走 DefaultTransport 的调用）；显式自建 Transport 的
// 5 处调用 DialContext()/TLSConfig() 接入。
package netfix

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

// DialContext 供显式自建 Transport 使用。
func DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	return newDialer().DialContext(ctx, network, addr)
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

// TLSConfig 返回带系统根证书的 TLS 配置（Android 空池已修）。
func TLSConfig() *tls.Config {
	return &tls.Config{RootCAs: androidRootPool()}
}

// NewTransport 返回带 Android 修复的 Transport。
func NewTransport() *http.Transport {
	tr := &http.Transport{
		DialContext:         DialContext,
		TLSClientConfig:     TLSConfig(),
		TLSHandshakeTimeout: 15 * time.Second,
		MaxIdleConns:        100,
		MaxIdleConnsPerHost: 20,
		IdleConnTimeout:     90 * time.Second,
	}
	return tr
}

// Init 把 http.DefaultTransport 换成带 DNS/TLS 修复的版本。
// 必须在进程启动最早处（main 开头）调用一次。
func Init() {
	http.DefaultTransport = NewTransport()
}

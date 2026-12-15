// AgentHub v4：单进程计网关（唯一端口 17864，无 api_key）。
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"ah5/internal/core"
	"ah5/internal/providers/deveco"
	"ah5/internal/providers/minimax"
	"ah5/internal/providers/trae"
	"ah5/internal/providers/workbuddy"
)

func main() {
	listen := flag.String("listen", ":17864", "监听地址")
	cfgPath := flag.String("config", "./data/config.json", "账号配置")
	stampDir := flag.String("stamps", "./data/stamps", "签到 runstamp 目录")
	interval := flag.Duration("checkin-interval", 30*time.Minute, "签到巡检间隔")
	flag.Parse()

	reg := core.NewRegistry()
	reg.Register(workbuddy.New())
	reg.Register(trae.New())
	reg.Register(minimax.New())
	reg.Register(deveco.New())

	store, err := core.LoadStore(*cfgPath)
	if err != nil {
		log.Printf("[main] 配置加载: %v（继续空跑）", err)
	}
	pool := core.NewPool(store)
	gw := core.NewGateway(reg, store, pool)
	sch := core.NewScheduler(reg, store, *stampDir)
	lm := core.NewLoginManager(reg, store)
	panel := core.NewPanel(reg, store, gw, lm, sch, pool)
	mcp := core.NewMCP(reg, store, lm, sch, pool)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go sch.Run(ctx, *interval)
	go sch.RunBalances(ctx, 5*time.Minute)
	go lm.Cleanup(ctx, 15*time.Minute)

	mux := http.NewServeMux()
	// /login/* 与 /callback（DevEco 官方回调）
	mux.Handle("/login/", lm.Handler())
	mux.Handle("/callback", lm.Handler())
	mux.Handle("/v1/", gw.Handler())
	mux.Handle("/healthz", gw.Handler())
	mux.Handle("/mcp", mcp.Handler())
	mux.HandleFunc("/debug/gstack", func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 1<<20)
		n := runtime.Stack(b, true)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(b[:n])
	})
	mux.Handle("/", panel.Handler())

	// CORS：壳的启动页是 loadDataWithBaseURL(null,...) 的 opaque origin（Origin: null），
	// 它 fetch /healthz 属于跨源请求；服务端不回 ACAO 的话 WebView 会直接判失败，
	// 启动页就会永远停在「启动网关中」。这是「一直启动不了」的真实原因。
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(204)
			return
		}
		mux.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 60 * time.Second, WriteTimeout: 180 * time.Second, IdleTimeout: 120 * time.Second}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen %s: %v", *listen, err)
	}
	log.Printf("agenthub v4 listening on %s (agents=%d)", *listen, len(reg.All()))

	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		<-sig
		_ = srv.Close()
	}()
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

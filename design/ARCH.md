# AgentHub v4 架构设计（从原理出发，不沿用 v2/v3 代码）

## 0. 为什么重开（前两版实测结论）
- v2（弱模型写）：单进程 Go 网关 + capability 模块，4.6MB。登录链路没打通（自身实现，没对齐上游细节），
  首次打开 404（MainActivity 先 loadUrl 后进程还没监听）。
- v3（整包多进程搬入上游）：73.4MB / Java + libhub + libtrae2api + libbuddy2api + libdeveco + Python。
  实测失败点：
  ① 上游项目各自起随机端口（trae2api auth_callback_url=127.0.0.1:42871）→ 与“统一端口”冲突；
  ② 上游 Go 程序没有 Android DNS 修复 → lookup www.trae.cn on [::1]:53 connection refused；
  ③ 上游面板假设自己占根路径 → 套 iframe 代理后 /assets/*.js 全 404；
  ④ 多进程 backlog 满 + CLOSE-WAIT 堆积 → 时好时坏；
  ⑤ Python 运行时未验证、pydantic-core 需 Termux 社区 wheel；
  ⑥ 体积 73.4MB 与保活风险。

## 1. 设计原则（从原理）
好网关 = 过程中的每个“外部事实”都只写一处：
- **唯一进程**：一个 Go 二进制（libhub.so），单进程内 HTTP server + 调度 + 面板 + MCP。
- **唯一端口**：17864（双栈监听 localhost/::1 均命中）。
- **唯一网络出口**：core.NewHTTPClient（DNS 公共解析 + Android cacerts 兜底 + 超时）。
- **协议事实对齐**：每家 provider 只实现 5 个功能接口（Login/Checkin/Balance/Models/Relay）。
  协议细节（URL/参数/头/签名）逐条取自上游项目源码，每个函数注明来源。
- **无鉴权层**（架构上不存在 api_key）。

## 2. 目录（仓库根 = 项目根）

```
ah4/                       (仓库根)
├── go.mod                        module ah4
├── main.go                       （→ 编译为 libhub.so）
├── internal/
│   ├── core/
│   │   ├── net.go                唯一 HTTP client（DNS + TLS + 超时）
│   │   ├── agent.go              Agent 容器 + capability 注册
│   │   ├── capability.go         Login/Checkin/Balance/Models/Relay 接口
│   │   ├── gateway.go            /v1/* 反代 + /v1/models + 健康
│   │   ├── login.go              统一登录会话（/login/start,poll,callback）
│   │   ├── scheduler.go          签到巡检（runstamp 每天一次）
│   │   ├── config.go             账号/配置持久化（写盘）
│   │   ├── panel.go              统一面板（单页）
│   │   └── mcp.go                MCP 诊断工具
│   └── providers/
│       ├── trae/      trae.go + login.go
│       ├── workbuddy/ workbuddy.go
│       ├── minimax/   minimax.go + sign.go
│       └── deveco/    deveco.go
├── shell-src/                    Android 壳（Java，手工构建）
│   ├── AndroidManifest.xml       targetSdk 34 / specialUse FGS
│   ├── java/com/dsh/ah4/
│   │   ├── MainActivity.java     WebView + 启动等待（修 404）
│   │   ├── GatewayService.java   前台服务起 libhub.so + watchdog
│   │   └── BootReceiver.java
│   └── res/...
├── patches/
│   ├── build_apk.sh              aapt2 → javac → d8 → zipalign -P16 → apksigner
│   └── zip_align.py
└── .github/workflows/build-apk.yml
```

## 3. 关键设计（针对 v3 实测失败点）
1. **端口**：`net.Listen("tcp", ":17864")` + `srv.Serve(ln)`；Android 上 `localhost` 双栈命中。
2. **登录**：统一 `POST /login/start {agent,region}` → `auth_url`；`GET /login/poll?session_id=` → done；
   `GET|POST /login/callback` 收 code —— **回调始终是 17864**（每个 provider 的 authorize URL 都把
   `auth_callback_url`/`redirect_uri` 设为 `http://127.0.0.1:17864/login/callback`，若上游用随机端口，
   则由 provider 自己把回调参数拼成统一回调地址）。
3. **面板**：单页 + `/api/*` JSON；**不用 iframe 托管上游面板**（那是 v3 白页根因）。
4. **DNS/TLS**：`core/net.go` 唯一出口（公共 DNS Dial + cacerts 扫描）。
5. **启动时序**：MainActivity 先加载本地 "启动中" 占位页面，JS 轮询 `/healthz` 返回 200 后才 `location.href="/"`。
6. **保活**：前台服务 specialUse + 5s watchdog + START_STICKY。

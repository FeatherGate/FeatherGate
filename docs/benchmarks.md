# 网关实测 · Gateway benchmarks

[简体中文首页](../README.md) · [English](../README.en.md) · [运行方法 / Reproduce](#reproduce)

**同一条短消息，直连和经过网关差多少？** 串行发送 JSON 请求时，直连模拟上游的中位耗时为 0.386 ms，经过网关为 1.238 ms，相差约 **0.85 ms**。流式请求收到第一段正文的中位耗时相差约 **0.66 ms**。差值包含多一次 HTTP 往返、鉴权、路由、转发和相应的记录开销。

**How much time does the gateway add?** For serial JSON requests the median went from 0.386 ms against the mock directly to 1.238 ms through the gateway, a difference of **0.85 ms**. Median time to first text in a stream rose by **0.66 ms**. These differences include an extra HTTP hop and gateway work such as authentication, routing, forwarding and accounting.

## 进程 · Process

| 指标 / Metric | 中位数 / Median | 5 轮范围 / Range |
|---|---:|---:|
| Linux amd64 二进制 / Binary | 12.39 MiB | 12,990,136 bytes |
| 启动至健康检查成功 / Startup to healthy | 36.53 ms | 32.89–37.15 ms |
| 启动后空闲内存 / Idle RSS | 14.00 MiB | 13.75–14.25 MiB |

独立进程，动态链接并内嵌控制台。每次使用初始化好的新 SQLite 库，从启动 `serve` 到 `/health` 返回正确版本和 `ok`，一秒后读进程 RSS。未计入首次建库、容器和反向代理。

The dynamically linked binary includes the console. Each run starts a fresh process with a new, initialized database. The timer runs from launching `serve` to a matching version and healthy status on `/health`. RSS is read one second later. Initialization, containers and reverse proxies are excluded.

## 请求 · Requests

| 场景 / Scenario | 客户端 / Clients | 成功请求/s · OK/s | p50 (ms) | p95 (ms) | p99 (ms) | 首段 p50 / First output (ms) |
|---|---:|---:|---:|---:|---:|---:|
| 直连 / Direct JSON | 1 | — | 0.386 | 0.575 | 0.695 | — |
| 直连 / Direct SSE | 1 | — | 0.456 | 0.670 | 0.803 | 0.418 |
| JSON | 1 | 662.0 | 1.238 | 1.839 | 12.458 | — |
| SSE | 1 | 624.6 | 1.322 | 1.970 | 12.708 | 1.076 |
| 工具调用 / Tool SSE | 1 | 612.5 | 1.331 | 1.986 | 12.523 | 1.097 |
| 主线路 429 / Failover 429 | 1 | 500.0 | 1.687 | 2.474 | 12.979 | — |
| 主线路 502 / Failover 502 | 1 | 506.2 | 1.668 | 2.338 | 12.932 | — |
| JSON | 4 | 1,431 | 1.724 | 14.119 | 16.933 | — |
| SSE | 4 | 1,373 | 1.880 | 14.728 | 17.103 | 1.390 |

- 2026-12-29，WSL2 Ubuntu 22.04，AMD Ryzen 9 8940HX，Go 1.27.3，`GOMAXPROCS=4`，ext4 临时 SQLite，自动内存目标 3976 MiB。每项 5 轮，每轮 1,000 次，表中是各轮指标的中位数。差值由两组中位数相减，不代表单次调用的固定开销。
- 同一进程内的客户端、网关和模拟上游通过真实 HTTP 回环通信。客户端收到完整响应后再发下一条。普通请求发送 `hello`，返回 `x`。流式首段按第一段可见正文或工具调用 ID 计时。切换场景中，首条线路立即失败，每次清除冷却后再测。
- 经网关的 35,000 次请求全部成功，其中 10,000 次切换到备用线路。核对了 45,000 次上游调用、日志和遥测。另有 10,000 次直连对照。测试不含 TLS、公网、模型推理或长上下文。实际服务的成功率与延迟取决于上游和工作负载。

- The run used the environment above on 2026-12-29. Each cell is the median of five per-run metrics, with 1,000 requests per run. Differences compare medians across runs. They are workload specific.
- Clients, gateway and mock share a Go process and use real loopback HTTP connections. Each client waits for completion before sending its next request. The text fixture returns `x` for `hello`. First output means visible text or a tool call ID. Failover runs clear cooldown between calls and simulate an immediate 429 or 502.
- All 35,000 gateway requests completed, including 10,000 fallbacks. The harness checked 45,000 upstream calls against logs and telemetry. The 10,000 direct requests are separate. TLS, WAN latency, model inference and long contexts are outside this test.

## Reproduce

Linux 或 WSL，在仓库根目录运行。需要 Go、GCC、libc 开发文件、Bash、Python 3 及已缓存的 Go 模块。首次可先运行 `go mod download`。无需 API Key。

Run at the repository root on Linux or WSL with Go, GCC, libc development files, Bash and Python 3. Populate the module cache with `go mod download` first. No API key is required.

```bash
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=1 GOMAXPROCS=4
python3 scripts/benchmark-local.py
GATEWAY_BENCH_CLIENTS=4 GATEWAY_BENCH_MEMORY_MIB=0 \
go test -buildvcs=false -run '^$' \
  -bench '^Benchmark(Gateway|Direct)Loopback$/^(JSON|SSE|ToolSSE|JSONConcurrent|SSEConcurrent|Failover429|Failover502)$' \
  -benchtime=1000x -count=5 ./internal/app
```

[进程测量 / Process probe](../scripts/benchmark-local.py) · [HTTP 测试 / HTTP harness](../internal/app/gateway_benchmark_test.go) · [指标说明](gateway-benchmarks.md) · [Memory policy](chat-resource-policy.md)

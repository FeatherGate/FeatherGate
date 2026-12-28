# 网关回环基准与可靠性回归

[BenchmarkGatewayLoopback](../internal/app/gateway_benchmark_test.go) 以一次客户端请求为一个操作。两个 HTTP 连接都走本机回环。客户端访问真实的 `POST /v1/chat/completions`，网关用 OpenAI 适配器访问模拟上游。两条路由指向同一个测试监听器下的不同路径。仅允许该上游端口，其他地址在解析和拨号前被拒绝。数据全部合成，无需启动实例、配置密钥或指定数据库。

## 离线运行

在 Linux 或 WSL 的仓库根目录，使用 [开发说明](development.md) 约定的 Go 和 CGO 环境。先做小样本检查。

```bash
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=1
go test -buildvcs=false -run '^$' -bench '^BenchmarkGatewayLoopback$' \
  -benchmem -benchtime=5x -count=1 ./internal/app
```

比较版本时，保持机器、Go、`GOMAXPROCS`、并发数和操作数一致。每个子项分别运行多轮。并发组默认 4 个客户端，允许通过 `GATEWAY_BENCH_CLIENTS` 指定 1 到 100。一个客户端收到完整响应后再发下一次，总操作数由 `-benchtime=Nx` 指定。实际客户端数最多为 N，运行期间的在途请求数会变化。

```bash
# 固定负载，比较流式请求写日志时有无后台查询的差异
go test -buildvcs=false -run '^$' -bench '^BenchmarkGatewayLoopback$/(SSEConcurrent|SSEWithUsage|SSEWithUsage50Hz)$' \
  -benchmem -benchtime=500x -count=3 ./internal/app

# 可选压力测试，保留默认资源限制
GATEWAY_BENCH_CLIENTS=100 go test -buildvcs=false -run '^$' \
  -bench '^BenchmarkGatewayLoopback$/(JSONConcurrent|SSEConcurrent|SSEWithUsage|SSEWithUsage50Hz)$' \
  -benchmem -benchtime=500x -count=1 ./internal/app
```

## 计时和校验

所有场景都使用临时文件 SQLite 和实际迁移、鉴权、资源准入、模型组解析、请求预留、适配器、最终日志与遥测。建库、建路由、启动服务、分配采样数组和最后核对数据不计时。计时包含首次建连、客户端与模拟上游的处理成本。未模拟公网、TLS 或模型推理时间。

| 场景 | 负载与检查 |
|---|---|
| JSON、SSE、ToolSSE | 串行文本、流式文本、流式工具调用。客户端检查预期内容或工具标识，流式还要求收到 `[DONE]` |
| Failover429、Failover502 | 第一条路由返回指定错误，第二条路由成功。每次串行请求前清除首条路由的冷却记录，保证每次都测到切换。冷却清理只计入整体运行时间 |
| JSONConcurrent、SSEConcurrent | 多个客户端共享同一合成 Key，正常写入日志 |
| SSEWithUsage | 在 SSEConcurrent 上增加一个循环调用 `Store.UsageAnalytics` 的读取协程。查询和写入共用同一临时库，日志从空表随请求增长。统计读取包含构造结果，省去管理端 HTTP 和 JSON 序列化。末次查询结束后才停表 |
| SSEWithUsage50Hz | 首次立即读取，随后每 20 毫秒提供一次读取机会，读取不会重叠。查询慢时会合并或跳过时钟信号。对照各版时同时看实际完成频率 |

每轮将成功数与数据库成功行、日志总行、遥测行对齐，将切换数与实际上游调用、尝试记录对齐。内容保存关闭，`request_contents` 必须为空。并发时仅将明确返回 `request_capacity_unavailable` 的 503 单独计为准入拒绝，它发生在预留请求之前。其他异常、零成功或核对不一致会使基准失败。

- `success%`、`capacity503%`、`fallbacks/op`、`upstream/op` 的分母均为发出的客户端请求总数。两项切换场景预期每次切换 1 次、调用上游 2 次。
- `ok/s` 为每秒完成的成功请求数。并发时 `ns/op` 是总耗时除以请求总数，包含快速拒绝。请结合成功率和成功请求延迟判断吞吐变化。
- `total-p50-us`、`total-p95-us`、`total-p99-us` 从客户端构造请求前计到读完并关闭响应。流式 `first-*` 从同一起点计到客户端读到首个文本或工具标识所在行，忽略响应头与心跳。单位均为微秒。只统计成功请求，按完成顺序每隔 ⌈N / 8192⌉ 个取一个，最多 8192 个样本，使用最近秩分位数。5 次样本只适合检查执行路径。
- `usage-queries` 为测量窗口内完成的统计查询总数，`usage-queries/s` 是实际平均读取频率。无间隔模式下两版完成的分析工作量可能相差很大。连续查询的数量取决于读写速度。该项的 `B/op`、`allocs/op` 与吞吐也包含查询开销。要单独考察固定历史数据量下的临时 SQLite 读路径，可运行 [BenchmarkUsageAnalytics 和 BenchmarkRequestLogFilter](../internal/app/usage_benchmark_test.go)，这两项不经过网关 HTTP 或上游。

## 可靠性回归

```bash
go test -buildvcs=false -count=1 ./internal/app \
  -run '^Test(GatewayLoopbackCancelAfterText|StreamingFallbackBeforeFirstEvent|StreamFirstProgressTimeoutFailsOverWithDiagnostic|StreamRoleAndCommentsDoNotSatisfyFirstProgress|NoFallbackAfterStreamCommit|PublicSSEKeepAliveClientCancellationStopsUpstreamWithoutRetry)$'
```

[首进度超时诊断](../internal/app/stream_timeout_test.go) 直接调用网关，读取临时库中的超时设置，核对仅收到角色或心跳时可切换，不走公共路由的请求日志写入。[公共路由回归](../internal/app/app_test.go) 使用进程内 HTTP 记录器，检查首进度前能切换、已输出后断流不能重放。另有两项使用真实下游回环连接，分别在[仅收到心跳](../internal/app/sse_keepalive_test.go)和[收到首段正文](../internal/app/gateway_benchmark_test.go)后取消，确认上游停止且临时库中只有一次尝试。

## 管理端查询与负载

```bash
GOMAXPROCS=4 go test -buildvcs=false -run '^$' \
  -bench '^BenchmarkUsageAnalytics$' -benchtime=3x -benchmem -count=3 ./internal/app
GOMAXPROCS=4 go test -buildvcs=false -run '^$' \
  -bench '^BenchmarkRequestLogFilter$' -benchtime=12x -benchmem -count=5 ./internal/app
```

[查询基准](../internal/app/usage_benchmark_test.go) 生成 1 万和 5 万行合成日志，固定请求时刻、部分推理记录和失败原因。统计分别覆盖默认视图、按模型与路由双分组再按 Key 拆分、按推理强度筛选。日志分别测试最新一页、按模型、直接错误、推理记录和从多次尝试中识别的最后失败。每次检查返回数量。比较版本时，使用相同的数据生成器、预热、Go 版本和并发设置，并单独观察机器负载。

统计按行归入汇总、表格和非空时间桶，释放 SQLite 读取快照后再排序组装响应。「其他」合并原始样本后计算分位数。使用精确分位数仍要保存测量样本，内存随样本数与非空组数增加。500 行表格上限不会限制计算所有分组的开销。

服务启动时独立尝试建立模型和失败日志两个可选索引，合计给出 5 秒的上下文预算。失败会记入服务日志，查询仍可使用原有索引，下次启动再尝试。旧库首次构建会需要磁盘空间和一次性写入，新增日志也有维护索引的成本。单独执行备份无需建这两个索引。

## 测量实例和口径

2026-12-27 以 Go 1.27.3、WSL Linux amd64、`GOMAXPROCS=4` 做同机对比。优化前后使用相同的合成数据和查询。以下为当时的测量结果，当前版本可按上述命令重新测量。统计取每轮 3 次、共 3 轮的中位值。日志取每轮 12 次、共 5 轮的中位值。用量为累计分配字节，不代表常驻内存或峰值。

| 5 万条记录 | 优化前 | 优化后 | 每次分配 |
|---|---:|---:|---:|
| 默认统计 | 270.6 ms | 180.9 ms | 77.2 → 24.9 MB |
| 双分组和拆分 | 288.8 ms | 196.5 ms | 79.2 → 27.2 MB |
| 按推理强度的统计 | 233.9 ms | 179.7 ms | 70.6 → 20.2 MB |
| 按模型查日志 | 2.72 ms | 0.29 ms | 约 78 KB |
| 从尝试记录归类失败 | 11.32 ms | 8.83 ms | 约 2.85 MB |

## 并发成功率的解读

旧版一次压力测试使用 100 个客户端，每个客户端串行发送 5 次请求。共 500 次，成功 141 次，成功率为 28.2%。每次完成或收到拒绝就立即补发，客户端没有遵循 `Retry-After` 退避，有的客户端会在其他请求尚未完成时耗尽自己的 5 次机会。该比例只反映当时的请求到达方式和准入策略，无法推算当前版本的并发上限。

当前版本按单个进程的[内存目标](performance.md)控制请求准入。使用[离线复测命令](performance.md#离线复测)分别测量连续补发、单次突发、慢上传、跨接口混合和长短请求并发。比较成功吞吐和延迟时一并记录容量拒绝数。

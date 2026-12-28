# 内存上限、请求准入与离线复测

[离线复测](#离线复测) · [English policy](chat-resource-policy.md) · [配置写入与回退](config-concurrency.md) · [网关实测](benchmarks.md)

## 选择和检查上限

打开 **设置 → 网关设置 → 内存上限**，留空选自动，或填写 32 到 1,048,576 之间的整数，单位为 MiB。保存后立即调整准入。调低上限时已有回答继续生成，新的请求可能需要等待。网关按需分配，不会预占所填容量。这个值控制单个服务进程，共用一台机器或一个容器的多个副本需要一起核算。

| 模式 | 实际生效值 |
|---|---|
| 自动 | 主机总内存的 40% 和可见 cgroup 有限上限的 80% 取较小者。只探测到一项时用这一项。启动时的空闲量只影响压力 |
| 自动模式无法探测两种容量 | 回退到 256 MiB，控制台标识来源。非 Linux 环境依靠 Go 运行时指标，缺少主机和容器信息时建议手动核定 |
| 手动 | 以保存的整数 MiB 为准，同时不超过每项已检测容量的 90%。两种容量都未知时使用保存值。界面提示裁剪和约束来源，导出仍保留填写值 |

Linux 通过 [procfs 和 cgroup](../internal/admission/platform_linux.go) 识别 v1、v2 及可见上级，按最小有限容量确定目标。每一级用自己的限额、当前用量和预计增长计算压力，取最紧张的一层。采样时会重新读取容量，暂时读不到已知限额时保留上次的约束。若容器只暴露宿主机内存，实际容器配额不可见，自动模式可能高估。启动后应在 **系统状态 → 内存与请求明细** 核对来源、主机容量和容器限制。

当用量超出该层硬限制的幅度不超过 1% 时，先从可抵扣的干净文件缓存中扣除全部超额，剩余量最低为零。超额大于限额的 1% 时，该层可用空间直接按零处理。例如 512 MiB 限额下，若超出 64 KiB 且有 420 MiB 干净非活跃文件缓存，估算余量为 210 MiB 减去 64 KiB。没有可抵扣缓存就没有余量。这个判断不改变硬限制或网关内存目标。

文件被反复读取后，Linux 可能将同一批缓存页从非活跃列表移到活跃列表。对每个有限的 cgroup，网关按非活跃干净文件页的 50%、活跃干净文件页的 12.5% 估算可回收量。活跃部分的抵扣最多是该级限额的 10% 或 512 MiB 中较小者。两类合计受实际用量和可见文件总量约束，先从抵扣较多的一类扣除共享内存、脏页与正在写回的页。该估值只影响 cgroup 可用空间，不会提高网关上限或再次抵扣主机提供的 `MemAvailable`。

只有运行网关的进程会设置 Go 软内存限制。取生效值约 80%，最低 8 MiB，同时尊重更小的现有 `GOMEMLIMIT`。Go 运行时之外的 SQLite、系统库等仍有内存开销。已有请求的大响应、GC 周期、页缓存和管理操作可能让 RSS 暂时超过目标。密码校验本身也要空间，默认生成的密码哈希一次校验就需要约 64 MiB。调低网关目标不会降低其校验成本。

### 从旧版迁移

1. 升级前保留可验证的数据库备份、旧二进制与配置导出。数据库没有新设置时按自动模式启动。读取配置不会把机器探测结果写入数据库。
2. 移除旧的 `GATEWAY_CHAT_READ_PARSE_SLOTS`、`GATEWAY_CHAT_ADMISSION_WAITERS`、`GATEWAY_CHAT_ADMISSION_WAIT_MS`、`GATEWAY_CHAT_REQUEST_RESOURCE_MIB` 和 `GATEWAY_CHAT_AGGREGATE_RESOURCE_MIB`。启动时只记录遗留变量名和迁移提示，不读取其值来调度，无效旧值也不会阻止启动。
3. 首次使用检查自动结果。新版的 `memory_limit_mib` 用 0 表示自动。旧客户端或旧导入文件省略这一项时保留现值。文件回导旧版前参照[兼容说明](config-concurrency.md)。
4. 监控迁移到单一的 `resources.admission` 对象。旧的 `read`、`decode`、`budget` 分阶段统计与权重值已经删除。

### 进程之外的最后一道保护

以下是独立部署的示例数值。配置前根据混合负载的实测峰值、认证开销和同组其他进程留余量。硬限制可能使内核在内存不足时终止进程，不能保证在途回答交付。以下示例不会由网关自动安装或修改。

systemd 服务的覆盖配置可以使用以下内容。

```ini
[Service]
MemoryAccounting=yes
MemoryHigh=448M
MemoryMax=512M
```

使用容器时，可在现有启动参数中设置 `--memory=512m`。Docker 中同时设置 `--memory-swap=512m` 可以把内存与交换空间合计控制在相同数值，需内核支持。只限制交换空间无法替代内存限制。不要把同样的 512 MiB 直接填作进程目标。在主机容量足够且没有更紧的上级约束时，512 MiB 的硬限制对应自动目标 409.6 MiB、Go 软限制约 327.7 MiB。部署后核对实际读取值。使用 cgroup v2 时还可检查 `memory.events`。

## 网关如何放行

公开 Chat、Responses、Conversations、图片、转写、Decisions 和管理端 Playground 共用同一套控制器。鉴权、权限检查、Key 版本复查、计费、流式提交和失败换线沿用各入口原来的规则。没有按请求总条数或 64 KiB 大小分档的并发名额。

- **公开接口上传**按当前缓冲容量计入。首次分配不超过 4 KiB，扩容前计入新旧缓冲同时存在的峰值，复制后归还旧容量。长度未知时也逐步申请。等待扩容会暂停读体。若代理提前接收了完整请求，客户端可能只感受到代理的缓冲行为。
- **Playground** 的外层请求由计量的 JSON 解码器读到首个完整值，最多读取 24 MiB，无需等到 EOF。沿用服务端读取超时。网关设置中的公开请求体上传超时不适用于这一外层。
- **解析**公开 JSON 和 Playground 内层请求前，先扫描结构和转义开销。普通文本、多图、音频、原生 JSON 和 multipart 的副本数量、解码和重放开销不同。[估算代码](../internal/admission/estimate.go)把解析期的临时空间与执行所需的保留量分开。图片生成额外预留 48 MiB，目标不超过 80 MiB 时单请求空间不足以生图。
- **执行**前按请求内容、可选线路、工具、媒体、日志前缀和 Playground 预览更新同一份预留。上游响应开始后，按响应长度、缓冲增长、流式事件和签名继续更新。对于已经可能产生费用的回答，压力增加会延缓后续准入，不据此中断、自动重放或切换线路。
- **结束**时归还预留，失败和取消也走释放流程。等待时不占用数据库事务。准入拒绝发生在预留请求日志和调用上游之前，Dashboard 的成功率不含这类请求。

解析结束后若还需排队，在原有承诺内把已经形成的对象从后续增长转入已占用。这样下一次采样看到解析结果时，不会再为同一批对象预留空间。

### 编码、重试和回答的生命周期

公开接口和 Playground 的流式 Chat 都按[完整候选线路](../internal/app/shared_admission.go)估算工具开销。候选非空且全部使用 OpenAI 兼容协议时，网关逐帧转发工具参数。声明工具、指定工具选择或携带工具历史都不再额外预留 2 MiB。基础流式空间仍为 256 KiB，有多条候选线路时再加 256 KiB。请求体、日志和预览另计。混合线路和其他协议保留原有工具预留。

单个上游 SSE 事件仍限 2 MiB。网关解码后按实际帧大小更新预算。大量已在执行的请求同时收到大帧时，进程内存可能短时超过软目标。相同大小的工具参数分散在小帧中传输时，OpenAI 适配器无须同时保留全部分片。

预检仍按完整解析峰值做判断。校验成功后，对只含角色与字符串正文、没有扩展或可选字段的消息，保留类型化消息和可写空表，归还已释放的字段表空间，每条按 256 字节保守估算。含扩展、显式空值或工具字段的消息仍按原有 JSON 语义处理。

上游 JSON 或 multipart 构建完成时，[控制器](../internal/admission/response.go)按实际编码缓冲容量将对应的预留转成已持有量。传输层可能通过重放函数或响应中的原请求引用正文，收到响应头后仍保留这部分计量。存在备用线路、动态推理降级或多模态重试机会时，保留重新构造请求需要的空间。下一次尝试会先恢复原始构造预算，清空上一次请求体和响应缓冲的计量。

确认不会重试后，归还剩余的构造临时空间。单路且无额外重试的请求可在发送前归还，流式请求最晚在确定交付时归还。工具、图片、签名及日志的独立预留不参与此次归还。Playground 需要保留调试信息，继续保留构造预算。未提供实际编码读数的自定义适配器也维持原有预留。进入执行阶段后，这些变化只影响后续准入，不重新排队正在执行的上游请求。

### 压力和排队

每 200 毫秒在后台采样一次，申请、阶段转换、释放和修改上限时即时更新决策。[压力值](../internal/admission/pressure.go)取进程、主机和容器压力的最大值。进程侧比较“空闲基线加已计入的请求内存”和“估算工作集加采样后尚未反映的内存”，用较大者再加后续预留及排队开销。不把预留和已占用的同一缓冲重复相加。对已释放但待回收的内存只在有证据重叠的范围内扣减。

| 状态 | 进入 | 回落至低于 | 新请求和在途请求 |
|---|---:|---:|---|
| 正常 | — | — | 只要能容纳请求及必要的完成空间即可继续 |
| 升高 | 70% | 64% | 优先允许增量较小的新请求，保留已有上传和解析继续推进的机会 |
| 较高 | 85% | 78% | 优先延缓大额增长，外部余量充足时允许低增量请求使用剩余空间 |
| 紧张 | 94% | 88% | 普通新增分配等待，继续释放内存、处理取消和交付已经生成的响应 |

每次申请都检查放行后的压力，包括读体扩容、解码和执行切换。只有主机与每一级 cgroup 的预计压力都低于 70%，且网关没有进入紧张状态时，才可使用进程目标内的弹性空间。若预计压力达到 85%，或仍处在较高状态，则先检查再容纳一份同样的新增需求后，进程压力是否仍低于 90%。满足才立即放行，不按请求体大小或接口划分。计算增量时也考虑已采样的持有量转成未来增长的情况。

累计等待至少 250 毫秒后，在下一次调度时取得优先资格。新的申请仍需满足外部条件和 90% 上沿，已有缓冲的请求可在原有 94% 保护线内继续推进。若让行会比实际扩容占用更多空间、让队列开销触发紧张状态，或等候空间不足，已持有缓冲且能安全推进的请求无需为公平性额外等待。仅为让行产生的短等待不会触发额外 GC。回差仍决定状态转换，压力真正紧张时不使用这部分弹性。

单请求的预计峰值最多为目标的 60%，还受进程空闲基线约束。准备期保留一份完成最大未完成请求所需的余量，避免多个上传都持有部分数据而无人能继续。就算当前 RSS 较低，已放行的请求也可能占用了这部分空间。缩小和退出时会重新核对最大值。

新请求入队时，队列自身开销受目标的 1.25% 和 16 MiB 中较小者约束，也要有实际预算可用。调低目标后，已有等待项可能暂时超过新的队列预算。新请求排队按 64 KiB 连接开销计，已持有缓冲的请求额外按 4 KiB 计。这些数值用于估算内存，和请求体大小分类无关。队首累计等待满 250 毫秒后优先于新到请求，已持有缓冲的请求可继续申请完成所需的空间。持续高压下，上传或解析也可能等到超时。一张请求票据在各阶段累计最多等待 2 秒，客户端取消会撤出。公开读体期间的等待也受上传截止时间约束。

排队可能让 Go 暂时停止分配，已经无用的对象却还没有经历下一轮回收。[停滞处理](../internal/admission/recovery.go)只在队首已等待至少 100 毫秒、相邻采样间没有自然回收、Go 堆对象至少 1 MiB 且工作集高于空闲基线加已计入占用时，才检查回收是否有帮助。若即使释放全部 Go 堆对象也无法满足环境、完成余量或预算约束，就不会触发。每个等待项最多触发一次，两次额外回收之间至少间隔 500 毫秒，且需观察到新的请求完成或等待队列清空。后台在锁外执行，完成后按真实采样重新判断。

| 返回 | 原因与处理 |
|---|---|
| `413 body_too_large` | 公开接口原始字节超限。Chat、原生 Responses 和 Decisions 为 64 MiB，图片为 1 MiB，转写为 32 MiB。Playground 的外层请求限 24 MiB，沿用管理接口错误格式 |
| `413 request_too_complex` | 单请求预计峰值或 multipart 转换、重放上限超出。检查正文、消息结构、图片和重建后的文件。调高目标不会放宽协议上限 |
| `503 request_capacity_unavailable` | 队列或剩余空间不足时可立即拒绝，已入队者在等待超时后拒绝。遵循 `Retry-After: 1` 并限制重试次数 |
| `408 request_body_timeout` | 公开上传达到截止时间，包括读体中等待扩容的时间 |
| `400 request_body_canceled` | 公开读体中客户端取消，包括读体时等待扩容 |
| `408 request_canceled` | 在读体流程之外的准入等待中，请求上下文已取消或过期 |

登录、常规管理操作和模型列表不走推理队列。Playground 的推理请求仍需准入。无查询参数的原生取消在没有正文或只有不超过 1 KiB 的空 JSON 对象时可使用专门保留的字节预算，仍检查 Key、归属和额度。探测空正文和已确认的取消分开计量，防止慢探测耗尽取消空间。

## 观测口径

控制台在网关设置或系统状态可见时读取 `GET /admin/api/system/memory`。读完后等待 5 秒再发下一次。接口返回 404 时暂停定时轮询，可手动重试或重新加载页面。该接口需要管理员会话，只返回汇总。请求失败会标记读数过期，保留草稿。完整的 `GET /admin/api/system/status` 还会执行数据库完整性检查，不适合频繁轮询。侧栏保留原有的 60 秒探活。其 `resources.admission` 与轻量接口同结构。以下峰值和累计计数随实例重启清零。

| 指标 | 如何读 |
|---|---|
| `memory_limit_mib`、`limit_bytes`、`source`、`clamped` | 保存的设置、实际生效字节、决定生效值的来源、手动值是否被环境裁剪 |
| `single_request_bytes`、`pressure_gc` | 当前单请求预估内存上限，以及排队停滞时由控制器额外触发的 Go 回收次数。后者也计入整体 GC 次数 |
| `host_bytes`、`cgroup_bytes`、`go_limit_bytes` | 已知主机容量、可见的有限容器约束、服务进程设置的 Go 软上限。未知或未管理时省略 |
| `rss_bytes`、`working_bytes` | 最近采样的常驻集与估算工作集。前者在不支持时省略。后者已考虑可复用空间 |
| `held_bytes`、`reserved_bytes`、`queue_bytes` | 已计入的对象及缓冲、预计后续增长、队列自身开销。三者之和为 `committed_bytes`，历史最高值为 `peak_bytes` |
| `response_bytes`、`peak_response_bytes` | 观测到的在途回答缓冲及其峰值。已经计入占用，不能再加一次 |
| `pressure_percent`、`state`、`last_high_ms` | 压力百分数可超过 100。状态包含回差。最近进入高压的 Unix 毫秒时间在尚未发生时省略 |
| `active`、`uploading`、`decoding`、`executing`、`probing`、`canceling` | 活动票据及各阶段数量。控制探针可能换成新票据。不要用 `admitted` 推算模型调用量 |
| `waiting`、`peak_waiting`、`peak_active` | 当前等待、等待峰值和活动峰值。已有内存的上传在等扩容时也计入活动，不能把活动数与等待数相加 |
| `admitted`、`rejected`、`too_large`、`canceled` | 累计首次获准票据、容量拒绝、估算过大、等待或申请时取消。单个请求的多个阶段可能分别出现在这些累计值里 |
| `timed_out`、`waited`、`wait_us`、`max_wait_us` | 等待超时已计入容量拒绝。已结束的等待次数和总、最长微秒含取消或超时，一次请求可有多次等待 |

系统状态的 `resources.sqlite` 中，`wait_count`、`wait_us` 是等待连接的次数和累计微秒。`log_write_wait_count` 在发生请求日志写入争用时增加，`log_write_wait_us` 在等待结束后累计微秒，包含被取消的等待。一次请求可能在预留和收尾时分别等待。这两类等待与内存准入等待是分开的，均不能直接当成 SQLite 内部等待写锁的时间。

SQLite 一次只允许一个写事务。公开请求、Playground 预留和请求完结在[取得连接前协调日志写入顺序](../internal/app/log_writer.go)，避免多条连接都等同一把写锁。上游调用、流式传输、读取、管理写入和维护不持有这把日志锁。密钥版本与额度仍在数据库事务内检查，完成日志与遥测仍一起提交，正文在主记录成功后另写。收尾的 5 秒时间包含写入排队、SQLite 等待和数据写入。若其他事务长时间占用数据库，收尾仍可能失败，应检查 `request_log_write_failed`。

系统状态还可读 `goroutines`、`heap_in_use_bytes`、`total_alloc_bytes`、`gc_cycles` 和 `gc_pause_ns`。平台支持时返回 `rss_bytes`、`cpu_user_us` 和 `cpu_system_us`。顶层 `memory_alloc_bytes` 表示 Go 已分配堆对象。

## 离线复测

使用项目的 Linux 或 WSL 环境、本机依赖缓存、临时 SQLite 和回环模拟上游。每次只选一个子项，固定 `GOMAXPROCS`，比较峰值时为每轮启动独立进程。测试用的 `GATEWAY_BENCH_MEMORY_MIB` 只对使用回环夹具的基准生效。服务配置仍只有控制台的内存上限。基准不会替调用进程设置 Go 软上限，下面同时对齐运行时设置。

```bash
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=1 GOMAXPROCS=4
# 已知长度慢上传。384 MiB 准入目标和约 307.2 MiB 的 Go 软限制
GATEWAY_BENCH_MEMORY_MIB=384 GOMEMLIMIT=322122548 \
  go test -buildvcs=false -run '^$' -bench '^BenchmarkMemoryWorkload$/^Slow128KiB$' \
  -benchtime=1x -benchmem -count=1 ./internal/app
# 4 个 5 MiB 转写文件，5 个 2 MiB Responses 和 1 个 200 KiB Chat
GATEWAY_BENCH_MEMORY_MIB=384 GOMEMLIMIT=322122548 \
  go test -buildvcs=false -run '^$' -bench '^BenchmarkMemoryMixedAPIs$/^Long$' \
  -benchtime=1x -benchmem -count=1 ./internal/app
# 低目标下重叠的长请求
GATEWAY_BENCH_MEMORY_MIB=64 GOMEMLIMIT=53687092 \
  go test -buildvcs=false -run '^$' -bench '^BenchmarkMemoryWorkload$/^PressureLong$' \
  -benchtime=1x -benchmem -count=1 ./internal/app
# 短请求突发与连续补发
go test -buildvcs=false -run '^$' -bench '^BenchmarkChatTraffic$/^Burst100Delay500ms$' -benchtime=100x -benchmem -count=1 ./internal/app
GATEWAY_BENCH_CLIENTS=100 go test -buildvcs=false -run '^$' -bench '^BenchmarkGatewayLoopback$/^SSEConcurrent$/^clients=100$' -benchtime=500x -benchmem -count=1 ./internal/app
# 存活堆检查点。此测试会主动触发 GC，不用它测耗时
GATEWAY_HEAP_CHECKPOINTS=1 GATEWAY_HEAP_100_STREAMS=1 go test -buildvcs=false -run '^TestGatewayHeapCheckpoints$' -v -count=1 ./internal/app
```

- [多请求波次](../internal/app/memory_workload_test.go)和[跨接口混合波次](../internal/app/memory_mixed_api_test.go)每次操作发起一整波。慢体等到 HTTP 100 Continue 后写 8 KiB 再暂停 150 毫秒。核对完整数据、尾标、转发模型、计费、调用次数和日志。报告成功、容量 503 和 413，超时、内容不符或其他错误会使基准失败。
- [普通流量](../internal/app/performance_benchmark_test.go)和[连续补发](gateway-benchmarks.md)每次操作是一条请求。Burst100 的操作数用 100 的整数倍。ParallelPayload 的操作数用对应并发数的整数倍。仅对成功样本计算从客户端发起到读完的 p95。不同成功率下应同时看成功吞吐、拒绝和耗时。
- `process-peak-MiB` 是 Linux 进程历史 RSS 峰值，包含夹具、客户端、网关、模拟上游和 SQLite。`B/op` 为累计分配字节，和常驻峰值的意义不同。`gc-cycles`、`gc-pause-us`、`cpu-us/op` 分别是计时区间的 GC 次数、累计暂停微秒和每次操作的进程 CPU 微秒。
- `log-write-waits/op`、`log-write-wait-us/op` 按操作折算日志写入争用次数与等待微秒。波次基准的操作是整波。结合客户端延迟和完成数一起看，避免把从连接池移出的等待误作消失。
- 比较版本时，使用相同的测试输入、Go 版本、并发数和软限制。单独测量启动时间和空闲 RSS 时，使用[独立进程基准](benchmarks.md#reproduce)。

### 长请求执行期间的小请求

[公平性基准](../internal/app/memory_fairness_test.go)先发出 4 个大请求，让模拟上游暂缓响应，再同时发出 20 个小请求。以下命令沿用上面的离线环境，每轮为每个场景启动独立进程。保持 `-benchtime=1x`，每次只跑一波。

```bash
for target in 205 410; do
  for sample in Single History Dense; do
    GATEWAY_BENCH_MEMORY_MIB="$target" GOMEMLIMIT="$((target * 4 / 5))MiB" \
      go test -buildvcs=false -run '^$' -count=1 -benchtime=1x -benchmem \
      -bench "^BenchmarkMemoryFairness$/^${sample}$" ./internal/app
  done
done
```

只比较 `large-held=4` 且 `full-wave=1` 的样本，确保小请求发出时四个大请求都已到达上游。查看 `small-ok`、`small-capacity503`、`small-expired` 和 `small-wave-us`，分别了解完成数、容量拒绝数、等待超时数和整批小请求耗时。用 `initial-pressure-pct` 和 `after-small-pressure-pct` 比较小请求发出前后、上游仍未放行大请求时的内存压力。

## 文本留存与用量

公共 Chat 与控制台对回答的用途不同。日志截断不会裁剪发送给客户端的流式输出，传输或上游失败仍可能导致回答中断。Key 关闭内容保存时，公共 Chat 只为估算累计已成功交付文本的 Unicode 码点数。开启保存时，额外保留日志需要的前缀和一个跨界字符，用于判断是否截断。落库规则保持每个字段 1 MiB 的 UTF-8 完整前缀，截断时再附加省略号。提示词经过原有脱敏后也只保留写库所需的前缀。合成 SSE 仍先完成非流式请求，按原规则校验及转发所有帧。

上游给出完整计数时优先使用。Chat 流在调用前按原格式统计输入码点。用量不完整时，分别对输入和输出码点数除以四向上取整。原生 Responses 在上游未报告用量时保留未知状态。非流式适配器只在缺少计数时遍历输入，沿用各自原先的分隔符、角色和工具参数口径。估算计数仍不得作为付费单价的计费依据。

Playground 要把完整正文返回给下一轮对话，不能使用日志裁剪策略。调试用的 `raw_sse` 预览仅保留前 2 MiB 和用于判断截断的额外字节。Responses 的最终文本独立从事件流提取，超过预览上限后到达的文字仍然有效。普通 API 和 Playground 都继续保留完整的协议结束判断。

## 上传和 JSON 副本

声明长度的公开上传先从不超过 4 KiB 的缓冲开始。超过 2 MiB 的已知长度上传随后按不超过已收数据约两倍的容量增长。已知长度的大响应在已计入预留的范围内按最多约四倍增长以减少复制。未知长度、超出提示范围以及声明偏小的剩余数据仍受同一实际字节上限和读截止时间约束。

公共 Chat 校验后只保留规范的消息历史。独立调用 `ValidateChatRequest` 仍可检查 `Raw`，发送请求和生成脱敏日志只写入一次规范的 `messages`，避免其他大小写拼法带出重复消息。扩展字段仍保留原始数字、签名、空值及数组。适配器可替换或删除自己字段表中的条目，共享的 JSON 字节和已校验媒体只读，需要原地修改时先做深复制。程序直接传入无法编码的消息或工具时，请求构造返回错误。

推理审计检查适配器交付的 `GetBody`。内置编码器处理至少 32 KiB、确定不含任何控制参数根键的普通对象时，给这个重放体标记空审计，避免重新解码长消息。替换重放体、自定义编码、出现候选字段或控制容器时仍按真实请求读取和校验。无法审计的强制档位不能直接发往上游。

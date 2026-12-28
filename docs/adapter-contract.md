# Chat 适配器契约

[内置清单](../internal/app/adapter_builtin.go) 按 `openai`、`anthropic`、`gemini` 排列。网关启动时用 `NewBuiltinAdapterRegistry` 建立独立注册表。Provider 写入时先去除协议名首尾空白并转小写，再按清单校验。自动探测按清单顺序尝试已注册的协议，找到首个包含模型的成功目录就停止。指定协议只查该项。测试和其他调用方仍可用 `NewAdapterRegistry(adapters...)` 注入子集或替身。

## 支持范围

| 协议 | 上游请求与认证 | 当前 Chat 转换边界 | 正常流结束 |
|---|---|---|---|
| OpenAI 兼容 | `chat/completions`，`Authorization: Bearer …` | 模型放在请求体。保留兼容字段和多选项，按目标服务处理特定参数。 | 收到 `[DONE]` |
| Anthropic | `/v1/messages`，`x-api-key` 和 `anthropic-version` | 模型放在请求体。原生文本、内嵌图片、工具块，单选项。无音频输入。 | 收到 `message_stop`。工具块须先关闭并给出停止原因。 |
| Gemini | `/v1beta/models/{model}:generateContent`，流式用 `:streamGenerateContent?alt=sse`，`x-goog-api-key` | 模型放在 URL 路径。原生文本、内嵌图片与音频、完整函数调用，单选项请求。 | 上游 EOF 时所有已见候选均给出结束原因，或已明确拦截提示词。 |

表中列出适配器能表达的内容。路由还要满足[模型能力](../internal/app/capabilities.go)、管理员覆盖和[请求筛选](../internal/app/upstream.go)。能力值为 `supported`、`unsupported` 或 `unknown`。图片和音频输入需要肯定的能力证据。目录探测成功只说明能读取模型列表。图片输出、音频转写和 Decisions 另有 OpenAI 路由限制，原生 [Responses](../internal/app/native_responses.go) 由独立路径处理。注册一个 Chat 适配器不会自动开放这些端点。

## 请求和响应

- [Adapter](../internal/app/adapter.go) 实例会并发复用。把调用方的 `Route`、`ChatRequest`、嵌套 map、切片和 JSON 缓冲区视为只读。状态放在单次请求或解码器中。构造请求须保留调用方上下文，使用 `Route.UpstreamModel`，返回的每个 JSON 响应和流事件用 `ChatRequest.Model`。
- `Discover` 使用传入的 HTTP 客户端和上下文，及时关闭响应体，限制大小及分页。只有完整可信的目录才能标记 `Authoritative`，该标志影响未出现模型的缺失计数。单模型详情由可选的 `ModelDetailDiscoverer` 提供。凭据只进入目标协议需要的认证头，调试信息也要脱敏。
- [语义检查](../internal/app/adapter_semantics.go) 优先选择可忠实表达请求的路由。无法转换时返回语义错误，由执行器安排允许的兼容处理。只记录参数名和改动方式。禁止静默丢弃媒体、工具历史或签名数据。
- 工具调用保留 ID、名称、顺序和参数精度。流式工具参数按 choice 和工具索引顺序拼接。Anthropic 的整条流累计工具参数上限为 2 MiB。Gemini 原生函数参数要求完整对象，工具结果中的非对象保留为文本，签名和原生分段须按原顺序回放。停止原因要区分 `stop`、`length`、`content_filter` 和 `tool_calls`。例如 Anthropic 工具调用遇到 `max_tokens` 时仍返回 `length`。
- `Usage` 表示当前累计值，后续快照更新旧值。完整上游计数用 `real`。普通文本缺完整计数时按[原有分隔规则累计码点](../internal/app/text_retention.go)，估算用量并标为 `estimated`，无法确定的用量保留 `unknown`。缓存命中和写入已含在输入总量内。Anthropic 把普通输入与缓存读取、创建相加，Gemini 的输出含候选与思考 token。内部核算与下游是否请求展示用量分别处理。

## 流提交和错误

`StreamDecoder.Next` 每次返回规范化的 JSON 数据、文本增量、用量快照、`validOutput`、`done` 和错误。JSON 数据不含 SSE 的 `data:` 前缀。[执行器](../internal/app/upstream.go) 持有请求超时、候选路由、HTTP 写入、刷新和最终的下游 `[DONE]`。

1. `validOutput` 表示该事件可用于选定路由。仍有候选时，执行器可以暂存协议头及扩展帧，等待模型进展或可信的结束原因。单路由可提前提交这些帧。角色、用量、空增量、结束原因和签名本身均不计作首个输出 token。`StreamProgressReporter` 可同步报告隐藏推理等模型进展，供空闲超时使用。
2. OpenAI 首个有效输出之前的用量只保留最近一次有效计数，不立即转发或选路。若随后只有 `[DONE]`，诊断记录收到用量和终止标记，请求按 `upstream_incomplete_response` 失败。若随后出现有效输出，计数用于核算。客户端明确请求 `stream_options.include_usage=true` 时，在 `[DONE]` 前补一帧用量。若 choice 自带更新计数或上游已有尾部用量，直接使用这些计数，不再补发。官方 OpenAI 由网关代为请求的用量保持隐藏。
3. `done` 表示协议结束。`StreamEvidence` 分开记录各 choice 的结束原因、用量和上游终止标记。只有执行器能记录完成信息是否已转发。OpenAI 兼容流即使缺少明确的 `finish_reason` 也可接收 `[DONE]`，诊断仍保留不确定性。
4. 提交前可按原有路由策略切换，失败尝试的用量和帧不能串入下一次尝试。多模态合成流回退只适用于既有条件允许的未付费路由。**提交后禁止切换或重放**。上游中断时若下游仍可写，发送中断或超时事件，不补成功标记。

### OpenAI 兼容响应

流式解码分开判断**事件结构**和**整条流是否产生了结果**。是否允许传递一段元数据，不依赖其中的厂商字段名。

| 收到的事件 | 首个有效输出之前 | 首个有效输出之后，直到 `[DONE]` |
|---|---|---|
| 非空 `delta` 扩展，如思考签名和推理详情 | 和角色、工具 ID 等协议头一起保序处理，不计为输出 token | 按原顺序转发 |
| 其余没有实际输出的合法 JSON 对象 | 跳过，不选路，不刷新生成进度。若有有效用量则保留 | 按收到的顺序转发，保留扩展字段，不计为生成进度 |
| 正文、推理、实际工具调用、媒体数据或已识别的 `finish_reason` | 正常处理。一个事件如果同时包含输出和注解，完整保留该事件 | 正常处理 |
| 显式错误事件、无效 JSON、非对象事件、类型错误的 `choices` 或数组条目 | 立即报错，尚未提交时按已有策略处理备用线路 | 按输出中断处理，不重放、不补成功标记 |

- 事件必须是 JSON 对象。给出 `choices` 时必须是数组，数组中的每个条目必须是对象。缺少 `choices` 的独立元数据事件、空数组、没有 `delta` 的条目和过滤注解都可以出现。可选字段的陌生形态不能让同一事件里的有效文字丢失。
- 在首个结果前，`delta` 任一直接字段的值只要不是 `null`、空字符串、空数组或空对象，就保留相应事件。数字 0、布尔值 false、非空数组与非空对象也保留。这样可以传递下一轮工具调用需要的签名，无须事先知道扩展字段名。切换线路时丢弃失败尝试尚未发出的帧及用量。
- **空正文也可以正常结束。** 当 `finish_reason` 可由[结束原因映射](../internal/app/adapter_diagnostics.go)识别时，即使没有正文也保留结果。例如输出额度全部用于推理时，转发 `length` 以及客户端请求的真实用量。收到 `stop` 的空回答同样正常。仅有协议头、扩展、用量或未知结束原因，且没有实际输出就收到 `[DONE]`，仍为 `upstream_incomplete_response`。
- 识别到结束原因时即选定当前线路，继续读取尾部用量和 `[DONE]`。没有生成进展时，首次结束通知将首个输出的切换计时改为空闲计时。重复结束帧与注解不续期，不改变请求总时限。尾部超时、断流或报错会按中断处理，不再切备用线路。
- 收到真实计数时按本次上游尝试的读取顺序核算。即便之后刷新暂存的协议头失败，或结束帧与超时在下游发送前相遇，已知计数仍可用原线路价格核算。请求状态按实际交付结果记录。尚未发出响应时返回 HTTP 超时错误，已经发出保活心跳时在 SSE 中报告错误。
- `finish_reason` 与 `[DONE]` 的作用不同。收到结束原因后，仍然可以收到注解或用量。尾部的无内容事件不撤销已记录的完成信息。未收到 `[DONE]` 就读到 EOF 仍为 `upstream_missing_terminal`。只有对应帧成功写给客户端，才将完成信息标记为已转发。
- 转发时统一为客户端请求的模型名，网关代请的用量仍按上文规则隐藏。不能识别的用量不覆盖上一次有效计数。工具调用 ID 保留字符串或数字，函数参数保留字符串片段或完整 JSON 对象及其数值精度。仅有 ID 不算生成进度，函数名、非空参数片段或完整参数对象会计入进度。
- 非流式响应仍严格检查整个回答。没有可接受的 choice 时返回 `upstream_invalid_response`。上述流式兼容逻辑不改变客户端提交历史消息时的字段类型。

[计时回归](../internal/app/stream_event_signals_test.go)核对了内置解码器的每帧判断。暂存帧同时保留本帧的进展、推理和可见文字标志。计时以接收时刻为准，首个可见文字还要等相应帧写入并刷新成功。对顶层 `choices` 的大小写变体和其他解码器，计时仍从实际转发的数据提取。路由选择和空闲超时继续按各自的信号判断。

[分位置回归](../internal/app/openai_stream_positions_test.go)依次在第一段正文前、两段正文之间、末段正文后、结束原因后和用量后插入事件，核对完整文本、转发顺序、调用次数、用量、计时和完成状态。[无正文回归](../internal/app/openai_stream_finish_test.go)覆盖单线路与双线路、推理用量、前导扩展、延迟尾帧及断流。[其他契约用例](../internal/app/openai_stream_contract_test.go)覆盖超时、切换及提交后的错误处理。

`type: "error"` 即使没有 `error` 字段也按显式上游错误处理，不能触发多模态合成流回退。单独的 `error: null` 仍允许正常输出。

| 情况 | 内部诊断码或处理方式 |
|---|---|
| 请求语义无法表达 | `request_incompatible` |
| 上游显式错误对象或错误事件 | `upstream_provider_error`，优先于普通帧解析。只保留允许的错误码与脱敏后的管理诊断。 |
| JSON 无效或响应结构不符 | `upstream_invalid_json`、`upstream_invalid_response` |
| SSE 单事件超过 2 MiB | `upstream_event_too_large` |
| OpenAI 或 Anthropic 在终止标记前 EOF | `upstream_missing_terminal` |
| 尚无有效事件就终止，或 Gemini 候选未结束 | `upstream_incomplete_response` |

[错误分类](../internal/app/request_diagnostics.go) 在清理上下文前进行。对外错误消息使用固定的安全描述，禁止把上游原始错误、正文、凭据或工具参数拼入公开错误。

## 接入新协议

1. 在 [models.go](../internal/app/models.go) 定义唯一的规范小写协议名，按 `Adapter` 实现目录、请求、非流式响应和流式解码。为解码器提供进展回调及有界的诊断快照，明确成功终态、提前 EOF、显式错误和资源上限。
2. 在 `builtinProtocols` 增加协议名与构造函数，并确认探测优先级。核对 `validateProviderInput` 的提示、[SQLite 协议约束](../internal/app/schema.go) 和已有数据库迁移，以及控制台的协议类型、归一化与选项。旧库的 `CHECK` 约束不会随 Go 清单自动更新。
3. 逐项核对能力发现、路由筛选、计价与用量映射、请求语义、授权和重试。`degradeAdapterRequest` 单独限定可降级的协议，评审可丢弃字段后再决定是否加入。
4. 为[共享测试](../internal/app/adapter_contract_test.go) 增加原生 `adapterFixtures` 样例，更新探测顺序预期。测试逐项遍历清单，覆盖认证、上下文取消、请求不变性、模型映射、工具参数拼接、计数、终态、截断及错误脱敏。另写协议特有的分页、媒体、推理和异常帧用例，并参考 [OpenAI 回环测试](../internal/app/openai_stream_contract_test.go) 验证提交前切换和提交后中断。

在本机 Linux 或 WSL 仓库根目录运行以下定向检查。使用的 HTTP 服务仅监听测试回环地址，目录样例由进程内模拟客户端返回。完整验收步骤见 [开发说明](development.md)。

```bash
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=1
go test -buildvcs=false ./internal/app -run '^Test(Builtin(Adapter|Registry)Contract|OpenAI(Stream|Response)Contract.*)$' -count=1
```

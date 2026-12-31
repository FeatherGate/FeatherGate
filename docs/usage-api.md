# 使用统计接口与本地样例

`GET /admin/api/usage` 需要管理会话。实现见 [adminUsage](../internal/app/admin_misc.go)、[查询与聚合](../internal/app/usage_analytics.go) 和 [计价](../internal/app/pricing.go)。[接口测试](../internal/app/usage_contract_test.go) 在进程内走管理路由、会话验证和 JSON 序列化。只使用临时 SQLite 库与合成请求记录。

## 如何用合成数据核对页面

在 Linux 或 WSL 下，从源码根目录执行。常规测试不导出文件。显式设置下面的环境变量后，会在已忽略的 `build/usage/` 生成或更新下表五个文件。

```bash
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=1
GATEWAY_USAGE_FIXTURE_DIR="$PWD/build/usage" go test -buildvcs=false -count=1 -run '^TestUsageHTTP' ./internal/app
```

在同一目录用 Node.js 执行 `node tools/check-usage-fixtures.mjs`。工具使用 `mixed.json` 和 `empty.json` 核对 [前端手工样例](../frontend/e2e/usage.fixture.mjs) 的字段、默认查询、时间点和空值。演示数值、桶数和筛选后的聚合结果由各自场景决定。Go 接口断言覆盖五组数据。

| 文件 | 控制台地址片段 | 可核对的结果 |
|---|---|---|
| `empty.json` | `#/usage` | 无记录，表格为空，30 个日桶保留，费用和成功率为 `null` |
| `mixed.json` | `#/usage` | 6 次请求，3 成功、1 失败、1 进行中、1 中断。成功率 60%，费用 $0.465，缓存节省 $0.54。有上期数据、免费路线和流式耗时 |
| `unpriced.json` | `#/usage?f.model=unpriced` | 1 次按量计费路线上的成功请求，用量为估算，费用未知 |
| `running.json` | `#/usage?f.outcome=running` | 仅有 1 次进行中请求，成功率和耗时分位数为 `null` |
| `truncated.json` | `#/usage?group=model` | 501 个模型，表中 500 行，汇总、图表和模型选项覆盖 501 个 |

回放时使用前端测试的 `NOW`（`2026-12-20T10:30:00.000Z`）和默认 30 天。浏览器访问 `GET /admin/api/usage`，回环模拟器会去掉 `/admin/api` 前缀。每份文件是一条固定查询的完整响应。在 `frontend/e2e/` 的测试模块内可按下面方式读取样例，按表中地址打开页面。

```js
import { readFile } from 'node:fs/promises'
const body = JSON.parse(await readFile(new URL('../../build/usage/mixed.json', import.meta.url), 'utf8'))
const routes = { 'GET /usage': () => ({ body }) }
```

把 `routes` 传给 `withConsole`。如果要切换筛选，按查询选择匹配的样例。不要把整批输出、数据库或会话写入 Git。

## 查询与时间

- `timezone` 指定报表时区，支持 IANA 名称（如 `Asia/Tokyo`）、`UTC` 和固定偏移（如 `%2B05:45`）。无效或重复值返回 400。响应用 `range.timezone` 标明实际时区。只影响本次报表，不改变其他用户、额度和定时任务。
- 时间参数 `from`、`to` 使用 RFC 3339，要求 `from < to`。默认从报表日历 29 天前的零点到现在。显式传入时区时，正常查询保留原始边界。控制台选择“全部”会传入起止时间和 `all_time=true`，允许跳过首条请求前的空白日。单独传这个标记不会把默认 30 天扩展到全部历史。
- 为兼容旧调用，不传 `timezone` 时仍按上海时间，并沿用原有按库中首条请求所在日调整起点的行为。以响应 `range` 为准。Go 会省去尾部的零，例如 `.000Z` 会输出为 `Z`。按时间点比较。
- `bucket=auto` 在跨度不超过 48 小时时按小时，不超过 180 天时按天，更长按周。也可指定 `hour`、`day`、`week`。桶起点使用所选时区。按天或周汇总时使用本地日历边界，周一为周起点。按小时汇总时区分夏令时回拨的两个同名小时。通常最多 1500 桶。前一期长度与本期相同，`previous_to` 等于本期起点。
- `group` 默认 `route`。可选不同的 `group2` 和图表拆分维度 `split`。`top` 默认 6，可取 1 到 12。接口省略 `metric` 时按 `requests` 排名，现有控制台显式传 `cost`。非法分组、时间或粒度等返回 HTTP 400 和 `invalid_usage_query`。
- 可按 `key`、`model`、`route`、`provider`、`source`、`cost_type`、`outcome`、`endpoint`、`delivery`、`stream_outcome`、`effort`、`failure_kind` 分组、拆分或筛选。页面地址中的 `f.model` 对应 API 参数 `model`，多个筛选取交集。每个筛选只发送一次。
- 新控制台请求 `/usage` 及其跳转到 `/requests` 的链接均使用 `end_exclusive=true`，按请求开始时刻采用 `[from, to)`。例如查询 12 月 20 日，把上界设为 21 日零点，该毫秒属于下一天。上一期为 `[previous_from, from)`。数据库精度为毫秒，比较时把半开区间的两个边界向上取到最近的可表示毫秒。
- 旧客户端省略 `end_exclusive` 或传 `false` 时仍包含结束毫秒。若它恰在分桶边界，会单独落入末桶。兼容旧版已经允许的 1500 个完整桶加一个结束瞬间。参数只可出现一次，非法值返回 400。

## 名称与导出

统计和日志都支持可选的 `distinct_names=true`。省略或传 `false` 时，旧的 `__none__` 筛选仍同时匹配名称缺失和确实取了这个名字的记录。参数只允许一个布尔值。新控制台请求统计时开启，在进入日志或分享视图时按需携带该标记。旧书签中已选的 `__none__` 筛选继续按合并口径显示，移除最后一项此类筛选后才切换到新口径。

开启后，仅对 Route 别名和 Provider 名称使用以下规则，覆盖选项、分组、图表、`routes` 的键、查询筛选和上一期对比。数据库、配置、日志原文、模型和 Key 的字面名称不变。

| 原始名称 | 查询值或统计分组键 | 中文显示示例 |
|---|---|---|
| 未记录 | `__none__` | 无 Route 或无 Provider |
| `__none__` | `~__none__` | `__none__` |
| `~__none__` | `~~__none__` | `~__none__` |
| `~regular` | `~regular` | `~regular` |

即仅在去除开头所有 `~` 后恰好等于 `__none__` 的真实名称前多加一个 `~`。例如 `/admin/api/requests?distinct_names=true&route_alias=~__none__` 只查询名为 `__none__` 的 Route。

统计 CSV 使用界面的分组显示名称和当前语言。分组名称若以英文单引号、制表符、换行、回车开头，或去除前导空白后以 `=`、`+`、`-`、`@` 或对应全角符号开头，导出时会前置一个英文单引号作为文本提示。指标数值保持不变。程序读取精确的原始名称时应使用接口。

## 从统计明细进入请求日志

点击某一行的「查看」时，传递的是服务端已经返回的 `range.from`、`range.to`，以及页面筛选、该行分组和次分组的交集。链接保留时间点精度和偏移量，单独移除一个条件不提交其他草稿。查询结果按开始时间倒序，同毫秒按请求 ID 倒序。先筛选再统计和分页，同一响应的记录及总数共用只读快照。

| 统计维度 | `GET /admin/api/requests` 查询参数 | 规则 |
|---|---|---|
| `key`、`route`、`provider` | `key_name`、`route_alias`、`provider_name` | 使用请求发生时的名称，支持已改名或被删除的历史记录。Route、Provider 缺失时用 `__none__`。按当前资源 ID 筛选仍可单独使用 |
| `outcome` | `outcome` | `success` 严格完成，`failure` 已终止且有失败原因，`running` 尚在处理，`interrupted` 未完成且处理进程已结束。原 `success=false` 仍包含后三类 |
| `cost_type` | `cost_type` | 按当前关联的 Route 分类，无关联为 `none`。已记账费用保持历史值 |
| `endpoint`、`delivery`、`stream_outcome` | 同名 | 按请求遥测记录分类，缺省分别为 `unknown`、`unknown`、`none`。历史详情可根据尝试记录推断展示响应方式，不改变筛选分类 |
| `effort`、`failure_kind` | 同名 | 按生效的推理强度和统一的失败分类规则匹配 |
| `model`、`source` | 同名 | 按请求模型和来源精确匹配 |

例如 `/admin/api/requests?outcome=failure&cost_type=paid&effort=high&delivery=native_stream`。不同页面发起的是不同查询，期间请求完成或配置变化时总数可自然变化。日志的时间、资源 ID、HTTP 状态和布尔筛选填写错误时返回 400，避免悄悄扩大查询。

## 网关概览

`GET /admin/api/dashboard` 的 `running` 包含跨午夜请求，`today_running` 只计今天发起的请求。`today_finished` 为今日总数扣除今日进行中，`today_successes` 与 `today_incomplete` 之和等于已结束数。无已结束记录时 `today_success_rate` 为 null。网关重启前遗留的中断请求计入未完整结束。

概览同样接受 `timezone`，省略时默认上海，响应顶层 `timezone` 标明生效时区。近七天覆盖该时区今天及之前六个自然日，空日补零。模型组排行榜最多返回 20 项，占比分母 `group_total` 包含榜外调用，限仍能关联到现有组的请求。直接请求 Route 以及已删除组的失联记录不计入分母。

## 哪些字段缺省，哪些返回空值

| 字段 | 当前语义 |
|---|---|
| `previous` 和 `rows[].previous` | 顶层总有上期指标对象。按相同筛选在上期找到相同分组才返回行级 `previous`，双分组要求两项都匹配。未指定第二维时行中省略 `group2` |
| `options` 和 `routes` | 选项基于本期筛选前的全部请求，各维度空值为 `[]`。只有 `key`、`route`、`provider` 的选项在日志中有正 ID 时才携带 `id`，否则省略。`routes` 按别名列出当前路线和价格，可能与历史快照不同 |
| `rows_truncated` | 超过 500 个分组才为 `true`。表格和 CSV 仅包含已返回的前 500 行，导出按钮会标明范围。无拆分时图表组为 `__all__`，有拆分且无记录时 `groups` 为 `[]`，超过 `top` 才合并到 `__other__` |
| `series.groups[].other` | 仅当 `value` 为 `__other__` 时返回。`true` 表示合并的其余分组，不能下钻。`false` 表示同名的真实值，可以按原名筛选。遇到缺少此字段的旧响应，控制台仍把 `__other__` 视为合并项 |
| `success_rate` | `successes / (requests - running)`。中断计入分母。分母为零时返回 `null` |
| `cost_nano` | 累加已记录费用，单位为十亿分之一美元。没有已知价格的记录时返回 `null`，免费请求有明确的 `0`。有部分请求未计价时同时看 `unpriced_successes` |
| `priced_requests` 和 `paid_requests` | 前者统计已记录费用的请求，含免费。后者按当前路线的 `paid` 类型计数，即使费用未知也可计入 |
| `savings_nano` 和 `cost_breakdown` | 同时为 `null` 或同时有值。已知费用、当前按量计费、用量非估算且能按当前价格重算时才拆分。需要完整输入输出或音频时长及对应价格。节省额可以是 `0`，分项总和不保证等于历史费用 |
| `duration_*_ms` | 成功和失败请求都采样，包括 0 毫秒。进行中和中断不采样。没有样本时分位数为 `null` |
| `ttft_*_ms`、`first_event_*_ms`、`first_text_*_ms` | 按各自实测样本独立取最近秩分位数，没有样本时返回 `null`，对应的 `*_samples` 为 0。总耗时和 TTFT 有 p50、p95、p99，首事件和首文字有 p50、p95 |

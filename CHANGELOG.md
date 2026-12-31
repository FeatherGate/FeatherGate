# 变更记录 · Changelog

## v0.1.1 · 2026-12-31

### 请求日志与统计

- 请求日志默认显示单次费用，有重试时在结果下方显示次数。点 **显示列** 可单独列出重试次数、首文字耗时等。浏览器会记住选择，计价规则不变。
- 概览和使用统计按所选时区划分日期，图表可区分夏令时回拨时重复的小时。每日额度重置和定时任务仍按上海时间执行。
- 自定义日期范围包含结束日，最晚统计到查询时刻。跳转到日志时保留原时间范围，CSV 文件名也使用所选时区的日期。
- 中文界面的时区列表改用中文地名。表单合并了重复提示，保留计价和权限等说明。

### Request logs and reports

- Request logs now show a cost column by default. Retry counts appear under the result. Open **Columns** to show retries separately or add fields such as time to first text. Your browser remembers your selection. Pricing rules are unchanged.
- The dashboard and usage reports group requests by date in the selected time zone. Charts distinguish repeated hours when clocks move back. Daily quota resets and scheduled jobs still follow Shanghai time.
- Custom date ranges include the end date. If you select today or a later date, the report runs through the current time. Links to logs preserve the time range. CSV filenames use dates in the selected zone.
- The time zone picker shows Chinese place names in the Chinese interface. Forms combine repeated hints and keep guidance on pricing and permissions.

## v0.1.0 · 2026-12-29

### 功能与部署

- FeatherGate 将中英文控制台嵌入 Go 程序，使用 SQLite 存储数据。可通过 Docker Compose 或 Linux 二进制[部署](docs/deploy.md)。
- Chat Completions 支持 OpenAI 兼容、Anthropic 和 Gemini 上游。模型组可在开始输出前遇到可重试错误时切换线路。请求日志记录每次尝试。
- 从概览进入故障线路或供应商，查看并确认告警。模型目录验证默认开启，可能收费的纯文本验证默认关闭。两者共用次数上限，验证用量与业务统计分开显示。
- 首次安装在空库运行一次 `init`。默认用户名为 `admin`，终端会显示随机生成的 `temporary_password`。登录后请立即修改密码。

### 升级兼容性

- 升级前请备份数据库。保留现有账号、数据路径和 `GATEWAY_*` 变量名，沿用原来的启动方式，无需再次运行 `init`。
- 旧版 `GATEWAY_CHAT_*` 的五个请求准入参数只会触发迁移提示。请在控制台设置[内存上限](docs/performance.md)。

### Features and installation

- FeatherGate embeds a Chinese and English console in the Go binary and stores data in SQLite. [Deploy with Docker Compose or a Linux binary](docs/deploy.en.md).
- Chat Completions supports OpenAI-compatible, Anthropic and Gemini upstreams. Model groups can switch routes on retryable errors before output starts. Request logs record each attempt.
- Open the affected route or provider from a dashboard alert and acknowledge the incident. Catalog checks are on by default. Optional text checks may incur charges and are off by default. Both share limits and report usage separately from client requests.
- On a fresh install, run `init` once on an empty database. Sign in with the default username `admin` and the random `temporary_password` printed in the terminal. Change the password immediately.

### Upgrading

- Back up the database first. Keep existing accounts, data paths, `GATEWAY_*` variable names and startup commands. Skip `init` on upgrades.
- The five legacy `GATEWAY_CHAT_*` admission settings now only trigger a migration warning. Set the [memory limit](docs/performance.md) in the console.

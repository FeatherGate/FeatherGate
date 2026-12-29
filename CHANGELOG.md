# 变更记录 · Changelog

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

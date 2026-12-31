<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/brand/feathergate-dark.svg">
  <img src="assets/brand/feathergate.svg" alt="FeatherGate" width="360">
</picture>

简体中文 · [English](README.en.md)　｜　[下载 v0.1.1](https://github.com/FeatherGate/FeatherGate/releases/tag/v0.1.1) · [快速开始](#快速开始) · [控制台](#控制台) · [性能实测](#性能实测) · [部署与升级](docs/deploy.md)

**FeatherGate 是轻量的自托管 AI 网关。** 给应用一个固定入口，在自己的服务器上管理模型、线路和密钥。

把多家供应商的线路放进一个模型组，例如 `general-chat`。以后添加备用线路或调整优先级，客户端仍用原来的地址、模型名和密钥。

- **一份程序就能运行。** Go 二进制内嵌中英文 Web 控制台，数据存入 SQLite。内存紧张时，网关会让新请求短暂排队。
- **一个接口接入多家模型。** 用 Chat Completions 调用 OpenAI 兼容、Anthropic 和 Gemini 上游，支持流式输出和工具调用。
- **出错时知道发生了什么。** Chat 在输出前遇到可重试错误时可以换线。请求日志保留每次尝试、失败原因、首段耗时和最终线路。
- **发现异常线路。** 从概览跳到出错的线路或供应商，确认告警后只在故障再次发生时提醒。自动检查有次数上限，可能收费的文本验证默认关闭。
- **按应用分配用量。** 每个 Key 可独立限制模型、每分钟和每日请求数。从费用或 Token 统计可直接跳到对应请求。

## 快速开始

在源码根目录使用 Docker Compose。默认只开放本机的 80 和 443 端口。部署到服务器时，先按[自有域名配置](docs/deploy.md#docker-compose)填写两个域名。也可以直接[运行 Linux 二进制](docs/deploy.md#linux-二进制)。

```bash
docker compose build &&
  docker compose run --rm gateway init &&
  docker compose up -d
```

首次安装只运行一次 `init`。保存终端显示的 `temporary_password`。以后启动只需 `docker compose up -d`。

本机运行时，导出 Caddy 的公开根证书，在浏览器中信任这份由自己生成的证书。使用公网域名和受信任证书时跳过这一步。

```bash
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$HOME/gateway-local.crt"
```

打开 [控制台](https://localhost)，用 `admin` 和初始密码登录，在 **设置 → 账号设置** 修改密码。自有域名部署请打开你的控制台域名。

### 发出第一条请求

1. 在 **Providers** 添加供应商，填写协议、上游地址和上游 API Key。同步模型或手动添加一个支持文本对话的模型。
2. 点模型旁的 **启用**，把线路别名填为 `chat`，勾选 **立即公开直连**，创建 Route。公开直连允许授权的 Key 按别名调用，仍需鉴权。
3. 在 **API Keys** 生成允许访问 `chat` 的下游密钥，立即复制。客户端使用这把密钥，上游密钥只留在网关。

在 Bash 里运行下面的示例，按提示粘贴下游密钥。使用自有域名时把地址换成 `https://api.example.com/v1`（替换为自己的域名），并移除 `--cacert` 及其文件名。

```bash
export GATEWAY_BASE_URL=https://127.0.0.1/v1
read -rsp 'Gateway API Key ' GATEWAY_KEY && echo
curl --fail-with-body --cacert "$HOME/gateway-local.crt" "$GATEWAY_BASE_URL/chat/completions" \
  -H @- -H "Content-Type: application/json" \
  -d '{"model":"chat","messages":[{"role":"user","content":"Hello!"}]}' \
  <<<"Authorization: Bearer $GATEWAY_KEY"
```

收到回答后，打开 **请求日志** 查看这次调用。要增加备用线路，在 **Model Groups** 创建模型组，按优先顺序加入多条 Route，授权 Key 访问该组，再把请求里的模型名改成组名。

<details>
<summary>使用 OpenAI Python SDK</summary>

安装 `openai` 包，把下面的代码存为 `example.py`。在刚才的 Bash 终端执行 `export GATEWAY_KEY`。本机证书使用 `SSL_CERT_FILE="$HOME/gateway-local.crt" python3 example.py`，公网受信任证书使用 `python3 example.py`。

```python
import os
from openai import OpenAI

client = OpenAI(
    base_url=os.environ["GATEWAY_BASE_URL"],
    api_key=os.environ["GATEWAY_KEY"],
)
reply = client.chat.completions.create(
    model="chat",
    messages=[{"role": "user", "content": "Hello!"}],
)
print(reply.choices[0].message.content)
```

</details>

支持自定义 Base URL 的客户端也可以使用同一组地址、下游 Key 和模型名。使用原生 `/v1/responses` 的客户端需要支持 Responses 的 OpenAI 兼容上游。该接口保留原生工具和上下文，独立于 Chat 的跨协议转换与换线逻辑。

## 控制台

请求日志默认显示每次调用的费用。点 **显示列**，可以加上首文字耗时、生成速度，或将重试次数单独列出。概览和使用统计按你选择的时区划分日期，从统计跳到日志时会保留同一时间范围。

以下截图使用合成数据。下排两张图展示同一次调用。首选线路返回 429 后，网关切换到 `orbit-mini` 并成功返回，日志显示重试 1 次。

| 今日流量与最近七天趋势 | 按线路拆分费用 |
| --- | --- |
| [![Dashboard 请求与模型分布](docs/screenshots/dashboard.png)](docs/screenshots/dashboard.png) | [![使用统计和费用构成](docs/screenshots/usage.png)](docs/screenshots/usage.png) |
| **查看单次请求的费用与耗时** | **在 Playground 验证备用线路** |
| [![请求日志中的费用和重试次数](docs/screenshots/requests.png)](docs/screenshots/requests.png) | [![Playground 中模型组切换后的响应](docs/screenshots/playground.png)](docs/screenshots/playground.png) |

## 性能实测

| Linux 二进制 | 空闲内存 | 串行 JSON 额外耗时 | 4 客户端 JSON 吞吐 |
| ---: | ---: | ---: | ---: |
| **12.39 MiB** | **14.00 MiB** | **约 0.85 ms** | **1,431 请求/秒** |

以上沿用 v0.1.0 发布时的测试结果，取 Linux amd64 本机五轮实测的中位数。额外耗时为经过网关与直连模拟上游的响应耗时中位数之差。测试使用短请求和即时回复，不含公网、TLS 和模型推理。[查看流式首段耗时、故障切换与复测命令](docs/benchmarks.md)。

[部署、备份与恢复](docs/deploy.md) · [配置内存](docs/performance.md) · [开发与测试](docs/development.md) · [添加上游协议](docs/adapter-contract.md) · [贡献](CONTRIBUTING.md) · [报告安全问题](SECURITY.md) · [更新记录](CHANGELOG.md) · [第三方声明](THIRD_PARTY_NOTICES.md) · [MIT 许可证](LICENSE)

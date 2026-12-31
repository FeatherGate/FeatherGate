<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/brand/feathergate-dark.svg">
  <img src="assets/brand/feathergate.svg" alt="FeatherGate" width="360">
</picture>

[简体中文](README.md) · English　｜　[Download v0.1.1](https://github.com/FeatherGate/FeatherGate/releases/tag/v0.1.1) · [Quick start](#quick-start) · [Console](#console) · [Benchmarks](#benchmarks) · [Deployment and upgrades](docs/deploy.en.md)

**FeatherGate is a lightweight, self-hosted AI gateway.** Give your apps one endpoint and manage providers, routes and keys on your own server.

Point a client at a model group named `general-chat`. Start with a single provider, add a fallback, or change the order later. The application keeps the same base URL, model name and key.

- **Run one binary.** The Go server includes a bilingual web console and stores data in SQLite. The gateway briefly queues new work when memory is tight.
- **Use one Chat API.** Send OpenAI Chat Completions requests to OpenAI-compatible, Anthropic and Gemini providers, with streaming and tool calls.
- **See why a request switched routes.** Chat can retry eligible failures before output begins. Inspect each attempt, time to first output, the error and the route that finished the request.
- **Find a failing route.** Open the affected route or provider directly from the dashboard. Acknowledge an alert to hide it until the problem recurs. Automatic checks have a shared budget. Billable text checks are off by default.
- **Control usage per application.** Set model access, requests per minute and daily request limits per key. Jump from a cost or token breakdown to the underlying requests.

## Quick start

Run Docker Compose from the source root. By default only the local machine can reach ports 80 and 443. For a public server, [set your two hostnames first](docs/deploy.en.md#docker-compose). You can also [run the Linux binary](docs/deploy.en.md#linux-binary).

```bash
docker compose build &&
  docker compose run --rm gateway init &&
  docker compose up -d
```

Run `init` only on first install. Save the `temporary_password` printed in your terminal. For subsequent starts use `docker compose up -d`.

For local use, export the public root certificate of your Caddy instance and trust it in your browser. Skip this for a publicly trusted domain.

```bash
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$HOME/gateway-local.crt"
```

Open the [local console](https://localhost) or your console domain. Sign in as `admin` with the temporary password and change it in **Settings**.

### Send your first request

1. In **Providers**, add a provider with its protocol, upstream base URL and API key. Sync its models or add a text model manually.
2. Choose **Enable** beside the model. Set the route alias to `chat`, select **Allow public direct access now** and create the route. Authorized keys can now use the alias directly. Authentication is still required.
3. In **API Keys**, generate a gateway key with access to `chat`. Copy it immediately. Give this key to your client and keep the upstream credential on the gateway.

Run this example in Bash and paste the gateway key at the prompt. For a public deployment, replace the base URL with `https://api.example.com/v1` using your own domain and remove `--cacert` and its filename.

```bash
export GATEWAY_BASE_URL=https://127.0.0.1/v1
read -rsp 'Gateway API Key ' GATEWAY_KEY && echo
curl --fail-with-body --cacert "$HOME/gateway-local.crt" "$GATEWAY_BASE_URL/chat/completions" \
  -H @- -H "Content-Type: application/json" \
  -d '{"model":"chat","messages":[{"role":"user","content":"Hello!"}]}' \
  <<<"Authorization: Bearer $GATEWAY_KEY"
```

Look up the call in **Request Logs**. To add a fallback, create a group in **Model Groups**, add routes in priority order, grant the key access to the group and use its name as the model.

<details>
<summary>Use the OpenAI Python SDK</summary>

Install `openai`, save the code as `example.py` and run `export GATEWAY_KEY` in the same Bash session. Use `SSL_CERT_FILE="$HOME/gateway-local.crt" python3 example.py` for the local CA or `python3 example.py` for a publicly trusted certificate.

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

Other clients with a configurable base URL can use the same URL, gateway key and model. Clients that use native `/v1/responses` need an OpenAI-compatible upstream that supports Responses. That endpoint preserves native tools and context and runs independently of Chat conversion and fallback.

## Console

Request logs show the cost of each call by default. Open **Columns** to add time to first text, tokens per second or a separate retry count. The dashboard and usage reports group requests by date in your selected time zone. Opening the logs from a report preserves the same time range.

These screenshots use synthetic data. The bottom row shows the same request in both views. The first route returned 429, the gateway switched to `orbit-mini`, and the request succeeded after one retry.

| Today's traffic and seven-day trends | Cost by route |
| --- | --- |
| [![Dashboard with request volume and model mix](docs/screenshots/dashboard-en.png)](docs/screenshots/dashboard-en.png) | [![Usage and cost breakdown](docs/screenshots/usage-en.png)](docs/screenshots/usage-en.png) |
| **Check the cost and timing of a request** | **Test a fallback in Playground** |
| [![Request logs showing costs and retry counts](docs/screenshots/requests-en.png)](docs/screenshots/requests-en.png) | [![Playground response after switching routes](docs/screenshots/playground-en.png)](docs/screenshots/playground-en.png) |

## Benchmarks

| Linux binary | Idle RSS | Added latency, serial JSON | JSON throughput, 4 clients |
| ---: | ---: | ---: | ---: |
| **12.39 MiB** | **14.00 MiB** | **~0.85 ms** | **1,431 requests/s** |

These figures come from the v0.1.0 release benchmarks and show medians from five runs on Linux amd64. Added latency compares median response times through the gateway and directly to the mock. Short requests received immediate replies over loopback HTTP, excluding WAN, TLS and inference. [Streaming, fallback and reproduction steps](docs/benchmarks.md).

[Deployment, backup and restore](docs/deploy.en.md) · [Memory settings](docs/chat-resource-policy.md) · [Development and tests (中文)](docs/development.md) · [Adding a provider protocol (中文)](docs/adapter-contract.md) · [Contributing](CONTRIBUTING.md) · [Security](SECURITY.md) · [Changelog](CHANGELOG.md) · [Third-party notices](THIRD_PARTY_NOTICES.md) · [MIT license](LICENSE)

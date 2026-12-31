# 部署与维护

[项目首页](../README.md) · [English](deploy.en.md)

从源码根目录操作。网关按主机名区分控制台和 API。两者共用一个进程和一份 SQLite 数据库。选一种部署方式即可。

> **已有实例升级**　沿用原部署的 `GATEWAY_DB`、环境文件和进程用户。原程序如果安装为 `gateway`，新二进制也可沿用该文件名。不要重新运行 `init`。原来使用 Compose 的实例即使换了项目目录，也要显式沿用原 Compose 项目名和数据卷。见[升级与恢复](#升级与恢复)。

## Docker Compose

使用带有 `docker compose` 的 Docker。请使用支持依赖服务重启的新版 Compose（本地验收使用 v5.1.4）。默认只在本机发布 80 和 443 端口，由 Caddy 处理 HTTPS。网关的 8080 端口只在容器内的回环地址监听。

**用自己的域名**时，把两个域名解析到服务器，确保 80 和 443 端口可用，在项目根目录的 `.env` 里填写以下三项。把示例换成自己的小写域名，省略协议、路径和端口。Caddy 会申请和续期证书。仅在本机体验时跳过这一步。

```dotenv
GATEWAY_ADMIN_HOST=console.example.com
GATEWAY_API_HOST=api.example.com
GATEWAY_BIND=0.0.0.0
```

```bash
docker compose build &&
  docker compose run --rm gateway init &&
  docker compose up -d
```

`init` 只在空库执行一次。妥善保存终端显示的随机密码，使用 `admin` 登录后到 **设置 → 账号设置** 修改账号和密码。以后启动只需 `docker compose up -d`。遗忘密码时运行 `docker compose exec gateway /feathergate admin reset-password`，原有管理会话会失效。

| 对象 | 本机默认值 | 自有域名示例 |
|---|---|---|
| 控制台 | `https://localhost` | `https://console.example.com` |
| 客户端 Base URL | `https://127.0.0.1/v1` | `https://api.example.com/v1` |

**本机证书**由这次安装的 Caddy 本地 CA 签发。导出它的公开根证书，按浏览器的方式信任这份证书。只信任自己创建的实例。命令行可只为单次调用指定证书。下例收到 HTTP 401 即可确认已连上需要密钥的 API。

```bash
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$HOME/gateway-local.crt"
curl --cacert "$HOME/gateway-local.crt" -i https://127.0.0.1/v1/models
```

## Linux 二进制

预编译包需要 glibc 2.34 或更高版本。运行 `uname -m` 查看架构，`x86_64` 选 `amd64`，`aarch64` 选 `arm64`。

从 [GitHub Releases](https://github.com/FeatherGate/FeatherGate/releases/tag/v0.1.1) 下载对应系统架构的压缩包和 `SHA256SUMS`，放在同一个空目录中。运行 `sha256sum --ignore-missing -c SHA256SUMS`，确认已下载的文件显示 `OK` 后解压，进入解压出的目录。使用预编译包时跳过下面第一行。

自行编译需要 Go 1.26 或更高版本、GCC、libc 开发文件、Bash 和 Python 3。仓库自带编译好的控制台。新安装示例将数据放在用户目录。

```bash
bash scripts/compile-linux.sh . build/feathergate
export GATEWAY_DB="$HOME/.local/share/feathergate/gateway.db"
export GATEWAY_ADMIN_HOST=localhost GATEWAY_API_HOST=127.0.0.1
./build/feathergate init
./build/feathergate serve
```

在第二个终端从项目根目录运行 `caddy run --config deploy/Caddyfile`，需要 Caddy 2 和绑定 80、443 端口的权限。它将请求转给默认监听的 `127.0.0.1:8080`。本机浏览器需信任该 Caddy 实例的本地 CA。使用公网域名时，向两个进程都传入上面的三个环境变量，二进制不会自动读取 `.env`。

已有反向代理时，用它代替 Caddy。让两个 HTTPS 站点保留原始 Host，关闭流式响应缓冲，覆盖来自客户端的 `CF-Connecting-IP`，并禁止外部访问 `/health`。控制台使用标准 HTTPS 端口，写入请求会核对来源。可在服务器上用 `curl http://127.0.0.1:8080/health` 检查进程。

新程序使用 `cmd/feathergate` 构建。兼容入口 `cmd/gateway` 运行相同实现。构建脚本未指定目标时保留原来的 `build/gateway`，镜像内 `/gateway` 是 `/feathergate` 的兼容链接。独立程序没有设置 `GATEWAY_DB` 时仍使用原默认路径 `/opt/ai-gateway/data/gateway.db`。新安装示例显式指定了用户数据目录。

## 升级与恢复

Compose 把数据库存入 `gateway-data` 命名卷。保留同一 Compose 项目名和挂载卷，勿用 `down -v`。先备份，再替换源码、重新构建。备份命令使用新旧镜像都支持的 `/gateway`。每次备份使用新文件名，上游 API Key 以明文保存在 SQLite 中，数据库和备份都含凭据与会话。请限制数据目录及备份的读取权限。

```bash
snapshot="gateway-$(date +%Y%m%d-%H%M%S).db"
docker compose exec -T gateway /gateway backup "/data/$snapshot" &&
  docker compose cp "gateway:/data/$snapshot" "$HOME/$snapshot"
```

确认备份成功，再替换为新版本的源码并重建。

```bash
docker compose up -d --build --force-recreate
```

**需要回滚时**，停服后切回与备份匹配的代码和镜像。在同一命名卷中使用上面的文件名恢复。另开终端时先把 `snapshot` 设为实际备份文件名。

恢复会替换数据库。账号、密码、会话和 Key 都回到备份时的状态，备份后的写入不会保留。重新开放公网访问前，复核此后撤销过的 Key 和会话，必要时轮换 Key 并重置管理员密码。

```bash
docker compose stop
# 切回备份时使用的源码
docker compose build gateway &&
  docker compose run --rm --no-deps gateway restore "/data/$snapshot" &&
  GATEWAY_BIND=127.0.0.1 docker compose up -d --force-recreate --no-build
```

恢复后先只监听本机。保留原控制台域名，在本机将它解析到 `127.0.0.1` 后登录复核。确认凭据无误后，需要对外提供服务的实例再运行 `docker compose up -d --force-recreate`，恢复原有的端口绑定。

二进制部署时，先按上例设置一个新的备份文件名 `snapshot`。沿用服务的 `GATEWAY_DB` 和运行用户，用现有程序备份，例如 `./build/gateway backup "$HOME/$snapshot"`。停服后再换程序，恢复时使用与快照匹配的旧程序，例如 `./build/gateway restore "$HOME/$snapshot"`。以上两条命令中的 `./build/gateway` 均需替换为实际程序路径。

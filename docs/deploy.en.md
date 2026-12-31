# Deployment and maintenance

[Project home](../README.en.md) · [简体中文](deploy.md)

Run commands from the source root. The console and API use two hostnames, one process and a single SQLite database. Pick either installation method.

> **Existing installations**　Keep the original `GATEWAY_DB`, environment file and service user. A binary installed as `gateway` can keep that filename. Skip `init`. When changing directories, explicitly keep the existing Compose project name and volumes. See [Upgrade and restore](#upgrade-and-restore).

## Docker Compose

Use Docker with a recent `docker compose` supporting dependency restarts (tested with v5.1.4). By default only the local machine can reach the published ports 80 and 443. Caddy handles HTTPS. The gateway listens on port 8080 on the container loopback interface.

**For a server with public DNS**, point two names at the server and make ports 80 and 443 available. Put these settings in `.env` at the project root, replacing the example names with lowercase hostnames without a scheme, path or port. Caddy obtains and renews certificates. Skip this step for a local install.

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

Run `init` once on an empty database. Save the random password printed in your terminal. Sign in as `admin` and change your credentials in **Settings**. For subsequent starts, use `docker compose up -d`. If you lose access, run `docker compose exec gateway /feathergate admin reset-password`. This revokes existing admin sessions.

| Service | Local default | Example with DNS |
|---|---|---|
| Console | `https://localhost` | `https://console.example.com` |
| Client base URL | `https://127.0.0.1/v1` | `https://api.example.com/v1` |

**Local certificates** are signed by this installation's Caddy CA. Export its public root certificate and trust it in your browser using the browser's certificate settings. Only trust a CA you control. For curl, scope trust to one request. HTTP 401 here means you reached the API without a key.

```bash
docker compose cp caddy:/data/caddy/pki/authorities/local/root.crt "$HOME/gateway-local.crt"
curl --cacert "$HOME/gateway-local.crt" -i https://127.0.0.1/v1/models
```

## Linux binary

The prebuilt packages require glibc 2.34 or later. Run `uname -m` to check your architecture. Choose `amd64` for `x86_64` and `arm64` for `aarch64`.

Download the archive for your architecture and `SHA256SUMS` from [GitHub Releases](https://github.com/FeatherGate/FeatherGate/releases/tag/v0.1.1) into the same empty directory. Run `sha256sum --ignore-missing -c SHA256SUMS` and check that the downloaded archive shows `OK`. Extract it, enter the extracted directory and skip the first command below.

Building from source requires Go 1.26 or later, GCC, libc development files, Bash and Python 3. The console bundle is included.

```bash
bash scripts/compile-linux.sh . build/feathergate
export GATEWAY_DB="$HOME/.local/share/feathergate/gateway.db"
export GATEWAY_ADMIN_HOST=localhost GATEWAY_API_HOST=127.0.0.1
./build/feathergate init
./build/feathergate serve
```

In another terminal, run `caddy run --config deploy/Caddyfile` from the project root. Caddy 2 needs permission to bind ports 80 and 443. It proxies to the gateway at `127.0.0.1:8080`. Trust this Caddy instance's local CA in your browser. For public DNS, export the three variables from the example above for both processes. The binary does not load `.env`.

If you already have a reverse proxy, use it in place of Caddy. Preserve the original Host for both HTTPS sites, turn off stream buffering, overwrite any incoming `CF-Connecting-IP` with the client IP, and block external access to `/health`. Use the standard HTTPS port for the console so the origin matches on writes. Check the binary locally with `curl http://127.0.0.1:8080/health`.

The new entry point is `cmd/feathergate`. The legacy `cmd/gateway` runs the same implementation. The build script retains `build/gateway` when the output path is omitted. In the container, `/gateway` links to `/feathergate`. When run outside Docker without `GATEWAY_DB`, the binary still uses `/opt/ai-gateway/data/gateway.db`. The fresh install above sets a user data directory explicitly.

## Upgrade and restore

Compose stores SQLite in the `gateway-data` named volume. Keep the same Compose project name and volumes. Avoid `down -v`. Back up before replacing the source and rebuilding. The backup command uses `/gateway`, which works with both old and new images. Choose a new name each time. SQLite stores upstream API keys in plaintext. Restrict access to the data directory and backups, which contain credentials and sessions.

```bash
snapshot="gateway-$(date +%Y%m%d-%H%M%S).db"
docker compose exec -T gateway /gateway backup "/data/$snapshot" &&
  docker compose cp "gateway:/data/$snapshot" "$HOME/$snapshot"
```

Verify the backup before switching to the new source and rebuilding.

```bash
docker compose up -d --build --force-recreate
```

**To roll back**, stop the services, switch back to the matching source and image, and restore the snapshot from the same volume. In a new shell, first set `snapshot` to the backup filename.

Restoring replaces the database. It discards later writes and brings back the credentials, sessions and keys in the snapshot. Before reopening public access, check for revoked keys and sessions. Rotate affected keys and reset the admin password as needed.

```bash
docker compose stop
# Switch back to the source used for that backup.
docker compose build gateway &&
  docker compose run --rm --no-deps gateway restore "/data/$snapshot" &&
  GATEWAY_BIND=127.0.0.1 docker compose up -d --force-recreate --no-build
```

The restored instance initially listens on loopback. Resolve the original console hostname to `127.0.0.1` locally and sign in to review credentials. For a public deployment, run `docker compose up -d --force-recreate` only after these checks to reapply the original port binding.

For a binary deployment, set a fresh `snapshot` name as above. Keep the same `GATEWAY_DB` and service user. Back up with the currently installed binary, for example `./build/gateway backup "$HOME/$snapshot"`. Stop it before replacement. Restore with the version that created the snapshot, for example `./build/gateway restore "$HOME/$snapshot"`. Substitute the actual executable path for `./build/gateway` in both commands.

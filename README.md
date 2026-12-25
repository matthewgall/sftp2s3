# sftp2s3

[![CI](https://github.com/matthewgall/sftp2s3/actions/workflows/ci.yml/badge.svg)](https://github.com/matthewgall/sftp2s3/actions)
[![Go Reference](https://pkg.go.dev/badge/github.com/matthewgall/sftp2s3.svg)](https://pkg.go.dev/github.com/matthewgall/sftp2s3)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

A small SFTP server that proxies uploads, listings, and deletions to one or more S3 (or S3-compatible) backends.

Each backend appears as a top-level folder, e.g.:

```
/primary/config.bin
/minio/firmware.bin
```

## Build

```bash
go mod tidy
make build
```

For a static Linux binary (e.g. Alpine containers):

```bash
make build-static
```

## Configure

```bash
cp config.example.yaml config.yaml
# edit config.yaml
```

Environment variables are substituted in the config file using braced syntax:

```yaml
access_key_id: ${AWS_ACCESS_KEY_ID}
secret_access_key: ${AWS_SECRET_ACCESS_KEY:?set AWS_SECRET_ACCESS_KEY}
bucket: ${S3_BUCKET:-defaultbucket}
```

- `${VAR}` — replaced by the value of `VAR` (empty string if unset)
- `${VAR:-default}` — uses `default` if `VAR` is unset or empty
- `${VAR:?message}` — fails to start with `message` if `VAR` is unset or empty

Bare `$VAR` is intentionally **not** substituted, so values like bcrypt password hashes containing `$` are preserved unchanged.

## Path resolution

All filesystem paths in the config — `host_key`, `host_keys`, `cache_dir`, `auth_failures.state_file`, metrics cert/key, and `authorized_keys` file entries — are resolved relative to **`server.base_dir`**, which defaults to the config file's own directory. Absolute paths are used unchanged.

This means `sftp2s3 -validate-config -c /etc/sftp2s3/config.yaml` resolves paths identically whether run from `/`, a home dir, or by systemd/OpenRC — no dependence on the process working directory. If your host keys or live state live in a different directory from the config (e.g. config in `/etc/sftp2s3`, keys in `/var/lib/sftp2s3`), set `base_dir` explicitly:

```yaml
server:
  base_dir: /var/lib/sftp2s3
  host_key: host_ed25519_key   # -> /var/lib/sftp2s3/host_ed25519_key
```

## Authentication

Password auth and public-key auth are supported. You can use one or both.

```yaml
users:
  - username: backup
    password_hash: "$2a$12$..."
    authorized_keys:
      - /home/backup/.ssh/authorized_keys
      - ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAI... backup@example
```

Generate a bcrypt hash with:

```bash
sftp2s3 -hash-password
```

This writes the hash to `sftp2s3.hash` with restricted permissions. Use `-hash-password-output <file>` to choose a different file, or `-hash-password-output -` to print to stdout.

Paste the output into `password_hash`. Plaintext `password` is still accepted for backwards compatibility, but `password_hash` is strongly recommended.

> **Emergency debugging:** If you need to see exactly what password an SFTP client is sending, `sftp2s3` has an `--insecure-log-passwords` flag. It requires the environment variable `SFTP2S3_I_AM_RECKLESSLY_LEAKING_PASSWORDS` to be set and should be removed immediately after debugging.

## Host keys

By default sftp2s3 generates an Ed25519 host key at `host_ed25519_key` on first startup. You can switch to RSA:

```yaml
server:
  host_key: host_rsa_key
  host_key_type: rsa
```

When an RSA key is used, the legacy SHA-1 `ssh-rsa` algorithm is disabled; only `rsa-sha2-256` and `rsa-sha2-512` are available.

### Advertising multiple host keys

Some clients (older SFTP appliances, embedded SSH libraries) cannot negotiate Ed25519 host keys, while others only accept Ed25519. Rather than forcing a single key type, advertise several and let each client pick the best one it supports:

```yaml
server:
  host_key: host_ed25519_key
  host_key_type: ed25519
  host_keys:
    - host_ed25519_key
    - host_ecdsa_key
    - host_rsa_key
```

The primary `host_key` is generated if missing (using `host_key_type`: `ed25519`, `rsa`, or `ecdsa`). Each entry in `host_keys` must be an existing key file; duplicates are de-duplicated. Generate an ECDSA key with `ssh-keygen -t ecdsa -b 256 -m pem -N "" -f host_ecdsa_key`.

## Per-user backend restrictions

```yaml
users:
  - username: backup
    password: changeme
    backends:
      - primary
```

Omit `backends` (or leave it empty) to allow access to every configured backend.

## Dynamic keys via sshid.io

Instead of (or in addition to) static `authorized_keys`, you can point a user at an sshid.io username. sftp2s3 fetches `https://sshid.io/<username>` using the curl User-Agent (`curl/8.14.1`) and `Accept: */*`, caches the result, and refreshes it on startup and on `SIGHUP`.

```yaml
server:
  cache_dir: /var/cache/sftp2s3  # general cache directory; currently used for sshid.io keys

users:
  - username: backup
    sshid:
      username: matthewgall
      # algorithms is optional; omit it to accept ED25519, ECDSA and RSA keys.
      # algorithms:
      #   - ed25519
      #   - ecdsa
      #   - rsa
```

If the sshid.io endpoint is unreachable, sftp2s3 falls back to a previously cached copy (even if it is technically stale) so users can still authenticate.

## Per-user permissions

You can restrict which operations a user is allowed to perform. Omit `permissions` (or leave it empty) to grant full access.

```yaml
users:
  - username: backup
    password: changeme
    permissions:
      - read
      - write
      - delete
```

Supported permissions:

- `read` — required for `ls`, `stat`, and downloading files.
- `write` — required for uploading files and creating directories.
- `delete` — required for removing files/directories and renaming (renaming deletes the source).

Cross-backend renames additionally require `read` on the source backend because the object is streamed through the server.

## Per-user connection and rate limits

You can cap concurrent SFTP sessions per user, throttle their transfer speed, and limit request sizes:

```yaml
users:
  - username: backup
    password: changeme
    max_connections: 5
    rate_limit_bytes_per_sec: 1048576
    max_file_size: 1073741824
    max_read_size: 134217728
```

- `max_connections` — rejects new sessions once the limit is reached.
- `rate_limit_bytes_per_sec` — global token-bucket throttle applied to the user's reads and writes across all of their connections.
- `max_file_size` — rejects SFTP writes that would grow a file beyond this size.
- `max_read_size` — rejects SFTP reads that request more than this many bytes at once.

Server-wide defaults for `max_file_size` and `max_read_size` can be set under `server:`. Per-user values override the server defaults.

You can also cap the rate at which new TCP connections are accepted before the SSH handshake, protecting the server from handshake resource exhaustion:

```yaml
server:
  max_connections_per_second: 100
```

## Backend timeouts

Each backend has an independent request timeout (default `60s`). Slow or non-responsive S3 calls time out instead of pinning a goroutine forever.

```yaml
backends:
  - name: primary
    timeout: 60s
```

## Backend endpoints and path style

For S3-compatible services that require bucket names in the URL path (e.g. Cloudflare R2, MinIO, some on-prem solutions), enable path-style requests:

```yaml
backends:
  - name: r2
    endpoint_url: https://<accountid>.r2.cloudflarestorage.com
    bucket: mybucket
    use_path_style: true
```

`sftp2s3` also accepts `path_style` as an alias for `use_path_style`.

## Startup validation

On startup each configured backend is checked by listing one object under its prefix. If a backend is unreachable or the bucket is inaccessible, the server exits immediately with a clear error.

## Logging

Structured logging is enabled by default. Configure the level and format:

```yaml
server:
  log_level: info   # debug, info, warn, error
  log_format: text  # text or json
```

## Metrics

If `metrics_addr` is set, sftp2s3 exposes Prometheus metrics and a health endpoint:

```yaml
server:
  metrics_addr: 127.0.0.1:2112
  # metrics_token: changeme       # require Authorization: Bearer <token> for /metrics
  # metrics_cert_file: /path/to/tls.crt
  # metrics_key_file: /path/to/tls.key
```

Available endpoints:

- `/metrics` — Prometheus metrics (optional bearer-token auth and TLS)
- `/healthz` — health check (always public)

Metrics include:

- `sftp2s3_connections_active`
- `sftp2s3_connections_total`
- `sftp2s3_upload_bytes_total`
- `sftp2s3_download_bytes_total`
- `sftp2s3_s3_operations_total` (labelled by operation, backend, status)
- `sftp2s3_s3_operation_duration_seconds`
- `sftp2s3_auth_failures_total`
- `sftp2s3_backend_healthy` (labelled by backend; 1 = healthy, 0 = unhealthy)

## Backend health monitoring

Without any SFTP user interaction, sftp2s3 periodically issues a lightweight `ListObjectsV2` request to every configured backend. The results update the `sftp2s3_backend_healthy` gauge and the `/healthz` endpoint returns `503 Service Unavailable` while any backend is unhealthy.

```yaml
server:
  backend_health_interval: 30s  # set to 0 to disable
```

## Ops webhook

Set `server.webhook_url` to receive a JSON `POST` when operations staff need to
know something happened:

- `backend_unhealthy` / `backend_healthy` — emitted only on **transitions** (the
  first check after startup is treated as a baseline and does not fire).
- `ip_blocked` — emitted when an IP crosses the auth-failure threshold and
  enters the tarpit (not repeatedly while it stays blocked).

```yaml
server:
  webhook_url: https://hooks.example.com/sftp2s3
  webhook_token: ${WEBHOOK_TOKEN}   # optional; sent as Authorization: Bearer <token>
```

Payload:

```json
{"event":"backend_unhealthy","message":"backend unhealthy: backup","backend":"backup","remote":"","at":"2026-12-17T11:00:00Z"}
```

Delivery is asynchronous and best-effort — a slow or failing webhook only logs a
warning and never blocks authentication or health checks. In-flight events are
drained (up to each request's timeout) on graceful shutdown.

## Downloads / reads

Downloads are served via S3 ranged `GetObject` requests, so the server never loads an entire object into memory. Large files are read in chunks on demand.

## Per-user path prefix (chroot)

You can transparently chroot a user under each backend by setting a `prefix`. The user still sees `/backend/...` as normal, but their view is rooted at `backend/<prefix>/`.

```yaml
users:
  - username: site1
    password: changeme
    prefix: site1
```

To use a different chroot per backend, use `backend_prefixes`. A `"*"` entry is the default for any backend not explicitly listed.

```yaml
users:
  - username: site1
    password: changeme
    backend_prefixes:
      "*": site1
      r2-eu: site2
```

## Auth failure tarpit

Failed auth attempts are tracked per source IP. After `max_attempts` failures within `window`, the IP is blocked for `block_duration`. While blocked, each attempt sleeps for `tarpit_delay` before failing. State is persisted to `state_file` and saved every `save_interval` (and on shutdown), so blocks survive restarts.

```yaml
server:
  auth_failures:
    max_attempts: 5
    window: 5m
    block_duration: 15m
    tarpit_delay: 2s
    state_file: /var/lib/sftp2s3/auth_state.json
    save_interval: 1m
```

## Source-address allowlists (CIDR)

Restrict which client IPs may connect, globally and per user:

```yaml
server:
  allow_networks:        # checked before the SSH handshake; others are dropped
    - 203.0.113.0/24
    - "2001:db8::/32"

users:
  - username: omada-kiplinggardens
    password_hash: "$2a$12$..."
    allow_networks:      # checked during authentication, in addition to global
      - 198.51.100.0/24
```

Entries accept CIDRs or bare IPs (auto `/32` or `/128`). An empty list means no
restriction, and `any` / `*` / `0.0.0.0/0` explicitly disable it. IPv4-in-IPv6
connections are matched against IPv4 prefixes. Use `sftp2s3 -validate-config` to
check the CIDRs parse before reloading.

## Config reload

Send `SIGHUP` to reload users, backends, logging, timeouts, auth-failure state, and the host key without dropping existing connections:

```bash
kill -HUP $(pidof sftp2s3)
```

Note: changes to the listener address (`host`/`port`) still require a restart.

## Graceful shutdown

On `SIGINT`/`SIGTERM` the server stops accepting new connections and waits for existing SFTP sessions to finish. The wait timeout is configurable (default `30s`):

```yaml
server:
  shutdown_timeout: 30s
```

## Run

```bash
./sftp2s3 -c config.yaml
```

The host key file is generated automatically if it does not exist.

Check the version with:

```bash
./sftp2s3 -version
```

## Releases & self-update

Releases are cut by pushing a version tag. The `Release` workflow (`.github/workflows/release.yml`) runs GoReleaser, which builds static binaries across the full Go matrix (Linux — `amd64`, `arm64`, `arm/v6+v7`, `386`, `riscv64`, `loong64`, `ppc64`, `ppc64le`, `s390x`, `mips`/`mipsle`/`mips64`/`mips64le` softfloat; macOS `amd64`+`arm64`; Windows `amd64`/`arm64`/`386`; FreeBSD, OpenBSD, NetBSD `amd64`/`arm64`/`386`; Solaris, DragonFly `amd64`), publishes each as `sftp2s3_<version>_<os>_<arch>`, writes a `checksums.txt`, and pushes a multi-arch image to `ghcr.io/matthewgall/sftp2s3` (`amd64`, `arm64`, `arm/v7`, `arm/v6`, `ppc64le`, `s390x`).

```bash
git tag v0.3.0
git push origin v0.3.0
```

Pre-release tags (e.g. `v0.3.0-rc1`) publish as GitHub prereleases automatically.

### Updating an installed binary

`sftp2s3` can update itself in place from GitHub Releases:

```bash
sftp2s3 -self-update
```

This:

1. Looks up the latest release for `matthewgall/sftp2s3`.
2. Picks the asset matching the running OS/architecture.
3. Downloads it over HTTPS and **verifies its SHA-256 against `checksums.txt`**.
4. Atomically replaces the current executable (the old one is kept as `<binary>.old` for rollback).

Restart the service to run the new version (e.g. `rc-service sftp2s3 restart` or `systemctl restart sftp2s3`). Self-update is disabled inside containers, where the image — not the binary — is the unit of upgrade. It also does not run on Windows (you cannot atomically replace a running `.exe`); Windows builds are download-and-replace only.

On startup the binary also does a best-effort, non-destructive check and logs `a newer version is available` if a newer release exists. Disable it with:

```bash
export SFTP2S3_DISABLE_UPDATE_CHECK=1
```

### Reproducible builds

sftp2s3 builds are deterministic for a given commit so anyone can rebuild a
release and match its published `checksums.txt`:

- Binaries are built with `-trimpath` and `-buildvcs=false`, and `CGO_ENABLED=0`.
- The embedded `BuildDate` is derived from the commit date (or `SOURCE_DATE_EPOCH`),
  not the wall clock.
- Docker base images (`golang`, `alpine`) are pinned by digest.
- GitHub Actions are pinned to commit SHAs, and the CI job runs `make repro` to
  assert two clean builds are byte-identical.

Verify locally:

```bash
make repro        # builds sftp2s3-static twice and compares the bytes
```

To reproduce a published binary, check out its tag and build with the same Go
version, then compare against the release `checksums.txt`:

```bash
git checkout v1.1.0
make build-static
sha256sum sftp2s3-static   # should match the linux_amd64 line in checksums.txt
```

## Running with Docker

Build and run with a mounted config and persistent host key:

```bash
docker build -t sftp2s3 .
docker run -p 2222:2222 -p 2112:2112 \
  -v $(pwd)/config.yaml:/etc/sftp2s3/config.yaml:ro \
  -v $(pwd)/host_ed25519_key:/var/lib/sftp2s3/host_ed25519_key:ro \
  sftp2s3
```

The image does not include a default config or users; you must supply a `config.yaml`. The default host key type is Ed25519 (`host_ed25519_key`); set `host_key_type: rsa` to use RSA.

## Running with systemd

1. Create a dedicated user and install the binary + config:

```bash
sudo useradd --system --no-create-home --home-dir /var/lib/sftp2s3 --shell /sbin/nologin sftp2s3
sudo mkdir -p /etc/sftp2s3 /var/lib/sftp2s3 /var/cache/sftp2s3
sudo cp sftp2s3-static /usr/local/bin/sftp2s3
sudo cp config.yaml /etc/sftp2s3/config.yaml
sudo cp sftp2s3.env.example /etc/sftp2s3/sftp2s3.env
sudo chown sftp2s3:sftp2s3 /etc/sftp2s3 /var/lib/sftp2s3 /var/cache/sftp2s3
sudo chmod 640 /etc/sftp2s3/config.yaml && sudo chmod 600 /etc/sftp2s3/sftp2s3.env
```

2. Install and start the service:

```bash
sudo cp sftp2s3.service /etc/systemd/system/sftp2s3.service
sudo systemctl daemon-reload
sudo systemctl enable --now sftp2s3
sudo systemctl status sftp2s3
```

The included unit uses `StateDirectory=sftp2s3` (`/var/lib/sftp2s3`) and `CacheDirectory=sftp2s3` (`/var/cache/sftp2s3`), and restricts writes to those two directories. Host keys and `auth_state.json` live under `/var/lib/sftp2s3`; if you change `cache_dir` in `config.yaml`, add that path to `ReadWritePaths=` in the unit file as well.

Logs:

```bash
sudo journalctl -u sftp2s3 -f
```

## Running on Alpine Linux (OpenRC)

1. Install the binary, config, and OpenRC service:

```bash
sudo adduser -S -D -h /var/lib/sftp2s3 sftp2s3
sudo mkdir -p /etc/sftp2s3 /var/cache/sftp2s3 /var/log/sftp2s3 /var/lib/sftp2s3
sudo cp sftp2s3-static /usr/local/bin/sftp2s3
sudo cp config.yaml /etc/sftp2s3/config.yaml
sudo cp sftp2s3.env.example /etc/sftp2s3/sftp2s3.env
sudo cp sftp2s3.initd /etc/init.d/sftp2s3
sudo chown -R sftp2s3:sftp2s3 /var/cache/sftp2s3 /var/log/sftp2s3 /var/lib/sftp2s3
sudo chmod 600 /etc/sftp2s3/config.yaml /etc/sftp2s3/sftp2s3.env
sudo chmod +x /etc/init.d/sftp2s3
```

2. Enable and start the service:

```bash
sudo rc-update add sftp2s3 default
sudo rc-service sftp2s3 start
sudo rc-service sftp2s3 status
```

Logs are written to `/var/log/sftp2s3/sftp2s3.log`. The service uses `supervise-daemon`, so it will automatically restart if the process exits.

## Test

```bash
sftp -P 2222 backup@localhost
sftp> ls
primary   minio
sftp> cd primary
sftp> put config.bin
sftp> ls
sftp> rm config.bin
```

## Supported operations

- Password authentication
- `ls` / directory listing
- `stat` / `lstat`
- File upload (sequential or out-of-order writes; buffered to a temp file then uploaded via S3 multipart when larger than `part_size`)
- File and directory removal
- `mkdir` (creates a directory placeholder object)
- `rename` / `mv` within a backend (server-side `CopyObject`)
- `rename` / `mv` across backends (streamed download + upload, then source is deleted)
- `copy` / `cp` within a backend (server-side `CopyObject`, source is preserved)
- `copy` / `cp` across backends (streamed download + upload, source is preserved)
- Per-user backend restrictions and per-user permissions (`read` / `write` / `delete`)

Not supported: symlinks, chmod/chown, server-side copies.

## License

sftp2s3 is released under the [MIT License](LICENSE).

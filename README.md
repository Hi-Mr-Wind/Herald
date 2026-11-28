**English** | [简体中文](README.zh-CN.md)

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/brand/logo-dark.png">
    <img src="docs/brand/logo.png" alt="Herald" width="560">
  </picture>
</p>

[![CI](https://github.com/Hi-Mr-Wind/Herald/actions/workflows/ci.yml/badge.svg)](https://github.com/Hi-Mr-Wind/Herald/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Hi-Mr-Wind/Herald?label=release)](https://github.com/Hi-Mr-Wind/Herald/releases)
[![Go](https://img.shields.io/badge/go-1.27%2B-00ADD8.svg)](go.mod)
[![License](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

# Herald

**Herald is a reliable notification aggregation platform.** Delivery follows
message-queue semantics: retries, dead letters, idempotency.

One call, and the notification reaches DingTalk, Feishu, WeCom, Email, SMS, QQ,
Webhook, MQTT, WebSocket, SSE, and more.

## What it does

| Feature | Details |
|---|---|
| **Reliable delivery** | Transactional outbox; at-least-once with exponential-backoff retries; dead letters with replay; idempotency keys; TTL; delivery callbacks that carry the full retry trail. |
| **Channels are plugins** | The 10 official channels — DingTalk, Feishu, WeCom, Email, SMS, QQ, Webhook, MQTT, SSE, WebSocket — ship as `.heraldplugin` packages with hot install, upgrade, and disable. Three implementation tiers: declarative HTTP templates, JS scripts in a goja sandbox, hosted WS/SSE. |
| **Workflow orchestration** | Complex notifications run on a JSON DSL with conditions, loops, break, and error handling. The visual editor adds a preset library, dry-run preview, and undo/redo. |
| **Delivery policies** | Broadcast, failover chains, weighted, canary, quorum (k-of-n), dedup windows, scheduled sends, quiet hours — set in config, no code changes. |
| **Observability** | Prometheus metrics, trend charts, a dead-letter page, audit logs, alerting on dead-letter and failure-rate thresholds, retention jobs with cold backup. |
| **MCP** | AI assistants read and write routes, channels, plugins, and logs over MCP. Sends dry-run first: validate → dry_run → apply. |

## Install

Prebuilt binaries for Linux, macOS and Windows (amd64, arm64, armv7) are published
on both release pages. The web console is embedded in the binary, so a download is
the whole deployment:

- GitHub Releases — <https://github.com/Hi-Mr-Wind/Herald/releases>
- Gitee Releases — <https://gitee.com/MR-wind/herald/releases>

```bash
tar -xzf herald_v0.1.0_linux_amd64.tar.gz
cd herald_v0.1.0_linux_amd64
cp config.example.toml config.toml   # fill in the two [db] lines
./herald -version                    # v0.1.0 (…, linux/amd64, go1.27)
```

Each archive carries `herald`, `herald-mcp`, `plugesign`, the configuration
examples, the docs and the official plugins. Checksums are in `SHA256SUMS`.

## Quick start (from source)

You need Go 1.27+ and a PostgreSQL database (or MySQL ≥ 8.0).

**1. Configure.** Copy [config.example.toml](config.example.toml) to
`config.toml` and fill in the two `[db]` lines:

```bash
cp config.example.toml config.toml
```

```toml
[db]
driver = "postgres"
dsn = "postgres://postgres:@127.0.0.1:5432/herald?sslmode=disable"
```

**2. Run.** The schema migrates on startup, and the official plugins under
`./plugins` load automatically:

```bash
go run ./cmd/herald
```

Open http://127.0.0.1:8080 and sign in as `admin / 123456` — the first login
forces a password change. The web console manages channels, routes, plugins,
and workflows. Frontend assets are embedded in the binary, so one executable is
the whole deployment.

**3. Send the first notification.** Run these in Git Bash / WSL / Linux (the
console offers the same four steps):

```bash
BASE=http://127.0.0.1:8080

# sign in for a session token (seed account admin/123456)
TOKEN=$(curl -sS -X POST "$BASE/v1/auth/login" -H "Content-Type: application/json" \
  -d '{"username":"admin","password":"123456"}' \
  | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')

# create a channel (official webhook plugin; point endpoint at your receiver)
curl -sS -X POST "$BASE/v1/admin/channels" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"ch-demo","provider_id":"webhook","name":"demo channel","config":{"endpoint":"https://example.com/hook","method":"POST"}}'

# create a route bound to that channel
curl -sS -X POST "$BASE/v1/admin/routes" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"id":"r-demo","name":"demo route","channel_ids":["ch-demo"]}'

# send the first notification (idempotency_key suppresses duplicates; 202 = accepted)
curl -sS -X POST "$BASE/v1/notify" \
  -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"route_id":"r-demo","idempotency_key":"demo-1","payload":{"title":"hello Herald","content":"hello Herald"}}'
```

Delivery is asynchronous — 202 means queued. `GET /v1/messages/{message_id}`
shows every attempt and its error. API keys, result callbacks, and rich payloads
are covered in [docs/integration.md](docs/integration.md).

## How it fits together

```mermaid
flowchart LR
    B["Your app<br/>POST /v1/notify"] --> A["REST API · MCP · Web console"]
    A --> R["Routing<br/>policy + workflow"]
    R --> O[("Transactional outbox")]
    O --> W["Workers<br/>retry · backoff · dead letter"]
    W --> C["Channel plugins (.heraldplugin)"]
    C --> T["DingTalk · Feishu · WeCom · Email · SMS · QQ · Webhook · MQTT"]
    C --> S["SSE / WebSocket → your frontend"]
```

Storage is PostgreSQL, or MySQL ≥ 8.0. SSE and WebSocket channels push straight
to your frontend; the other channels call out to the target service. The full
design lives in [docs/architecture.md](docs/architecture.md).

## Plugins and the community registry

Channels are plugins, and this repository doubles as the plugin registry:

- `plugins/` — the ten official channels, maintained by the project.
- `community/` — plugins contributed by the community, same package format and
  permission model, reviewed through pull requests.

Every release publishes each plugin as a signed `.heraldplugin` plus a
`plugins.json` index (with SHA-256). In the console, **Plugins → Market** takes a
repository URL: point it at this repository (GitHub or the Gitee mirror) and every
`plugin.yaml` in the tree is discovered at once, with version comparison and
one-click upgrade.

To publish your own: add `community/<id>/`, run it locally, open a PR. See
[community/README.md](community/README.md) and
[docs/plugin-development.md](docs/plugin-development.md).

## Documentation

| Doc | Contents |
|---|---|
| [docs/integration.md](docs/integration.md) | Sending guide: REST API, result callbacks, common scenarios |
| [docs/api.md](docs/api.md) | API reference: 54 endpoints with parameters and curl examples |
| [docs/message-format.md](docs/message-format.md) | Message format: canonical payload keys, formats, attachments, fallback matrix |
| [docs/plugin-development.md](docs/plugin-development.md) | Plugin development: declarative and script-js walkthroughs |
| [docs/configuration.md](docs/configuration.md) | Configuration: file keys, environment variables, logging |
| [docs/security.md](docs/security.md) | Security notes |
| [docs/mcp.md](docs/mcp.md) | MCP server: tool list, safety model, stdio and HTTP access |
| [docs/ai.md](docs/ai.md) | AI generation: rule templates vs LLM backend, provider setup (DeepSeek / Ollama / custom), security |
| [docs/specs/](docs/specs/) | Specs: plugin package, pipeline DSL, delivery policy, hosted and MQTT |
| [docs/releasing.md](docs/releasing.md) | Release process: one-command build, signing, GitHub + Gitee publishing |
| [site/](site/) | **Official docs site** (VitePress, Chinese): guides, tutorials, workflow node manual, API reference. cd site && npm install && npm run dev |

## Contributing

Issues and pull requests are welcome — start with [CONTRIBUTING.md](CONTRIBUTING.md)
for the dev loop and the checks a PR must pass. For plugin work, read
[docs/plugin-development.md](docs/plugin-development.md); to report a vulnerability,
use [SECURITY.md](SECURITY.md) instead of a public issue.

## License

[Apache License 2.0](LICENSE)

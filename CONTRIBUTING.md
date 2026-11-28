# Contributing to Herald

Thanks for taking the time to contribute. This document covers the development
loop, the checks a pull request must pass, and how plugins are published.

- 文档、使用手册与站点内容目前以中文为主（`docs/`、`site/`），代码注释同样是中文。
- 中文读者可直接看 [docs/development.md](docs/development.md) 与 [site/AUTHORING.md](site/AUTHORING.md)。

## Ways to contribute

- **Bug reports** — include the version (`herald -version`), the database, and the
  smallest reproduction you can manage.
- **Channels** — a new notification channel is a plugin, not a core change. See
  [docs/plugin-development.md](docs/plugin-development.md) and submit it under
  [`community/`](community/README.md).
- **Docs** — the official site lives in `site/`; fixes and new tutorials are welcome.
- **Code** — reliability, storage dialects, workflow engine, and the web console.

## Development environment

| Requirement | Version | Notes |
|---|---|---|
| Go | 1.27+ | modules only, no vendoring |
| Node.js | 22+ | web console (`web/`) and docs site (`site/`) |
| PostgreSQL | 16 (or ≥ 9.5) | primary storage |
| MySQL | 8.0+ | optional second dialect |

```bash
# run the service (schema migrates on startup)
cp config.example.toml config.toml      # fill in [db]
go run ./cmd/herald

# web console dev server (proxies /v1 to :8080)
cd web && npm install && npm run dev

# docs site
cd site && npm install && npm run dev
```

## Before you open a pull request

Run the same checks as CI:

```bash
gofmt -l .            # must print nothing
go vet ./...
go test ./...
```

If you touched `web/`, rebuild the embedded assets so the binary stays self-contained:

```bash
cd web && npm run build      # writes internal/api/web/
```

If you touched `site/`, build the docs site (dead links fail the build):

```bash
cd site && npm run build
```

Integration tests against real databases are opt-in:

```bash
HERALD_TEST_PG_DSN='postgres://postgres:postgres@127.0.0.1:5432/herald_test?sslmode=disable' \
HERALD_TEST_MYSQL_DSN='root:root@tcp(127.0.0.1:3306)/herald_test?parseTime=true' \
go test ./internal/store/sqlstore/... -v
```

## Commit messages

Conventional Commits, one logical change per commit:

```
feat(channel): add Bark provider plugin
fix(engine): release lease before retry backoff
docs(plugin): document script sandbox limits
```

## Pull requests

- Describe **what breaks without the change**, not just what the diff does.
- Keep `go test ./...` green; CI also runs the PostgreSQL + MySQL contract matrix.
- New plugins go to `community/<id>/`; official channel fixes go to `plugins/<id>/`.
- Breaking API or DSL changes need a note in the PR body and a matching doc update.

## Release process

Maintainers cut releases with [`scripts/release`](docs/releasing.md); it builds
every platform, signs the plugin packages, and publishes to both GitHub and Gitee.

## License

By contributing you agree that your contribution is licensed under the
[Apache License 2.0](LICENSE).

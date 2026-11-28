# Security Policy

## Supported versions

Security fixes land on the latest released minor line; older lines are not patched.

| Version | Supported |
|---|---|
| latest `v0.x` release | ✅ |

## Reporting a vulnerability

Please **do not open a public issue** for security problems. Use one of:

- GitHub private advisory: <https://github.com/Hi-Mr-Wind/Herald/security/advisories/new>
- Email: wzsf1810@qq.com (PGP not required, but signed reports are welcome)

Include the affected version (`herald -version`), a reproduction, and the impact
you believe it has. We aim to acknowledge within 72 hours and to ship a fix or a
mitigation plan within 30 days.

## Scope

In scope:

- Authentication and authorization bypass in the REST API or the web console.
- Plugin sandbox escapes (`script-js` host functions, hosted SSE/WS runtimes).
- Signature or checksum bypass in `.heraldplugin` installation.
- Injection into SQL, command execution, or the workflow DSL evaluator.
- Credential leakage in logs, audit records, error responses, or the MCP surface.

Out of scope:

- Vulnerabilities that require the attacker to already have shell access to the
  host or the database.
- Missing hardening headers on deployments where TLS terminates elsewhere.
- Rate limiting of the public `POST /v1/notify` endpoint configured by the operator.

## Hardening notes

- Every admin endpoint requires a session token, an API key, or the master key.
- `callback_secret` signs delivery callbacks with HMAC-SHA256; verify it on your side.
- Plugin packages are ed25519-signed; production installs should keep
  `allow_unsigned_plugins` off.
- Secrets are never echoed back by the API, the audit log, or the MCP server.

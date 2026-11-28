#!/usr/bin/env bash
# Herald 一键发布（Linux / macOS）。
#
#   ./scripts/release.sh                          # 本地产出 dist/
#   ./scripts/release.sh -version v1.0.0 -publish # 构建并发布到 GitHub + Gitee
#   ./scripts/release.sh -dry-run                 # 只看计划
#
# 参数原样透传给 go run ./scripts/release。
set -euo pipefail
cd "$(dirname "$0")/.."
exec go run ./scripts/release "$@"

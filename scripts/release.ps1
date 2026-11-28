#!/usr/bin/env pwsh
# Herald 一键发布（Windows）。
#
#   .\scripts\release.ps1                          # 本地产出 dist/
#   .\scripts\release.ps1 -version v1.0.0 -publish # 构建并发布到 GitHub + Gitee
#   .\scripts\release.ps1 -dry-run                 # 只看计划
#
# 参数原样透传给 go run ./scripts/release。
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root
try {
    & go run ./scripts/release @args
    exit $LASTEXITCODE
}
finally {
    Pop-Location
}

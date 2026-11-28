// Package version 暴露构建期注入的版本信息。
//
// 变量的值由发布脚本通过 -ldflags -X 写入（见 scripts/release），
// 未注入时保持开发默认值，因此 `go build ./...` 与 `go run` 无需额外参数。
package version

import (
	"fmt"
	"runtime"
)

var (
	// Version 是语义化版本号，例如 v1.2.3；源码构建为 dev。
	Version = "dev"
	// Commit 是构建所用提交的短哈希。
	Commit = "unknown"
	// BuildTime 是构建时间（RFC3339）。
	BuildTime = "unknown"
)

// String 返回单行版本描述，例如 "v1.2.3 (a1b2c3d, 2026-01-02T15:04:05Z, linux/amd64, go1.27.1)"。
func String() string {
	return fmt.Sprintf("%s (%s, %s, %s/%s, %s)",
		Version, Commit, BuildTime, runtime.GOOS, runtime.GOARCH, runtime.Version())
}

// Command herald-mcp 是 herald 的 MCP Server（ADR-0005）：
// AI 助手通过 MCP（stdio，换行分隔 JSON-RPC 2.0）运维 herald。
//
// 它是管理面 REST API 的薄适配（HTTP 客户端），不进 herald 进程库。
//
// 环境变量：
//   - HERALD_API_BASE：herald 管理面 API 基地址（缺省 http://127.0.0.1:8080）
//   - HERALD_API_KEY：管理面 API Key（必填；作为 Bearer 发送，永不打印）
//
// stdout 是 MCP 协议通道——日志一律走 stderr。
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/hi-mr-wind/herald/internal/mcp"
	"github.com/hi-mr-wind/herald/internal/version"
)

func main() {
	showVersion := flag.Bool("version", false, "打印版本信息后退出")
	flag.Parse()
	if *showVersion {
		fmt.Println("herald-mcp " + version.String())
		return
	}

	// 日志走 stderr（stdout 是协议通道）。log 默认输出 stderr。
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("herald-mcp: ")

	cfg, err := mcp.LoadConfig()
	if err != nil {
		log.Fatalf("启动失败: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := mcp.NewClient(cfg)
	srv := mcp.NewServer(client)
	log.Printf("启动：MCP stdio 服务已就绪，herald API=%s（API Key 已配置，不回显）", client.Base())

	if err := mcp.ServeStdio(ctx, srv); err != nil {
		log.Fatalf("MCP 服务异常退出: %v", err)
	}
	log.Printf("MCP 服务已停止")
}

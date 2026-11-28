// plugesign：.heraldplugin 打包签名小工具（供应链门面，开源发布配套）。
//
// 用法：
//
//	# 生成密钥对（私钥 0600 落盘，务必另行保管、绝不入库）
//	plugesign -genkey -key keys/official.dev.key -pub keys/official.pub
//
//	# 把插件目录打包并用私钥签名，产出根布局 .heraldplugin（内含 SIGNATURE）
//	plugesign -key keys/official.dev.key -out dist-plugins/foo.heraldplugin plugins/foo
//
// 安装侧（plugin.Manager / market）会校验 SIGNATURE：ed25519 验签 →
// 文件哈希清单逐项核对 → 公钥命中信任表（keys/official.pub + keys/trusted/*.pub）。
package main

import (
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/hi-mr-wind/herald/internal/plugin"
)

func main() {
	keyPath := flag.String("key", "", "ed25519 私钥文件（单行 hex：64 hex=seed 或 128 hex=完整私钥）")
	outPath := flag.String("out", "", "输出 .heraldplugin 路径")
	pubPath := flag.String("pub", "", "公钥输出路径（仅 -genkey 用）")
	genKey := flag.Bool("genkey", false, "生成密钥对而不是打包签名")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), `用法：
  plugesign -key <私钥文件> -out <输出.heraldplugin> <插件目录>
  plugesign -genkey -key <私钥输出> -pub <公钥输出>

`)
		flag.PrintDefaults()
	}
	flag.Parse()

	if *genKey {
		if err := runGenKey(*keyPath, *pubPath); err != nil {
			fail(err)
		}
		return
	}
	if err := runSign(*keyPath, *outPath, flag.Args()); err != nil {
		fail(err)
	}
}

// fail 输出错误并以非零码退出。
func fail(err error) {
	fmt.Fprintln(os.Stderr, "plugesign:", err)
	os.Exit(1)
}

// runGenKey 生成 ed25519 密钥对并落盘（私钥 0600 / 公钥 0644）。
func runGenKey(keyPath, pubPath string) error {
	if keyPath == "" || pubPath == "" {
		return errors.New("-genkey 需要 -key（私钥输出）与 -pub（公钥输出）")
	}
	pub, priv := plugin.GenerateKeyPair()
	if err := os.MkdirAll(filepath.Dir(keyPath), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(pubPath), 0o755); err != nil {
		return err
	}
	if err := plugin.SavePrivateKey(keyPath, priv); err != nil {
		return err
	}
	if err := plugin.SavePublicKey(pubPath, pub); err != nil {
		return err
	}
	fmt.Printf("已生成密钥对：\n  私钥 %s（0600，务必另行保管，绝不入库）\n  公钥 %s\n公钥 hex: %s\n",
		keyPath, pubPath, plugin.FormatPublicKeyHex(pub))
	return nil
}

// runSign 打包并签名插件目录。
func runSign(keyPath, outPath string, args []string) error {
	if keyPath == "" {
		return errors.New("缺少 -key（ed25519 私钥文件）")
	}
	if outPath == "" {
		return errors.New("缺少 -out（输出 .heraldplugin 路径）")
	}
	if len(args) != 1 {
		return errors.New("需要且仅需要一个插件目录参数")
	}
	dir := args[0]
	priv, err := plugin.LoadPrivateKey(keyPath)
	if err != nil {
		return err
	}
	pkg, err := plugin.BuildSignedPackage(dir, priv)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(outPath, pkg, 0o644); err != nil {
		return fmt.Errorf("写入 %s: %w", outPath, err)
	}
	pub := priv.Public().(ed25519.PublicKey)
	fmt.Printf("已签名生成 %s（%d 字节）\n  插件目录 %s\n  公钥 %s\n",
		outPath, len(pkg), dir, plugin.FormatPublicKeyHex(pub))
	return nil
}

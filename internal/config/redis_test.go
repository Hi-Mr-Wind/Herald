package config

import (
	"testing"
)

// TestLoad_Redis缺省不启用 缺省全空 = 不启用（单实例内存行为）。
func TestLoad_Redis缺省不启用(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.toml", `
[db]
driver = "postgres"
dsn = "postgres://x"
`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.RedisAddr != "" || c.RedisPassword != "" || c.RedisDB != 0 {
		t.Fatalf("缺省 redis 应全空，实际 addr=%q password=%q db=%d", c.RedisAddr, c.RedisPassword, c.RedisDB)
	}
	if c.RedisEnabled() {
		t.Fatal("缺省 RedisEnabled() 应为 false")
	}
}

// TestLoad_RedisSection [redis] 段解析（TOML/YAML/JSON 各格式）。
func TestLoad_RedisSection(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.toml", `
[db]
driver = "postgres"
dsn = "postgres://x"

[redis]
addr = "10.0.0.5:6379"
password = "s3cret"
db = 3
`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.RedisAddr != "10.0.0.5:6379" || c.RedisPassword != "s3cret" || c.RedisDB != 3 {
		t.Fatalf("redis 段解析错误：addr=%q password=%q db=%d", c.RedisAddr, c.RedisPassword, c.RedisDB)
	}
	if !c.RedisEnabled() {
		t.Fatal("addr 非空时 RedisEnabled() 应为 true")
	}

	p2 := writeConfig(t, dir, "config.yaml", `
db:
  driver: postgres
  dsn: "postgres://x"
redis:
  addr: "127.0.0.1:6380"
  password: ""
  db: 0
`)
	c2, err := Load(p2)
	if err != nil {
		t.Fatalf("Load(yaml): %v", err)
	}
	if c2.RedisAddr != "127.0.0.1:6380" || !c2.RedisEnabled() {
		t.Fatalf("yaml redis 段解析错误：%+v", c2)
	}
}

// TestLoad_RedisEnv 环境变量旧名兼容。
func TestLoad_RedisEnv(t *testing.T) {
	clearEnv(t)
	t.Setenv("HERALD_DB_DRIVER", "postgres")
	t.Setenv("HERALD_DB_DSN", "postgres://x")
	t.Setenv("HERALD_REDIS_ADDR", "192.168.1.9:6379")
	t.Setenv("HERALD_REDIS_PASSWORD", "pw")
	t.Setenv("HERALD_REDIS_DB", "7")

	c, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv: %v", err)
	}
	if c.RedisAddr != "192.168.1.9:6379" || c.RedisPassword != "pw" || c.RedisDB != 7 {
		t.Fatalf("env redis 解析错误：addr=%q password=%q db=%d", c.RedisAddr, c.RedisPassword, c.RedisDB)
	}
}

// TestLoad_RedisInvalidValues 非法值报错。
func TestLoad_RedisInvalidValues(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()

	// db 必须是合法整数
	p := writeConfig(t, dir, "bad-db.toml", `
[db]
driver = "postgres"
dsn = "postgres://x"
[redis]
db = "not-a-number"
`)
	if _, err := Load(p); err == nil {
		t.Fatal("redis.db 非整数应报错")
	}

	// db 必须 >= 0
	p2 := writeConfig(t, dir, "neg-db.toml", `
[db]
driver = "postgres"
dsn = "postgres://x"
[redis]
db = -1
`)
	if _, err := Load(p2); err == nil {
		t.Fatal("redis.db < 0 应报错")
	}

	// 未知 redis 子键照常拒绝（拼错防静默失效）
	p3 := writeConfig(t, dir, "typo.toml", `
[db]
driver = "postgres"
dsn = "postgres://x"
[redis]
adress = "127.0.0.1:6379"
`)
	if _, err := Load(p3); err == nil {
		t.Fatal("未知键 redis.adress 应报错")
	}
}

// TestLoad_Redis文件覆盖env 文件值覆盖同名环境变量（与其它键同优先级）。
func TestLoad_Redis文件覆盖env(t *testing.T) {
	clearEnv(t)
	t.Setenv("HERALD_REDIS_ADDR", "env-host:6379")
	t.Setenv("HERALD_REDIS_DB", "9")

	dir := t.TempDir()
	p := writeConfig(t, dir, "config.toml", `
[db]
driver = "postgres"
dsn = "postgres://x"
[redis]
addr = "file-host:6379"
db = 1
`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.RedisAddr != "file-host:6379" || c.RedisDB != 1 {
		t.Fatalf("文件应覆盖 env，实际 addr=%q db=%d", c.RedisAddr, c.RedisDB)
	}
}

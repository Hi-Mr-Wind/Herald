package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clearEnv 把全部 HERALD_* 环境变量清成空串（本包把空串视为未设置），
// 避免宿主机真实环境泄漏进测试。
func clearEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{
		"HERALD_CONFIG", "HERALD_ADDR", "HERALD_DB_DRIVER", "HERALD_DB_DSN",
		"HERALD_PLUGINS_DIR", "HERALD_WORKERS", "HERALD_POLL_INTERVAL",
		"HERALD_ATTEMPT_TIMEOUT", "HERALD_LEASE", "HERALD_MAX_ATTEMPTS",
		"HERALD_BASE_BACKOFF", "HERALD_MAX_BACKOFF", "HERALD_API_KEY",
		"HERALD_LOG_LEVEL", "HERALD_LOG_FILE", "HERALD_LOG_MAX_DAYS",
	} {
		t.Setenv(k, "")
	}
}

// writeConfig 在目录里写一个配置文件并返回完整路径。
func writeConfig(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("写 %s: %v", p, err)
	}
	return p
}

const fullTOML = `
[server]
addr = ":9090"

[db]
driver = "postgres"
dsn = "postgres://user:pass@127.0.0.1:5432/herald?sslmode=disable"

[plugins]
dir = "/opt/plugins"

[queue]
workers = 8
poll_interval = "1s"
attempt_timeout = "20s"
lease = "90s"
max_attempts = 7
base_backoff = "3s"
max_backoff = "10m"

[auth]
master_key = "secret-key"

[log]
level = "debug"
file = "logs/herald.log"
max_days = 7
`

const fullYAML = `
server:
  addr: ":9090"
db:
  driver: "postgres"
  dsn: "postgres://user:pass@127.0.0.1:5432/herald?sslmode=disable"
plugins:
  dir: "/opt/plugins"
queue:
  workers: 8
  poll_interval: "1s"
  attempt_timeout: "20s"
  lease: "90s"
  max_attempts: 7
  base_backoff: "3s"
  max_backoff: "10m"
auth:
  master_key: "secret-key"
log:
  level: "debug"
  file: "logs/herald.log"
  max_days: 7
`

const fullJSON = `{
  "server": {"addr": ":9090"},
  "db": {"driver": "postgres", "dsn": "postgres://user:pass@127.0.0.1:5432/herald?sslmode=disable"},
  "plugins": {"dir": "/opt/plugins"},
  "queue": {
    "workers": 8,
    "poll_interval": "1s",
    "attempt_timeout": "20s",
    "lease": "90s",
    "max_attempts": 7,
    "base_backoff": "3s",
    "max_backoff": "10m"
  },
  "auth": {"master_key": "secret-key"},
  "log": {"level": "debug", "file": "logs/herald.log", "max_days": 7}
}`

// assertFull 断言全键解析结果。
func assertFull(t *testing.T, c Config) {
	t.Helper()
	if c.Addr != ":9090" {
		t.Errorf("Addr = %q，期望 :9090", c.Addr)
	}
	if c.DBDriver != "postgres" {
		t.Errorf("DBDriver = %q，期望 postgres", c.DBDriver)
	}
	wantDSN := "postgres://user:pass@127.0.0.1:5432/herald?sslmode=disable"
	if c.DBDSN != wantDSN {
		t.Errorf("DBDSN = %q，期望 %q", c.DBDSN, wantDSN)
	}
	if c.PluginsDir != "/opt/plugins" {
		t.Errorf("PluginsDir = %q，期望 /opt/plugins", c.PluginsDir)
	}
	if c.Workers != 8 {
		t.Errorf("Workers = %d，期望 8", c.Workers)
	}
	if c.PollInterval != time.Second {
		t.Errorf("PollInterval = %v，期望 1s", c.PollInterval)
	}
	if c.AttemptTimeout != 20*time.Second {
		t.Errorf("AttemptTimeout = %v，期望 20s", c.AttemptTimeout)
	}
	if c.Lease != 90*time.Second {
		t.Errorf("Lease = %v，期望 90s", c.Lease)
	}
	if c.MaxAttempts != 7 {
		t.Errorf("MaxAttempts = %d，期望 7", c.MaxAttempts)
	}
	if c.BaseBackoff != 3*time.Second {
		t.Errorf("BaseBackoff = %v，期望 3s", c.BaseBackoff)
	}
	if c.MaxBackoff != 10*time.Minute {
		t.Errorf("MaxBackoff = %v，期望 10m", c.MaxBackoff)
	}
	if c.APIKey != "secret-key" {
		t.Errorf("APIKey = %q，期望 secret-key", c.APIKey)
	}
	if c.LogLevel != "debug" {
		t.Errorf("LogLevel = %q，期望 debug", c.LogLevel)
	}
	if c.LogFile != "logs/herald.log" {
		t.Errorf("LogFile = %q，期望 logs/herald.log", c.LogFile)
	}
	if c.LogMaxDays != 7 {
		t.Errorf("LogMaxDays = %d，期望 7", c.LogMaxDays)
	}
}

func TestLoad_TOML(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.toml", fullTOML)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	assertFull(t, c)
}

func TestLoad_YAML(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.yaml", fullYAML)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	assertFull(t, c)
}

func TestLoad_JSON(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.json", fullJSON)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	assertFull(t, c)
}

// TestLoad_FlatDottedKeys 扁平点号键（viper 统一处理）。
func TestLoad_FlatDottedKeys(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.yaml", `
server.addr: ":9091"
db.driver: postgres
db.dsn: "postgres://flat"
queue.workers: 9
queue.poll_interval: "250ms"
log.level: warn
`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Addr != ":9091" || c.DBDriver != "postgres" || c.DBDSN != "postgres://flat" {
		t.Fatalf("扁平键解析错误: %+v", c)
	}
	if c.Workers != 9 || c.PollInterval != 250*time.Millisecond || c.LogLevel != "warn" {
		t.Fatalf("扁平键解析错误: %+v", c)
	}
}

// TestPriority_FileOverEnv 文件键覆盖同名 env；文件没有的键回退 env；再回退缺省。
func TestPriority_FileOverEnv(t *testing.T) {
	clearEnv(t)
	t.Setenv("HERALD_ADDR", ":7070")
	t.Setenv("HERALD_WORKERS", "9")
	t.Setenv("HERALD_MAX_ATTEMPTS", "11")
	t.Setenv("HERALD_POLL_INTERVAL", "3s")

	dir := t.TempDir()
	p := writeConfig(t, dir, "config.toml", `
[server]
addr = ":9090"
[db]
driver = "postgres"
dsn = "postgres://x"
[queue]
workers = 8
`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Addr != ":9090" {
		t.Errorf("文件应覆盖 env：Addr = %q，期望 :9090", c.Addr)
	}
	if c.Workers != 8 {
		t.Errorf("文件应覆盖 env：Workers = %d，期望 8", c.Workers)
	}
	if c.MaxAttempts != 11 {
		t.Errorf("文件未设置的键应回退 env：MaxAttempts = %d，期望 11", c.MaxAttempts)
	}
	if c.PollInterval != 3*time.Second {
		t.Errorf("文件未设置的键应回退 env：PollInterval = %v，期望 3s", c.PollInterval)
	}
	if c.PluginsDir != "./plugins" {
		t.Errorf("env 未设置应回退缺省：PluginsDir = %q", c.PluginsDir)
	}
	if c.LogMaxDays != 30 {
		t.Errorf("缺省 LogMaxDays = %d，期望 30", c.LogMaxDays)
	}
}

// TestPriority_ExplicitEmptyFileValue 文件里显式空值覆盖 env（如 auth.master_key = ""）。
func TestPriority_ExplicitEmptyFileValue(t *testing.T) {
	clearEnv(t)
	t.Setenv("HERALD_API_KEY", "env-secret")
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.toml", `
[db]
driver = "postgres"
dsn = "postgres://x"
[auth]
master_key = ""
`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.APIKey != "" {
		t.Errorf("文件显式空值应覆盖 env：APIKey = %q，期望空", c.APIKey)
	}
}

func TestLoad_EnvOverDefault(t *testing.T) {
	clearEnv(t)
	t.Setenv("HERALD_DB_DRIVER", "mysql")
	t.Setenv("HERALD_DB_DSN", "user:pass@tcp(127.0.0.1:3306)/herald")
	t.Setenv("HERALD_POLL_INTERVAL", "4s")
	t.Setenv("HERALD_LOG_FILE", "logs/env.log")
	t.Setenv("HERALD_LOG_MAX_DAYS", "3")

	dir := t.TempDir()
	t.Chdir(dir) // 无配置文件：自动发现失败 → 纯 env + 缺省
	c, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.DBDriver != "mysql" || c.DBDSN == "" {
		t.Fatalf("env 解析错误: %+v", c)
	}
	if c.PollInterval != 4*time.Second {
		t.Errorf("PollInterval = %v，期望 4s", c.PollInterval)
	}
	if c.LogFile != "logs/env.log" || c.LogMaxDays != 3 {
		t.Errorf("log env 解析错误: %+v", c)
	}
	if c.Workers != 4 || c.Addr != ":8080" || c.LogLevel != "info" {
		t.Errorf("缺省值错误: %+v", c)
	}
}

func TestLoad_ExplicitMissing(t *testing.T) {
	clearEnv(t)
	if _, err := Load(filepath.Join(t.TempDir(), "nope.toml")); err == nil {
		t.Fatal("显式路径不存在应报错")
	} else if !strings.Contains(err.Error(), "nope.toml") {
		t.Fatalf("错误应指明文件名，得到 %v", err)
	}
}

func TestLoad_ExplicitUnsupportedExt(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.ini", "x=1")
	if _, err := Load(p); err == nil || !strings.Contains(err.Error(), "不支持") {
		t.Fatalf("不支持的扩展名应报错，得到 %v", err)
	}
}

func TestLoad_ExplicitParseError(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.toml", "[db\ndriver = ")
	if _, err := Load(p); err == nil {
		t.Fatal("解析失败应报错")
	}
}

func TestLoad_UnknownKey(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.toml", `
[db]
driver = "postgres"
dsn = "postgres://x"
[server]
addrr = ":8080"
`)
	_, err := Load(p)
	if err == nil || !strings.Contains(err.Error(), "未知键") {
		t.Fatalf("未知键应报错，得到 %v", err)
	}
}

// TestLoad_AutoDiscoveryOrder 自动发现按 toml → yaml → yml → json 取第一个。
func TestLoad_AutoDiscoveryOrder(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	t.Chdir(dir)

	// 只有 json → 用 json。
	writeConfig(t, dir, "config.json", `{"db":{"driver":"postgres","dsn":"postgres://json"}}`)
	c, err := Load("")
	if err != nil {
		t.Fatalf("Load(json): %v", err)
	}
	if c.DBDSN != "postgres://json" {
		t.Fatalf("应发现 config.json，实际 %+v", c)
	}

	// 加 yml → 优先于 json。
	writeConfig(t, dir, "config.yml", "db:\n  driver: postgres\n  dsn: \"postgres://yml\"\n")
	if c, err = Load(""); err != nil || c.DBDSN != "postgres://yml" {
		t.Fatalf("应发现 config.yml：c=%+v err=%v", c, err)
	}

	// 加 yaml → 优先于 yml。
	writeConfig(t, dir, "config.yaml", "db:\n  driver: postgres\n  dsn: \"postgres://yaml\"\n")
	if c, err = Load(""); err != nil || c.DBDSN != "postgres://yaml" {
		t.Fatalf("应发现 config.yaml：c=%+v err=%v", c, err)
	}

	// 加 toml → 最优先。
	writeConfig(t, dir, "config.toml", "[db]\ndriver = \"postgres\"\ndsn = \"postgres://toml\"\n")
	if c, err = Load(""); err != nil || c.DBDSN != "postgres://toml" {
		t.Fatalf("应发现 config.toml：c=%+v err=%v", c, err)
	}
}

// TestLoad_AutoDiscoveryNone 自动发现找不到 → 回退 env/缺省（不报错）。
func TestLoad_AutoDiscoveryNone(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir())
	t.Setenv("HERALD_DB_DRIVER", "postgres")
	t.Setenv("HERALD_DB_DSN", "postgres://x")
	c, err := Load("")
	if err != nil {
		t.Fatalf("自动发现找不到不应报错: %v", err)
	}
	if c.DBDSN != "postgres://x" {
		t.Fatalf("应回退 env: %+v", c)
	}
}

// TestLoad_HERALD_CONFIG 环境变量指定配置文件。
func TestLoad_HERALD_CONFIG(t *testing.T) {
	clearEnv(t)
	t.Chdir(t.TempDir()) // 工作目录里不放文件，确保走的是 HERALD_CONFIG
	dir := t.TempDir()
	p := writeConfig(t, dir, "from-env.yaml", "db:\n  driver: postgres\n  dsn: \"postgres://envcfg\"\n")
	t.Setenv("HERALD_CONFIG", p)
	c, err := Load("")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.DBDSN != "postgres://envcfg" {
		t.Fatalf("应读取 HERALD_CONFIG 指向的文件: %+v", c)
	}

	// 显式 --config 优先于 HERALD_CONFIG。
	p2 := writeConfig(t, dir, "explicit.toml", "[db]\ndriver = \"postgres\"\ndsn = \"postgres://explicit\"\n")
	if c, err = Load(p2); err != nil || c.DBDSN != "postgres://explicit" {
		t.Fatalf("--config 应优先: c=%+v err=%v", c, err)
	}

	// HERALD_CONFIG 指向不存在的文件 → 报错（显式意图）。
	t.Setenv("HERALD_CONFIG", filepath.Join(dir, "missing.toml"))
	if _, err := Load(""); err == nil {
		t.Fatal("HERALD_CONFIG 指向不存在的文件应报错")
	}
}

func TestLoad_DurationAndIntParsing(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	p := writeConfig(t, dir, "config.json", `{
  "db": {"driver": "postgres", "dsn": "postgres://x"},
  "queue": {"poll_interval": "250ms", "attempt_timeout": "1m30s", "lease": "2m",
            "base_backoff": "1.5s", "max_backoff": "1h", "workers": 2, "max_attempts": 9},
  "log": {"max_days": 0}
}`)
	c, err := Load(p)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.PollInterval != 250*time.Millisecond {
		t.Errorf("PollInterval = %v", c.PollInterval)
	}
	if c.AttemptTimeout != 90*time.Second {
		t.Errorf("AttemptTimeout = %v", c.AttemptTimeout)
	}
	if c.Lease != 2*time.Minute {
		t.Errorf("Lease = %v", c.Lease)
	}
	if c.BaseBackoff != 1500*time.Millisecond {
		t.Errorf("BaseBackoff = %v", c.BaseBackoff)
	}
	if c.MaxBackoff != time.Hour {
		t.Errorf("MaxBackoff = %v", c.MaxBackoff)
	}
	if c.Workers != 2 || c.MaxAttempts != 9 || c.LogMaxDays != 0 {
		t.Errorf("整数解析错误: %+v", c)
	}
}

func TestLoad_InvalidValues(t *testing.T) {
	clearEnv(t)
	dir := t.TempDir()
	cases := []struct {
		name, content, want string
	}{
		{"时长非法", "[db]\ndriver=\"postgres\"\ndsn=\"x\"\n[queue]\npoll_interval=\"abc\"\n", "poll_interval"},
		{"整数非法", "[db]\ndriver=\"postgres\"\ndsn=\"x\"\n[queue]\nworkers=\"abc\"\n", "workers"},
		{"级别非法", "[db]\ndriver=\"postgres\"\ndsn=\"x\"\n[log]\nlevel=\"trace\"\n", "log.level"},
		{"max_days 为负", "[db]\ndriver=\"postgres\"\ndsn=\"x\"\n[log]\nmax_days=-1\n", "log.max_days"},
		{"缺 DSN", "[db]\ndriver=\"postgres\"\n", "db.dsn"},
		{"驱动非法", "[db]\ndriver=\"sqlite\"\ndsn=\"x\"\n", "postgres 或 mysql"},
		{"workers 过小", "[db]\ndriver=\"postgres\"\ndsn=\"x\"\n[queue]\nworkers=0\n", "queue.workers"},
		{"租约不大于尝试超时", "[db]\ndriver=\"postgres\"\ndsn=\"x\"\n[queue]\nattempt_timeout=\"30s\"\nlease=\"30s\"\n", "queue.lease"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := writeConfig(t, dir, "case.toml", tc.content)
			_, err := Load(p)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("期望错误包含 %q，得到 %v", tc.want, err)
			}
		})
	}
}

// TestLoadFromEnv_Compat 旧接口：仅 env + 缺省，不读配置文件。
func TestLoadFromEnv_Compat(t *testing.T) {
	clearEnv(t)
	t.Setenv("HERALD_DB_DRIVER", "postgres")
	t.Setenv("HERALD_DB_DSN", "postgres://env-only")
	t.Setenv("HERALD_ADDR", ":6060")
	t.Setenv("HERALD_WORKERS", "6")
	t.Setenv("HERALD_LEASE", "45s")

	dir := t.TempDir()
	t.Chdir(dir)
	// 即使目录里有配置文件，LoadFromEnv 也不读。
	writeConfig(t, dir, "config.toml", "[server]\naddr = \":9999\"\n[db]\ndriver = \"postgres\"\ndsn = \"postgres://file\"\n")

	c, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv: %v", err)
	}
	if c.Addr != ":6060" || c.DBDSN != "postgres://env-only" {
		t.Fatalf("应只认 env: %+v", c)
	}
	if c.Workers != 6 || c.Lease != 45*time.Second {
		t.Fatalf("env 解析错误: %+v", c)
	}
}

// TestEnvEmptyFallsBack env 空串视为未设置（兼容旧行为）。
func TestEnvEmptyFallsBack(t *testing.T) {
	clearEnv(t)
	t.Setenv("HERALD_DB_DRIVER", "postgres")
	t.Setenv("HERALD_DB_DSN", "postgres://x")
	t.Setenv("HERALD_ADDR", "")
	t.Setenv("HERALD_WORKERS", "")
	c, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv: %v", err)
	}
	if c.Addr != ":8080" || c.Workers != 4 {
		t.Fatalf("空 env 应回退缺省: %+v", c)
	}
}

// TestLoad_ExampleFiles 随仓示例配置必须能加载且通过校验（防文档/示例漂移）。
func TestLoad_ExampleFiles(t *testing.T) {
	clearEnv(t)
	for _, name := range []string{"config.example.toml", "config.example.yaml"} {
		p := filepath.Join("..", "..", name)
		if _, err := os.Stat(p); err != nil {
			t.Skipf("示例文件 %s 不在（跳过）", p)
		}
		c, err := Load(p)
		if err != nil {
			t.Fatalf("Load(%s): %v", name, err)
		}
		if c.DBDriver == "" || c.DBDSN == "" {
			t.Fatalf("%s 应含必填 db 配置: %+v", name, c)
		}
		if c.LogFile == "" || c.LogMaxDays <= 0 {
			t.Fatalf("%s 应演示日志落盘配置: %+v", name, c)
		}
	}
}

func TestParseLogLevel(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"debug", "DEBUG"}, {"INFO", "INFO"}, {" Warn ", "WARN"}, {"error", "ERROR"},
	} {
		lvl, err := ParseLogLevel(tc.in)
		if err != nil || lvl.String() != tc.want {
			t.Errorf("ParseLogLevel(%q) = %v,%v，期望 %s", tc.in, lvl, err, tc.want)
		}
	}
	if _, err := ParseLogLevel("trace"); err == nil {
		t.Error("非法级别应报错")
	}
}

func TestMarketSourcesFromEnv(t *testing.T) {
	t.Setenv("HERALD_DB_DRIVER", "postgres")
	t.Setenv("HERALD_DB_DSN", "postgres://localhost/herald")
	t.Setenv("HERALD_MARKET_SOURCES", "https://git.example.com/acme/demo, https://gitee.com/MR-wind/herald")
	c, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv: %v", err)
	}
	if len(c.MarketSources) != 2 {
		t.Fatalf("MarketSources = %v，期望 2 条", c.MarketSources)
	}
	if c.MarketSources[0] != "https://git.example.com/acme/demo" || c.MarketSources[1] != "https://gitee.com/MR-wind/herald" {
		t.Fatalf("MarketSources = %v", c.MarketSources)
	}
}

func TestMarketSourcesUnsetIsNil(t *testing.T) {
	t.Setenv("HERALD_DB_DRIVER", "postgres")
	t.Setenv("HERALD_DB_DSN", "postgres://localhost/herald")
	t.Setenv("HERALD_MARKET_SOURCES", "")
	c, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv: %v", err)
	}
	if c.MarketSources != nil {
		t.Fatalf("未配置时应为 nil（用内置默认），实际 %v", c.MarketSources)
	}
}

func TestMarketRequireSignatureFromEnv(t *testing.T) {
	t.Setenv("HERALD_DB_DRIVER", "postgres")
	t.Setenv("HERALD_DB_DSN", "postgres://localhost/herald")
	t.Setenv("HERALD_MARKET_REQUIRE_SIGNATURE", "true")
	c, err := LoadFromEnv()
	if err != nil {
		t.Fatalf("LoadFromEnv: %v", err)
	}
	if !c.MarketRequireSignature {
		t.Fatal("HERALD_MARKET_REQUIRE_SIGNATURE=true 应生效")
	}
}

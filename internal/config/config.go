// Package config 加载运行配置：配置文件（TOML/YAML/JSON）> 环境变量 > 缺省值。
//
// 配置文件发现顺序：--config 显式路径 > HERALD_CONFIG 环境变量 >
// 自动发现 ./config.toml、./config.yaml、./config.yml、./config.json
// （按此顺序取第一个存在者，找不到时打一行提示并回退环境变量/缺省值）。
//
// 键名可用扁平点号（server.addr）或嵌套表（[server] addr=…），大小写不敏感，
// 由 spf13/viper 统一处理；环境变量沿用 HERALD_* 旧名。
// 文件里出现的键覆盖同名环境变量。完整键表见 docs/configuration.md。
package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// Config 是 herald 的运行配置。字段名与消费点保持稳定。
type Config struct {
	// Addr HTTP 监听地址（server.addr / HERALD_ADDR，默认 :8080）
	Addr string
	// DBDriver: postgres | mysql（db.driver / HERALD_DB_DRIVER）
	DBDriver string
	// DBDSN 数据库连接串（db.dsn / HERALD_DB_DSN）
	DBDSN string
	// PluginsDir 插件目录（plugins.dir / HERALD_PLUGINS_DIR，默认 ./plugins）
	PluginsDir string
	// MarketSources 预置的插件市场源地址（market.sources / HERALD_MARKET_SOURCES，逗号分隔）。
	// nil = 使用内置官方源（market.DefaultSources）；空数组 = 不预置任何源。
	MarketSources []string
	// MarketRequireSignature 要求市场来源的插件包必须带有效签名（market.require_signature /
	// HERALD_MARKET_REQUIRE_SIGNATURE，默认 false）。默认放宽的原因：市场从仓库源码现场
	// 重打包，源码树没有 SIGNATURE；需要供应链强校验的部署可打开。
	MarketRequireSignature bool
	// Workers worker 数量（queue.workers / HERALD_WORKERS，默认 4）
	Workers int
	// PollInterval outbox 轮询间隔（queue.poll_interval / HERALD_POLL_INTERVAL，默认 200ms）
	PollInterval time.Duration
	// AttemptTimeout 单次投递尝试超时（queue.attempt_timeout / HERALD_ATTEMPT_TIMEOUT，默认 15s）
	AttemptTimeout time.Duration
	// Lease 租约时长，必须 > AttemptTimeout（queue.lease / HERALD_LEASE，默认 60s）
	Lease time.Duration
	// MaxAttempts 单渠道最大尝试次数（queue.max_attempts / HERALD_MAX_ATTEMPTS，默认 5）
	MaxAttempts int
	// BaseBackoff 首次重试退避（queue.base_backoff / HERALD_BASE_BACKOFF，默认 2s）
	BaseBackoff time.Duration
	// MaxBackoff 退避上限（queue.max_backoff / HERALD_MAX_BACKOFF，默认 5m）
	MaxBackoff time.Duration
	// APIKey 非空时启用 Bearer 鉴权（auth.master_key / HERALD_API_KEY）
	APIKey string
	// LogLevel 日志级别 debug|info|warn|error（log.level / HERALD_LOG_LEVEL，默认 info）
	LogLevel string
	// LogFile 日志文件基路径，如 logs/herald.log；空 = 只打控制台
	//（log.file / HERALD_LOG_FILE）
	LogFile string
	// LogMaxDays 旧日志保留天数（含今天），0 = 永久保留
	//（log.max_days / HERALD_LOG_MAX_DAYS，默认 30）
	LogMaxDays int
	// RedisAddr Redis 地址（redis.addr / HERALD_REDIS_ADDR）。
	// 空 = 不启用 Redis：单实例内存行为，业务语义不变。
	RedisAddr string
	// RedisPassword Redis 密码（redis.password / HERALD_REDIS_PASSWORD）。
	RedisPassword string
	// RedisDB Redis DB 序号（redis.db / HERALD_REDIS_DB，默认 0）。
	RedisDB int
}

// keySpec 是一个配置键：配置文件键（扁平点号）与旧环境变量名的映射。
type keySpec struct {
	key string // 配置文件键，如 server.addr
	env string // 环境变量名，如 HERALD_ADDR
}

// 键表全集（与 docs/configuration.md、config.example.* 保持一致）。
var (
	kServerAddr = keySpec{"server.addr", "HERALD_ADDR"}
	kDBDriver   = keySpec{"db.driver", "HERALD_DB_DRIVER"}
	kDBDSN      = keySpec{"db.dsn", "HERALD_DB_DSN"}
	kPluginsDir = keySpec{"plugins.dir", "HERALD_PLUGINS_DIR"}
	kMarketSrc  = keySpec{"market.sources", "HERALD_MARKET_SOURCES"}
	kMarketSign = keySpec{"market.require_signature", "HERALD_MARKET_REQUIRE_SIGNATURE"}
	kWorkers    = keySpec{"queue.workers", "HERALD_WORKERS"}
	kPoll       = keySpec{"queue.poll_interval", "HERALD_POLL_INTERVAL"}
	kAttempt    = keySpec{"queue.attempt_timeout", "HERALD_ATTEMPT_TIMEOUT"}
	kLease      = keySpec{"queue.lease", "HERALD_LEASE"}
	kMaxAttempt = keySpec{"queue.max_attempts", "HERALD_MAX_ATTEMPTS"}
	kBaseBack   = keySpec{"queue.base_backoff", "HERALD_BASE_BACKOFF"}
	kMaxBack    = keySpec{"queue.max_backoff", "HERALD_MAX_BACKOFF"}
	kMasterKey  = keySpec{"auth.master_key", "HERALD_API_KEY"}
	kLogLevel   = keySpec{"log.level", "HERALD_LOG_LEVEL"}
	kLogFile    = keySpec{"log.file", "HERALD_LOG_FILE"}
	kLogDays    = keySpec{"log.max_days", "HERALD_LOG_MAX_DAYS"}
	kRedisAddr  = keySpec{"redis.addr", "HERALD_REDIS_ADDR"}
	kRedisPass  = keySpec{"redis.password", "HERALD_REDIS_PASSWORD"}
	kRedisDB    = keySpec{"redis.db", "HERALD_REDIS_DB"}
)

// knownKeys 是允许出现在配置文件里的全部键（拼错即报错，防静默失效）。
var knownKeys = map[string]bool{
	kServerAddr.key: true, kDBDriver.key: true, kDBDSN.key: true,
	kPluginsDir.key: true, kMarketSrc.key: true, kMarketSign.key: true, kWorkers.key: true, kPoll.key: true,
	kAttempt.key: true, kLease.key: true, kMaxAttempt.key: true,
	kBaseBack.key: true, kMaxBack.key: true, kMasterKey.key: true,
	kLogLevel.key: true, kLogFile.key: true, kLogDays.key: true,
	kRedisAddr.key: true, kRedisPass.key: true, kRedisDB.key: true,
}

// discoverFiles 自动发现顺序（取第一个存在者）。
var discoverFiles = []string{"config.toml", "config.yaml", "config.yml", "config.json"}

// supportedExts 支持的配置文件扩展名（viper 按扩展名分发解析器）。
var supportedExts = map[string]bool{"toml": true, "yaml": true, "yml": true, "json": true}

// Load 加载运行配置，优先级：配置文件 > 环境变量 > 缺省值。
//
// configFile 是显式指定的配置文件（--config）；空则取 HERALD_CONFIG 环境变量；
// 再空则自动发现 ./config.{toml,yaml,yml,json}。显式指定的文件不存在、
// 格式不支持或解析失败均返回错误（启动失败）；自动发现找不到只打一行提示，
// 回退环境变量/缺省值。
func Load(configFile string) (Config, error) {
	path := strings.TrimSpace(configFile)
	explicit := path != ""
	if !explicit {
		path = strings.TrimSpace(os.Getenv("HERALD_CONFIG"))
		explicit = path != ""
	}
	s := &source{}
	if explicit {
		v, err := readFile(path)
		if err != nil {
			return Config{}, err
		}
		s.file, s.filePath = v, path
	} else if p, ok := discover(); ok {
		v, err := readFile(p)
		if err != nil {
			return Config{}, err
		}
		s.file, s.filePath = v, p
	} else {
		fmt.Fprintln(os.Stderr, "config: 未发现 ./config.toml / config.yaml / config.yml / config.json，使用环境变量与缺省值")
	}
	return build(s)
}

// LoadFromEnv 仅从环境变量与缺省值加载（不含配置文件，兼容旧调用）。
func LoadFromEnv() (Config, error) {
	return build(&source{})
}

// ParseLogLevel 解析日志级别 debug|info|warn|error（大小写不敏感）。
func ParseLogLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return slog.LevelInfo, fmt.Errorf("config: log.level（HERALD_LOG_LEVEL）需为 debug|info|warn|error，得到 %q", s)
}

// discover 按 discoverFiles 顺序找第一个存在的配置文件。
func discover() (string, bool) {
	for _, name := range discoverFiles {
		if fi, err := os.Stat(name); err == nil && !fi.IsDir() {
			return name, true
		}
	}
	return "", false
}

// readFile 用 viper 读入配置文件（按扩展名分发 TOML/YAML/JSON），并拒绝未知键。
func readFile(path string) (*viper.Viper, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("config: 配置文件 %s 不存在或不可读: %w", path, err)
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("config: 配置文件 %s 是目录", path)
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	if !supportedExts[ext] {
		return nil, fmt.Errorf("config: 不支持的配置文件格式 %q（仅支持 toml/yaml/yml/json）：%s", ext, path)
	}
	v := viper.New()
	// 自行读字节并剥 BOM：Windows 记事本存 toml/yaml 会带 UTF-8 BOM，
	// 解析器会拒收 —— 对用户这是莫名其妙的启动失败。
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("config: 配置文件 %s 读取失败: %w", path, err)
	}
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	v.SetConfigType(ext)
	if err := v.ReadConfig(bytes.NewReader(raw)); err != nil {
		return nil, fmt.Errorf("config: 解析配置文件 %s 失败: %w", path, err)
	}
	for _, k := range v.AllKeys() {
		if !knownKeys[strings.ToLower(k)] {
			return nil, fmt.Errorf("config: 配置文件 %s 包含未知键 %q（键表见 docs/configuration.md）", path, k)
		}
	}
	return v, nil
}

// source 是配置值来源：可选的配置文件层 + 环境变量层 + 缺省值。
type source struct {
	file     *viper.Viper // nil = 无配置文件
	filePath string
}

// value 按 "配置文件 > 环境变量 > 缺省值" 取一个键，并给出来源描述（错误消息用）。
// 环境变量显式设为空串视为未设置（兼容旧行为）。
func (s *source) value(k keySpec, def string) (val, origin string) {
	if s.file != nil && s.file.IsSet(k.key) {
		return scalarString(s.file.Get(k.key)), fmt.Sprintf("配置文件 %s 的 %s", s.filePath, k.key)
	}
	if v, ok := os.LookupEnv(k.env); ok && v != "" {
		return v, fmt.Sprintf("环境变量 %s", k.env)
	}
	return def, "缺省值"
}

func (s *source) str(k keySpec, def string) string {
	v, _ := s.value(k, def)
	return v
}

func (s *source) intVal(k keySpec, def int) (int, error) {
	str, origin := s.value(k, strconv.Itoa(def))
	if origin == "缺省值" {
		return def, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(str))
	if err != nil {
		return 0, fmt.Errorf("config: %s = %q 不是合法整数", origin, str)
	}
	return n, nil
}

func (s *source) durVal(k keySpec, def time.Duration) (time.Duration, error) {
	str, origin := s.value(k, def.String())
	if origin == "缺省值" {
		return def, nil
	}
	d, err := time.ParseDuration(strings.TrimSpace(str))
	if err != nil {
		return 0, fmt.Errorf("config: %s = %q 不是合法时长（如 200ms、2s、5m）", origin, str)
	}
	return d, nil
}

// boolVal 按 "配置文件 > 环境变量 > 缺省值" 取布尔值（strconv.ParseBool 语义）。
func (s *source) boolVal(k keySpec, def bool) (bool, error) {
	str, origin := s.value(k, strconv.FormatBool(def))
	if origin == "缺省值" {
		return def, nil
	}
	v, err := strconv.ParseBool(strings.TrimSpace(str))
	if err != nil {
		return false, fmt.Errorf("config: %s = %q 不是合法布尔值（true/false、1/0）", origin, str)
	}
	return v, nil
}

// list 按 "配置文件 > 环境变量 > 缺省值" 取字符串列表；nil 表示未设置（由消费点用内置默认）。
// 配置文件里写数组（TOML/YAML），环境变量用逗号分隔；显式写空数组返回空列表（= 不预置）。
func (s *source) list(k keySpec) []string {
	if s.file != nil && s.file.IsSet(k.key) {
		raw := s.file.GetStringSlice(k.key)
		out := make([]string, 0, len(raw))
		for _, item := range raw {
			if v := strings.TrimSpace(item); v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	if raw, ok := os.LookupEnv(k.env); ok && strings.TrimSpace(raw) != "" {
		out := make([]string, 0, 2)
		for _, item := range strings.Split(raw, ",") {
			if v := strings.TrimSpace(item); v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	return nil
}

// scalarString 把 viper 读出的标量统一转字符串（JSON 数字是 float64 等）。
func scalarString(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case bool:
		return strconv.FormatBool(t)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		// JSON 数字是 float64；整数值去掉小数点（4 → "4"）。
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// build 按键表组装 Config 并校验。
func build(s *source) (Config, error) {
	var c Config
	var err error

	c.Addr = s.str(kServerAddr, ":8080")
	c.DBDriver = s.str(kDBDriver, "")
	c.DBDSN = s.str(kDBDSN, "")
	c.PluginsDir = s.str(kPluginsDir, "./plugins")
	c.MarketSources = s.list(kMarketSrc)
	if c.MarketRequireSignature, err = s.boolVal(kMarketSign, false); err != nil {
		return c, err
	}

	if c.Workers, err = s.intVal(kWorkers, 4); err != nil {
		return c, err
	}
	if c.PollInterval, err = s.durVal(kPoll, 200*time.Millisecond); err != nil {
		return c, err
	}
	if c.AttemptTimeout, err = s.durVal(kAttempt, 15*time.Second); err != nil {
		return c, err
	}
	if c.Lease, err = s.durVal(kLease, 60*time.Second); err != nil {
		return c, err
	}
	if c.MaxAttempts, err = s.intVal(kMaxAttempt, 5); err != nil {
		return c, err
	}
	if c.BaseBackoff, err = s.durVal(kBaseBack, 2*time.Second); err != nil {
		return c, err
	}
	if c.MaxBackoff, err = s.durVal(kMaxBack, 5*time.Minute); err != nil {
		return c, err
	}

	c.APIKey = s.str(kMasterKey, "")
	c.LogLevel = s.str(kLogLevel, "info")
	c.LogFile = s.str(kLogFile, "")
	if c.LogMaxDays, err = s.intVal(kLogDays, 30); err != nil {
		return c, err
	}

	c.RedisAddr = s.str(kRedisAddr, "")
	c.RedisPassword = s.str(kRedisPass, "")
	if c.RedisDB, err = s.intVal(kRedisDB, 0); err != nil {
		return c, err
	}

	if err := validate(c); err != nil {
		return c, err
	}
	return c, nil
}

// RedisEnabled 返回是否启用 Redis（redis.addr 非空）。
// 未启用 = 单实例内存行为，业务语义不变。
func (c Config) RedisEnabled() bool {
	return strings.TrimSpace(c.RedisAddr) != ""
}

// validate 语义校验（与历史约束一致：驱动/DSN 配对、workers ≥ 1、租约 > 尝试超时）。
func validate(c Config) error {
	switch c.DBDriver {
	case "postgres", "mysql":
		if c.DBDSN == "" {
			return fmt.Errorf("config: db.driver（HERALD_DB_DRIVER）=%s 需要 db.dsn（HERALD_DB_DSN）", c.DBDriver)
		}
	default:
		return fmt.Errorf("config: db.driver（HERALD_DB_DRIVER）必须是 postgres 或 mysql，得到 %q", c.DBDriver)
	}
	if c.Workers < 1 {
		return fmt.Errorf("config: queue.workers（HERALD_WORKERS）必须 >= 1")
	}
	if c.PollInterval <= 0 {
		return fmt.Errorf("config: queue.poll_interval（HERALD_POLL_INTERVAL）必须 > 0")
	}
	if c.AttemptTimeout <= 0 {
		return fmt.Errorf("config: queue.attempt_timeout（HERALD_ATTEMPT_TIMEOUT）必须 > 0")
	}
	if c.Lease <= c.AttemptTimeout {
		return fmt.Errorf("config: queue.lease（HERALD_LEASE）必须大于 queue.attempt_timeout（HERALD_ATTEMPT_TIMEOUT）")
	}
	if c.LogMaxDays < 0 {
		return fmt.Errorf("config: log.max_days（HERALD_LOG_MAX_DAYS）必须 >= 0")
	}
	if c.RedisDB < 0 {
		return fmt.Errorf("config: redis.db（HERALD_REDIS_DB）必须 >= 0，得到 %d", c.RedisDB)
	}
	if _, err := ParseLogLevel(c.LogLevel); err != nil {
		return err
	}
	return nil
}

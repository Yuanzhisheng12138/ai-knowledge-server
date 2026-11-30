// Package config 负责加载服务配置。
//
// 加载顺序为：内置默认值 -> YAML 文件 -> 环境变量，后者覆盖前者。
// 配置中不保存任何真实密钥，密钥一律从环境变量读取。
package config

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config 是服务运行所需的全部配置。
type Config struct {
	Server    ServerConfig    `yaml:"server"`
	Database  DatabaseConfig  `yaml:"database"`
	Storage   StorageConfig   `yaml:"storage"`
	S3        S3Config        `yaml:"s3"`
	Parser    ParserConfig    `yaml:"parser"`
	LLM       LLMConfig       `yaml:"llm"`
	Embedding EmbeddingConfig `yaml:"embedding"`
	Rerank    RerankConfig    `yaml:"rerank"`
	Retrieval RetrievalConfig `yaml:"retrieval"`
	Chunk     ChunkConfig     `yaml:"chunk"`
	JWT       JWTConfig       `yaml:"jwt"`
	Task      TaskConfig      `yaml:"task"`

	// JWTSecretGenerated 表示 JWT secret 是启动时随机生成的，
	// 调用方应打印警告提示生产环境显式配置。
	JWTSecretGenerated bool `yaml:"-"`
}

type ServerConfig struct {
	Port int    `yaml:"port"`
	Mode string `yaml:"mode"`
}

type DatabaseConfig struct {
	URL          string `yaml:"url"`
	MaxOpenConns int    `yaml:"max_open_conns"`
	MaxIdleConns int    `yaml:"max_idle_conns"`
}

type StorageConfig struct {
	LocalDir string `yaml:"local_dir"`
}

type S3Config struct {
	Endpoint  string `yaml:"endpoint"`
	Bucket    string `yaml:"bucket"`
	AccessKey string `yaml:"access_key"`
	SecretKey string `yaml:"secret_key"`
	Region    string `yaml:"region"`
	// UseSSL 为 nil 表示未显式配置，此时由 Endpoint 的 scheme 推断；
	// 显式配置（YAML 的 use_ssl 或环境变量 S3_USE_SSL）时以显式值为准。
	UseSSL *bool `yaml:"use_ssl"`
	// AutoCreateBucket 为 true 时启动阶段会幂等确保桶存在（默认 true）。
	AutoCreateBucket bool `yaml:"auto_create_bucket"`
}

// Configured 表示 S3 是否配置完成；未配置时使用本地目录回退。
func (c S3Config) Configured() bool {
	return c.Endpoint != "" && c.Bucket != ""
}

// NormalizeEndpoint 把 S3_ENDPOINT 规范化为 minio-go 需要的 host[:port]。
//
// 支持 "minio:9000"、"http://minio:9000"、"https://minio:9000" 三种写法，
// 会丢弃路径、查询参数与尾部斜杠。scheme 用于推断是否启用 TLS：
// https -> true，http / 无 scheme -> false；若显式配置了 UseSSL 则以显式值为准。
func (c S3Config) NormalizeEndpoint() (string, bool, error) {
	raw := strings.TrimSpace(c.Endpoint)
	if raw == "" {
		return "", false, fmt.Errorf("endpoint is empty")
	}

	secure := false
	if c.UseSSL != nil {
		secure = *c.UseSSL
	}

	var parsed *url.URL
	if strings.Contains(raw, "://") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", false, fmt.Errorf("parse endpoint %q: %w", raw, err)
		}
		switch strings.ToLower(u.Scheme) {
		case "http":
			if c.UseSSL == nil {
				secure = false
			}
		case "https":
			if c.UseSSL == nil {
				secure = true
			}
		default:
			return "", false, fmt.Errorf("unsupported scheme %q in %q (only http/https)", u.Scheme, raw)
		}
		parsed = u
	} else {
		// 没有 scheme 时先截掉路径/查询参数，再按 "//host[:port]" 解析以复用 URL 校验。
		trimmed := raw
		if i := strings.IndexAny(trimmed, "/?#"); i >= 0 {
			trimmed = trimmed[:i]
		}
		u, err := url.Parse("//" + trimmed)
		if err != nil {
			return "", false, fmt.Errorf("parse endpoint %q: %w", raw, err)
		}
		parsed = u
	}

	if parsed.User != nil {
		return "", false, fmt.Errorf("endpoint %q must not contain credentials", raw)
	}
	host := strings.TrimSpace(parsed.Host)
	if host == "" {
		return "", false, fmt.Errorf("endpoint %q has no host", raw)
	}
	return host, secure, nil
}

type ParserConfig struct {
	BaseURL        string `yaml:"base_url"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
}

// LLM API 协议风格。
const (
	LLMAPIStyleChat      = "chat"
	LLMAPIStyleResponses = "responses"
)

type LLMConfig struct {
	BaseURL string `yaml:"base_url"`
	APIKey  string `yaml:"api_key"`
	Model   string `yaml:"model"`
	// APIStyle 选择对话协议：chat（/chat/completions）或 responses（/responses）。
	APIStyle       string `yaml:"api_style"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
}

type EmbeddingConfig struct {
	BaseURL string `yaml:"base_url"`
	APIKey  string `yaml:"api_key"`
	Model   string `yaml:"model"`
	// Dim 是向量维度，必须与模型输出和数据库列 vector(N) 完全一致。
	Dim int `yaml:"dim"`
	// BatchSize 是单次请求的文本条数（默认 8）。
	BatchSize int `yaml:"batch_size"`
	// MaxRetries 是失败重试次数（默认 2，仅对网络错误/5xx/429 重试）。
	MaxRetries int `yaml:"max_retries"`
	// Version 写入 document_chunks.embedding_version，便于追踪模型版本。
	Version        string `yaml:"version"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
}

type RerankConfig struct {
	BaseURL string `yaml:"base_url"`
	APIKey  string `yaml:"api_key"`
	Model   string `yaml:"model"`
	// Required 为 true 时重排失败即返回错误；默认 false 时降级为原召回顺序。
	Required       bool `yaml:"required"`
	TimeoutSeconds int  `yaml:"timeout_seconds"`
}

// RetrievalConfig 是混合检索参数（文档 12.1 / 12.7）。
type RetrievalConfig struct {
	VectorTopK  int `yaml:"vector_top_k"`
	KeywordTopK int `yaml:"keyword_top_k"`
	FusionK     int `yaml:"fusion_k"`
	RerankTopN  int `yaml:"rerank_top_n"`
}

// ChunkConfig 控制文档切分（文档 12.7：512 tokens / 64 overlap）。
// MaxRunes > 0 时按 rune 预算覆盖 token 配置（高级用法）。
type ChunkConfig struct {
	SizeTokens    int `yaml:"size_tokens"`
	OverlapTokens int `yaml:"overlap_tokens"`
	MaxRunes      int `yaml:"max_runes"`
	OverlapRunes  int `yaml:"overlap_runes"`
}

type JWTConfig struct {
	Secret   string `yaml:"secret"`
	TTLHours int    `yaml:"ttl_hours"`
}

type TaskConfig struct {
	PollIntervalSeconds int `yaml:"poll_interval_seconds"`
}

// Default 返回本地开发可用的默认配置。
func Default() *Config {
	return &Config{
		Server: ServerConfig{Port: 8080, Mode: "debug"},
		Database: DatabaseConfig{
			URL:          "postgres://postgres:postgres@localhost:5432/ai_knowledge?sslmode=disable",
			MaxOpenConns: 20,
			MaxIdleConns: 5,
		},
		Storage: StorageConfig{LocalDir: "data"},
		S3:      S3Config{AutoCreateBucket: true},
		Parser:  ParserConfig{BaseURL: "http://localhost:8090", TimeoutSeconds: 120},
		LLM:     LLMConfig{APIStyle: LLMAPIStyleChat, TimeoutSeconds: 120},
		Embedding: EmbeddingConfig{
			Dim:            1024,
			BatchSize:      8,
			MaxRetries:     2,
			TimeoutSeconds: 30,
		},
		Rerank: RerankConfig{TimeoutSeconds: 30},
		Retrieval: RetrievalConfig{
			VectorTopK:  30,
			KeywordTopK: 30,
			FusionK:     60,
			RerankTopN:  5,
		},
		Chunk: ChunkConfig{SizeTokens: 512, OverlapTokens: 64},
		JWT:   JWTConfig{TTLHours: 72},
		Task:  TaskConfig{PollIntervalSeconds: 2},
	}
}

// Load 读取配置文件并应用环境变量覆盖。
//
// path 为空时依次尝试 CONFIG_FILE 环境变量与 configs/config.yaml；
// 文件不存在不算错误，直接使用默认值 + 环境变量。
func Load(path string) (*Config, error) {
	cfg := Default()

	if path == "" {
		path = os.Getenv("CONFIG_FILE")
	}
	if path == "" {
		path = "configs/config.yaml"
	}

	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("parse config %s: %w", path, err)
		}
	case os.IsNotExist(err):
		// 允许无配置文件启动
	default:
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}

	applyEnv(cfg)

	if err := normalizeLLMAPIStyle(cfg); err != nil {
		return nil, err
	}

	if cfg.JWT.Secret == "" {
		secret, err := randomSecret()
		if err != nil {
			return nil, fmt.Errorf("generate jwt secret: %w", err)
		}
		cfg.JWT.Secret = secret
		cfg.JWTSecretGenerated = true
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// normalizeLLMAPIStyle 统一大小写并校验协议取值。
func normalizeLLMAPIStyle(c *Config) error {
	style := strings.ToLower(strings.TrimSpace(c.LLM.APIStyle))
	if style == "" {
		style = LLMAPIStyleChat
	}
	switch style {
	case LLMAPIStyleChat, LLMAPIStyleResponses:
		c.LLM.APIStyle = style
		return nil
	default:
		return fmt.Errorf("invalid LLM_API_STYLE %q: must be one of %q or %q", c.LLM.APIStyle, LLMAPIStyleChat, LLMAPIStyleResponses)
	}
}

// Validate 校验关键配置项。
func (c *Config) Validate() error {
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		return fmt.Errorf("invalid server port: %d", c.Server.Port)
	}
	if c.Database.URL == "" {
		return fmt.Errorf("DATABASE_URL is required")
	}
	if c.Embedding.Dim <= 0 {
		return fmt.Errorf("EMBEDDING_DIM must be positive")
	}
	if c.S3.Endpoint != "" {
		if _, _, err := c.S3.NormalizeEndpoint(); err != nil {
			return fmt.Errorf("invalid S3_ENDPOINT: %w", err)
		}
	}
	switch c.LLM.APIStyle {
	case "", LLMAPIStyleChat, LLMAPIStyleResponses:
	default:
		return fmt.Errorf("invalid LLM_API_STYLE %q: must be one of %q or %q", c.LLM.APIStyle, LLMAPIStyleChat, LLMAPIStyleResponses)
	}
	return nil
}

// JWTTTL 返回 Token 有效期。
func (c *Config) JWTTTL() time.Duration {
	if c.JWT.TTLHours <= 0 {
		return 72 * time.Hour
	}
	return time.Duration(c.JWT.TTLHours) * time.Hour
}

// ParserTimeout 返回 Parser 调用超时。
func (c *Config) ParserTimeout() time.Duration {
	return secondsOrDefault(c.Parser.TimeoutSeconds, 120)
}

// LLMTimeout 返回 LLM 调用超时。
func (c *Config) LLMTimeout() time.Duration {
	return secondsOrDefault(c.LLM.TimeoutSeconds, 120)
}

// EmbeddingTimeout 返回 Embedding 调用超时。
func (c *Config) EmbeddingTimeout() time.Duration {
	return secondsOrDefault(c.Embedding.TimeoutSeconds, 30)
}

// RerankTimeout 返回 Rerank 调用超时。
func (c *Config) RerankTimeout() time.Duration {
	return secondsOrDefault(c.Rerank.TimeoutSeconds, 30)
}

// TaskPollInterval 返回任务轮询间隔。
func (c *Config) TaskPollInterval() time.Duration {
	return secondsOrDefault(c.Task.PollIntervalSeconds, 2)
}

func secondsOrDefault(v, def int) time.Duration {
	if v <= 0 {
		v = def
	}
	return time.Duration(v) * time.Second
}

func randomSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func applyEnv(c *Config) {
	setString(&c.Database.URL, "DATABASE_URL")
	setInt(&c.Database.MaxOpenConns, "DATABASE_MAX_OPEN_CONNS")
	setInt(&c.Database.MaxIdleConns, "DATABASE_MAX_IDLE_CONNS")

	setString(&c.Storage.LocalDir, "STORAGE_LOCAL_DIR")
	setString(&c.S3.Endpoint, "S3_ENDPOINT")
	setString(&c.S3.Bucket, "S3_BUCKET")
	setString(&c.S3.AccessKey, "S3_ACCESS_KEY")
	setString(&c.S3.SecretKey, "S3_SECRET_KEY")
	setString(&c.S3.Region, "S3_REGION")
	if v, ok := os.LookupEnv("S3_USE_SSL"); ok {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			if b, err := strconv.ParseBool(trimmed); err == nil {
				c.S3.UseSSL = &b
			}
		}
	}
	if v, ok := os.LookupEnv("S3_AUTO_CREATE_BUCKET"); ok {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			if b, err := strconv.ParseBool(trimmed); err == nil {
				c.S3.AutoCreateBucket = b
			}
		}
	}

	setString(&c.Parser.BaseURL, "PARSER_BASE_URL")
	setInt(&c.Parser.TimeoutSeconds, "PARSER_TIMEOUT_SECONDS")

	setString(&c.LLM.BaseURL, "LLM_BASE_URL")
	setString(&c.LLM.APIKey, "LLM_API_KEY")
	setString(&c.LLM.Model, "LLM_MODEL")
	setString(&c.LLM.APIStyle, "LLM_API_STYLE")
	setInt(&c.LLM.TimeoutSeconds, "LLM_TIMEOUT_SECONDS")

	setString(&c.Embedding.BaseURL, "EMBEDDING_BASE_URL")
	setString(&c.Embedding.APIKey, "EMBEDDING_API_KEY")
	setString(&c.Embedding.Model, "EMBEDDING_MODEL")
	setInt(&c.Embedding.Dim, "EMBEDDING_DIM")
	setInt(&c.Embedding.BatchSize, "EMBEDDING_BATCH_SIZE")
	setInt(&c.Embedding.MaxRetries, "EMBEDDING_MAX_RETRIES")
	setString(&c.Embedding.Version, "EMBEDDING_VERSION")
	setInt(&c.Embedding.TimeoutSeconds, "EMBEDDING_TIMEOUT_SECONDS")

	setString(&c.Rerank.BaseURL, "RERANK_BASE_URL")
	setString(&c.Rerank.APIKey, "RERANK_API_KEY")
	setString(&c.Rerank.Model, "RERANK_MODEL")
	if v, ok := os.LookupEnv("RERANK_REQUIRED"); ok {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			if b, err := strconv.ParseBool(trimmed); err == nil {
				c.Rerank.Required = b
			}
		}
	}
	setInt(&c.Rerank.TimeoutSeconds, "RERANK_TIMEOUT_SECONDS")

	setInt(&c.Retrieval.VectorTopK, "RETRIEVAL_VECTOR_TOP_K")
	setInt(&c.Retrieval.KeywordTopK, "RETRIEVAL_KEYWORD_TOP_K")
	setInt(&c.Retrieval.FusionK, "RETRIEVAL_FUSION_K")
	setInt(&c.Retrieval.RerankTopN, "RETRIEVAL_RERANK_TOP_N")

	setInt(&c.Chunk.SizeTokens, "CHUNK_SIZE_TOKENS")
	setInt(&c.Chunk.OverlapTokens, "CHUNK_OVERLAP_TOKENS")
	setInt(&c.Chunk.MaxRunes, "CHUNK_MAX_RUNES")
	setInt(&c.Chunk.OverlapRunes, "CHUNK_OVERLAP_RUNES")

	setString(&c.JWT.Secret, "JWT_SECRET")
	setInt(&c.JWT.TTLHours, "JWT_TTL_HOURS")

	setInt(&c.Server.Port, "SERVER_PORT")
	setString(&c.Server.Mode, "SERVER_MODE")
	setInt(&c.Task.PollIntervalSeconds, "TASK_POLL_INTERVAL_SECONDS")
}

// setString 用非空环境变量覆盖配置；空值视为未设置，避免 .env 中的空占位符
// 意外清空 YAML 配置。
func setString(dst *string, key string) {
	v, ok := os.LookupEnv(key)
	if !ok {
		return
	}
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return
	}
	*dst = trimmed
}

func setInt(dst *int, key string) {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return
	}
	*dst = n
}

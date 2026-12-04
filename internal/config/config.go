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
	Vision    VisionConfig    `yaml:"vision"`
	Embedding EmbeddingConfig `yaml:"embedding"`
	Rerank    RerankConfig    `yaml:"rerank"`
	Retrieval RetrievalConfig `yaml:"retrieval"`
	Grafana   GrafanaConfig   `yaml:"grafana"`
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

// VisionConfig 决定「监控截图 -> 结构化观测证据」的视觉模型接入方式。
//
// BaseURL / APIKey 留空时自动回落到 LLM 的配置：多数 OpenAI 兼容网关
// 同时提供多模态模型，无需重复配置地址与密钥。
type VisionConfig struct {
	BaseURL string `yaml:"base_url"`
	APIKey  string `yaml:"api_key"`
	// Model 是多模态模型名，默认 qwen3.5-ocr（可解析图表与表格并输出 JSON）。
	Model string `yaml:"model"`
	// MaxImageBytes 是单张图片体积上限（默认 8 MiB）。
	MaxImageBytes int64 `yaml:"max_image_bytes"`
	// MaxImagesPerMessage 是单条提问允许附带的截图数量（默认 3）。
	MaxImagesPerMessage int `yaml:"max_images_per_message"`
	// TimeoutSeconds 是单次视觉调用超时（默认 60 秒）。
	TimeoutSeconds int `yaml:"timeout_seconds"`
	// AllowLinkFetch 为 true 时，面板链接会被下载成图片再走视觉解析。
	// 关闭时链接只作为文本参考传给对话模型，避免服务端发起任意请求。
	AllowLinkFetch bool `yaml:"allow_link_fetch"`
	// AllowedHosts 是链接下载的主机白名单（支持子域，如 grafana.example.com）。
	AllowedHosts []string `yaml:"allowed_hosts"`
	// RenderWidth / RenderHeight 是把面板地址转成 render 出图时的宽高（默认 1200x700）。
	RenderWidth  int `yaml:"render_width"`
	RenderHeight int `yaml:"render_height"`
}

// GrafanaConfig 控制「面板链接 -> Grafana API 取数」。
//
// AllowedHosts 为空时回落到 VISION_ALLOWED_HOSTS：两者通常是同一批内部监控域名。
type GrafanaConfig struct {
	MiniDashboardSharedOrigins []string `yaml:"mini_dashboard_shared_origins"`
	AnonymousPrivateOrigins    []string `yaml:"anonymous_private_origins"`
	MCPURL                     string   `yaml:"mcp_url"`
	MCPToken                   string   `yaml:"mcp_token"`
	MCPTargets                 string   `yaml:"mcp_targets"`
	MCPScopes                  string   `yaml:"mcp_scopes"`
	MCPAnonymousURL            string   `yaml:"mcp_anonymous_url"`
	MCPUpstreamAuth            bool     `yaml:"mcp_upstream_auth_configured"`
	// Token 是只读 token（可选）；Grafana 开放匿名访问时留空即可。
	Token string `yaml:"token"`
	// AllowedHosts 是允许请求的 Grafana 主机（支持子域）。
	AllowedHosts []string `yaml:"allowed_hosts"`
	// TimeoutSeconds 是单次 API 调用超时。
	TimeoutSeconds int `yaml:"timeout_seconds"`
	// MaxPanels 是单次最多读取的面板数（默认 20）。
	MaxPanels int `yaml:"max_panels"`
	// MaxQueries 是单次最多执行的查询语句数（默认 50）。
	MaxQueries int `yaml:"max_queries"`
	// MaxDataPoints 是每个查询的最大采样点数（默认 200）。
	MaxDataPoints int `yaml:"max_data_points"`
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
		Vision: VisionConfig{
			Model:               "qwen3.5-ocr",
			MaxImageBytes:       8 << 20,
			MaxImagesPerMessage: 3,
			TimeoutSeconds:      60,
			RenderWidth:         1200,
			RenderHeight:        700,
		},
		Retrieval: RetrievalConfig{
			VectorTopK:  30,
			KeywordTopK: 30,
			FusionK:     60,
			RerankTopN:  5,
		},
		Grafana: GrafanaConfig{TimeoutSeconds: 30, MaxPanels: 20, MaxQueries: 50, MaxDataPoints: 200},
		Chunk:   ChunkConfig{SizeTokens: 512, OverlapTokens: 64},
		JWT:     JWTConfig{TTLHours: 72},
		Task:    TaskConfig{PollIntervalSeconds: 2},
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

// VisionResolved 返回补齐回落值后的视觉配置。
//
// BaseURL / APIKey 未单独配置时复用 LLM 的取值：同一个 OpenAI 兼容网关
// 通常同时暴露对话模型与多模态模型。
func (c *Config) VisionResolved() VisionConfig {
	out := c.Vision
	if strings.TrimSpace(out.BaseURL) == "" {
		out.BaseURL = c.LLM.BaseURL
	}
	if strings.TrimSpace(out.APIKey) == "" {
		out.APIKey = c.LLM.APIKey
	}
	if strings.TrimSpace(out.Model) == "" {
		out.Model = "qwen3.5-ocr"
	}
	if out.MaxImageBytes <= 0 {
		out.MaxImageBytes = 8 << 20
	}
	if out.MaxImagesPerMessage <= 0 {
		out.MaxImagesPerMessage = 3
	}
	if out.TimeoutSeconds <= 0 {
		out.TimeoutSeconds = 60
	}
	if out.RenderWidth <= 0 {
		out.RenderWidth = 1200
	}
	if out.RenderHeight <= 0 {
		out.RenderHeight = 700
	}
	return out
}

// GrafanaResolved 返回补齐回落值后的 Grafana 配置。
func (c *Config) GrafanaResolved() GrafanaConfig {
	out := c.Grafana
	if len(out.AllowedHosts) == 0 {
		out.AllowedHosts = c.VisionResolved().AllowedHosts
	}
	if out.TimeoutSeconds <= 0 {
		out.TimeoutSeconds = 30
	}
	if out.MaxPanels <= 0 {
		out.MaxPanels = 20
	}
	if out.MaxQueries <= 0 {
		out.MaxQueries = 50
	}
	if out.MaxDataPoints <= 0 {
		out.MaxDataPoints = 200
	}
	return out
}

// VisionTimeout 返回视觉解析调用超时。
func (c *Config) VisionTimeout() time.Duration {
	return time.Duration(c.VisionResolved().TimeoutSeconds) * time.Second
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

	setString(&c.Vision.BaseURL, "VISION_BASE_URL")
	setString(&c.Vision.APIKey, "VISION_API_KEY")
	setString(&c.Vision.Model, "VISION_MODEL")
	setInt64(&c.Vision.MaxImageBytes, "VISION_MAX_IMAGE_BYTES")
	setInt(&c.Vision.MaxImagesPerMessage, "VISION_MAX_IMAGES_PER_MESSAGE")
	setInt(&c.Vision.TimeoutSeconds, "VISION_TIMEOUT_SECONDS")
	setBool(&c.Vision.AllowLinkFetch, "VISION_ALLOW_LINK_FETCH")
	setCSV(&c.Vision.AllowedHosts, "VISION_ALLOWED_HOSTS")
	setString(&c.Grafana.Token, "GRAFANA_TOKEN")
	setString(&c.Grafana.MCPURL, "GRAFANA_MCP_URL")
	setString(&c.Grafana.MCPToken, "GRAFANA_MCP_TOKEN")
	setString(&c.Grafana.MCPTargets, "GRAFANA_MCP_TARGETS")
	setString(&c.Grafana.MCPScopes, "GRAFANA_MCP_SCOPES")
	setString(&c.Grafana.MCPAnonymousURL, "GRAFANA_MCP_ANONYMOUS_URL")
	setBool(&c.Grafana.MCPUpstreamAuth, "GRAFANA_MCP_UPSTREAM_AUTH_CONFIGURED")
	setCSV(&c.Grafana.AllowedHosts, "GRAFANA_ALLOWED_HOSTS")
	setCSV(&c.Grafana.AnonymousPrivateOrigins, "GRAFANA_ANONYMOUS_PRIVATE_ORIGINS")
	setCSV(&c.Grafana.MiniDashboardSharedOrigins, "GRAFANA_MINI_DASHBOARD_SHARED_ORIGINS")
	setInt(&c.Grafana.TimeoutSeconds, "GRAFANA_TIMEOUT_SECONDS")
	setInt(&c.Grafana.MaxPanels, "GRAFANA_MAX_PANELS")
	setInt(&c.Grafana.MaxQueries, "GRAFANA_MAX_QUERIES")
	setInt(&c.Grafana.MaxDataPoints, "GRAFANA_MAX_DATA_POINTS")
	setInt(&c.Vision.RenderWidth, "VISION_RENDER_WIDTH")
	setInt(&c.Vision.RenderHeight, "VISION_RENDER_HEIGHT")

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

func setInt64(dst *int64, key string) {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return
	}
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil {
		return
	}
	*dst = n
}

func setBool(dst *bool, key string) {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		return
	}
	*dst = b
}

// setCSV 解析逗号分隔的列表，忽略空项。
func setCSV(dst *[]string, key string) {
	v, ok := os.LookupEnv(key)
	if !ok || strings.TrimSpace(v) == "" {
		return
	}
	items := make([]string, 0, 4)
	for _, part := range strings.Split(v, ",") {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			items = append(items, trimmed)
		}
	}
	if len(items) > 0 {
		*dst = items
	}
}

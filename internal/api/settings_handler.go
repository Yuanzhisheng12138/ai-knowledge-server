package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// modelEndpoint 是只读的模型端点视图：不含任何密钥。
type modelEndpoint struct {
	// Kind 为 llm / embedding / rerank / vision。
	Kind string `json:"kind"`
	// Label 是展示用的中文名。
	Label string `json:"label"`
	// Configured 表示该端点已配置可用。
	Configured bool `json:"configured"`
	// Model 是模型名。
	Model string `json:"model"`
	// BaseURL 已脱敏：只保留 scheme+host，用于判断是本地还是外部网关。
	BaseURL string `json:"base_url"`
	// Location 为 local（compose 内部服务）/ external（外部地址）/ unset。
	Location string `json:"location"`
	// Detail 是该端点的补充说明（维度、协议风格、超时等）。
	Detail []string `json:"detail"`
	// Note 是配置缺失时的提示。
	Note string `json:"note,omitempty"`
}

type modelSettingsResponse struct {
	Models []modelEndpoint `json:"models"`
	// Retrieval 是检索与切分参数。
	Retrieval map[string]int `json:"retrieval"`
	// Secrets 列出密钥是否已注入（只报布尔，不回显内容）。
	Secrets map[string]bool `json:"secrets"`
}

// modelSettings 返回后端实际生效的模型配置（只读，密钥一律不回显）。
//
// 前端设置页曾长期显示“待接入”占位，与实际生效的 xinference 配置不符，
// 这里提供一个只读视图，让运维能看到真正跑的是哪个模型。
func (s *Server) modelSettings(c *gin.Context) {
	cfg := s.Config
	vision := cfg.VisionResolved()

	models := []modelEndpoint{
		{
			Kind:       "llm",
			Label:      "对话模型",
			Configured: cfg.LLM.BaseURL != "" && cfg.LLM.Model != "",
			Model:      cfg.LLM.Model,
			BaseURL:    sanitizeEndpoint(cfg.LLM.BaseURL),
			Location:   endpointLocation(cfg.LLM.BaseURL),
			Detail: []string{
				"协议：" + defaultIfEmpty(cfg.LLM.APIStyle, "chat"),
				"用于生成带引用溯源的回答",
			},
			Note: missingNote(cfg.LLM.BaseURL == "" || cfg.LLM.Model == "", "LLM_BASE_URL / LLM_MODEL 未配置，对话会退化为本地回显"),
		},
		{
			Kind:       "embedding",
			Label:      "向量模型",
			Configured: cfg.Embedding.BaseURL != "" && cfg.Embedding.Model != "",
			Model:      cfg.Embedding.Model,
			BaseURL:    sanitizeEndpoint(cfg.Embedding.BaseURL),
			Location:   endpointLocation(cfg.Embedding.BaseURL),
			Detail: []string{
				strconv.Itoa(cfg.Embedding.Dim) + " 维",
				"批量 " + strconv.Itoa(cfg.Embedding.BatchSize) + " 条/请求",
				"用于文档入库与检索的向量计算",
			},
			Note: missingNote(cfg.Embedding.BaseURL == "" || cfg.Embedding.Model == "", "EMBEDDING_BASE_URL / EMBEDDING_MODEL 未配置，向量检索不可用"),
		},
		{
			Kind:       "rerank",
			Label:      "重排模型",
			Configured: cfg.Rerank.BaseURL != "" && cfg.Rerank.Model != "",
			Model:      cfg.Rerank.Model,
			BaseURL:    sanitizeEndpoint(cfg.Rerank.BaseURL),
			Location:   endpointLocation(cfg.Rerank.BaseURL),
			Detail: []string{
				"保留前 " + strconv.Itoa(cfg.Retrieval.RerankTopN) + " 条",
				"失败处理：" + ternary(cfg.Rerank.Required, "直接报错", "降级为融合顺序"),
			},
			Note: missingNote(cfg.Rerank.BaseURL == "" || cfg.Rerank.Model == "", "RERANK_BASE_URL 未配置，重排步骤会被跳过"),
		},
		{
			Kind:       "vision",
			Label:      "视觉模型",
			Configured: vision.BaseURL != "" && vision.Model != "",
			Model:      vision.Model,
			BaseURL:    sanitizeEndpoint(vision.BaseURL),
			Location:   endpointLocation(vision.BaseURL),
			Detail: []string{
				"单图上限 " + strconv.Itoa(int(vision.MaxImageBytes/(1<<20))) + " MiB",
				"单条消息最多 " + strconv.Itoa(vision.MaxImagesPerMessage) + " 个附件",
				"用于解析监控截图",
			},
			Note: missingNote(vision.BaseURL == "" || vision.Model == "", "视觉模型未配置，截图会被保存但不会解析"),
		},
	}

	c.JSON(http.StatusOK, modelSettingsResponse{
		Models: models,
		Retrieval: map[string]int{
			"vector_top_k":   cfg.Retrieval.VectorTopK,
			"keyword_top_k":  cfg.Retrieval.KeywordTopK,
			"fusion_k":       cfg.Retrieval.FusionK,
			"rerank_top_n":   cfg.Retrieval.RerankTopN,
			"chunk_tokens":   cfg.Chunk.SizeTokens,
			"overlap_tokens": cfg.Chunk.OverlapTokens,
		},
		Secrets: map[string]bool{
			"LLM_API_KEY":       cfg.LLM.APIKey != "",
			"EMBEDDING_API_KEY": cfg.Embedding.APIKey != "",
			"RERANK_API_KEY":    cfg.Rerank.APIKey != "",
			"VISION_API_KEY":    vision.APIKey != "",
		},
	})
}

// sanitizeEndpoint 去掉可能出现在 URL 里的凭证与路径，只保留 scheme://host。
// 端点是内部地址还是外部网关，看 host 就够；完整路径没有展示价值。
func sanitizeEndpoint(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if i := strings.Index(raw, "://"); i >= 0 {
		scheme := raw[:i+3]
		rest := raw[i+3:]
		if j := strings.IndexAny(rest, "/?#"); j >= 0 {
			rest = rest[:j]
		}
		if k := strings.LastIndex(rest, "@"); k >= 0 {
			rest = rest[k+1:]
		}
		return scheme + rest
	}
	if j := strings.IndexAny(raw, "/?#"); j >= 0 {
		return raw[:j]
	}
	return raw
}

// endpointLocation 判断端点是 compose 内部服务还是外部地址。
func endpointLocation(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "unset"
	}
	host := sanitizeEndpoint(raw)
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	host = strings.ToLower(host)
	for _, local := range []string{"xinference", "parser", "minio", "postgres", "server", "worker", "web", "nginx", "localhost", "127.0.0.1"} {
		if host == local || strings.HasPrefix(host, local+":") || strings.HasPrefix(host, local+".") {
			return "local"
		}
	}
	return "external"
}

func missingNote(missing bool, note string) string {
	if missing {
		return note
	}
	return ""
}

func defaultIfEmpty(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func ternary(cond bool, a, b string) string {
	if cond {
		return a
	}
	return b
}

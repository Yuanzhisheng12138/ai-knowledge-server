// Command api 启动 ai-knowledge-server HTTP 服务。
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/api"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/auth"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/chat"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/db"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/document"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/embedding"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/knowledge"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/llm"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/logging"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/observation"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rag"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rerank"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/retrieval"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/storage"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
	"github.com/rs/zerolog"
	"gorm.io/gorm"
)

func main() {
	cfg, err := config.Load("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		os.Exit(1)
	}
	log := logging.New(cfg.Server.Mode)
	if cfg.JWTSecretGenerated {
		log.Warn().Msg("JWT_SECRET is empty, generated an ephemeral secret; tokens will be invalid after restart")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	gormDB, err := db.Open(ctx, cfg.Database.URL, db.Options{
		MaxOpenConns: cfg.Database.MaxOpenConns,
		MaxIdleConns: cfg.Database.MaxIdleConns,
	})
	if err != nil {
		log.Fatal().Err(err).Msg("failed to connect database")
	}
	defer func() {
		if err := db.Close(gormDB); err != nil {
			log.Error().Err(err).Msg("failed to close database")
		}
	}()

	checkEmbeddingDimension(ctx, gormDB, cfg.Embedding.Dim, log)

	store, err := storage.New(cfg.S3, cfg.Storage.LocalDir)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to initialize storage")
	}
	if cfg.S3.Configured() {
		log.Info().Str("bucket", cfg.S3.Bucket).Msg("using S3 storage")
		if ensurer, ok := store.(storage.BucketEnsurer); ok {
			ensurer.EnsureBucket(ctx, log)
		}
	} else {
		log.Info().Str("dir", cfg.Storage.LocalDir).Msg("S3 not configured, using local storage")
	}

	parser := document.NewHTTPParser(cfg.Parser)
	embedder := embedding.NewOpenAIEmbedder(cfg.Embedding, &http.Client{Timeout: cfg.EmbeddingTimeout()})
	reranker := rerank.NewOpenAI(cfg.Rerank, &http.Client{Timeout: cfg.RerankTimeout()})

	llmHTTPClient := &http.Client{Timeout: cfg.LLMTimeout()}
	var chatClient llm.Client
	switch {
	case cfg.LLM.BaseURL == "" || cfg.LLM.APIKey == "":
		log.Warn().Msg("LLM_BASE_URL or LLM_API_KEY is empty, chat will use local echo fallback")
		chatClient = llm.NewEcho()
	case cfg.LLM.APIStyle == config.LLMAPIStyleResponses:
		log.Info().Str("api_style", config.LLMAPIStyleResponses).Msg("using OpenAI Responses API")
		chatClient = llm.NewResponses(cfg.LLM, llmHTTPClient)
	default:
		log.Info().Str("api_style", config.LLMAPIStyleChat).Msg("using OpenAI chat completions API")
		chatClient = llm.NewOpenAI(cfg.LLM, llmHTTPClient)
	}

	if !parser.Configured() {
		log.Warn().Msg("PARSER_BASE_URL is empty, document ingestion will fail")
	}
	if !embedder.Configured() {
		log.Warn().Msg("EMBEDDING_BASE_URL is empty, vector indexing and vector search are disabled")
	}
	if !reranker.Configured() {
		log.Info().Msg("RERANK_BASE_URL is empty, rerank step is skipped")
	}

	visionCfg := cfg.VisionResolved()
	visionAnalyzer := vision.NewOpenAI(visionCfg, &http.Client{Timeout: cfg.VisionTimeout()})
	switch {
	case !visionAnalyzer.Configured():
		log.Warn().Msg("视觉模型未配置（VISION_BASE_URL / VISION_MODEL 为空），提问附带的截图会被保存但不会解析")
	default:
		log.Info().
			Str("model", visionAnalyzer.Model()).
			Bool("link_fetch", visionCfg.AllowLinkFetch).
			Msg("vision analyzer enabled for chat screenshots")
	}
	grafanaCfg := cfg.GrafanaResolved()
	panelClient := grafana.New(grafanaCfg)
	grafanaMCP, err := grafana.NewMCP(grafanaCfg, panelClient)
	if err != nil {
		log.Fatal().Err(err).Msg("invalid Grafana MCP configuration")
	}
	if !grafanaCfg.MCPUpstreamAuth && grafanaCfg.Token == "" {
		panelClient, err = panelClient.WithAnonymousTransport(grafanaCfg.AnonymousPrivateOrigins, grafanaCfg.MiniDashboardSharedOrigins...)
		if err != nil {
			log.Fatal().Err(err).Msg("invalid anonymous Grafana private routes")
		}
		grafanaMCP = grafanaMCP.WithAnonymousClient(panelClient)
		log.Info().Int("private_routes", len(grafanaCfg.AnonymousPrivateOrigins)).Msg("anonymous Grafana queries enabled")
	}
	observationService := observation.NewService(gormDB, store, visionAnalyzer, panelClient, visionCfg, log)

	kbService := knowledge.NewService(gormDB)
	docService := document.NewService(gormDB, store, kbService, document.DefaultMaxUploadBytes)
	chatService := chat.NewService(gormDB, kbService, observationService)
	retrievalService := retrieval.NewService(gormDB, embedder, retrieval.Config{
		VectorTopK:  cfg.Retrieval.VectorTopK,
		KeywordTopK: cfg.Retrieval.KeywordTopK,
		FusionK:     cfg.Retrieval.FusionK,
		RerankTopN:  cfg.Retrieval.RerankTopN,
	}, log)
	ragService := rag.NewService(retrievalService, reranker, chatClient, rag.Config{
		RerankTopN:     cfg.Retrieval.RerankTopN,
		RerankRequired: cfg.Rerank.Required,
	}, log)

	router := api.NewRouter(api.Deps{
		Config:        cfg,
		Log:           log,
		DB:            gormDB,
		Auth:          auth.NewManager(cfg.JWT.Secret, cfg.JWTTTL()),
		Knowledge:     kbService,
		Documents:     docService,
		Retrieval:     retrievalService,
		RAG:           ragService,
		Chat:          chatService,
		Observations:  observationService,
		GrafanaMCP:    grafanaMCP,
		GrafanaRouter: chatClient,
	})

	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Server.Port),
		Handler:           router,
		ReadHeaderTimeout: 10 * time.Second,
	}

	serveErr := make(chan error, 1)
	go func() {
		log.Info().Int("port", cfg.Server.Port).Msg("api server started")
		serveErr <- srv.ListenAndServe()
	}()

	select {
	case <-ctx.Done():
		log.Info().Msg("shutdown signal received")
	case err := <-serveErr:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatal().Err(err).Msg("api server stopped unexpectedly")
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error().Err(err).Msg("graceful shutdown failed")
	}
	log.Info().Msg("api server stopped")
}

// checkEmbeddingDimension 对比数据库列维度与 EMBEDDING_DIM，不一致时明确报错。
// 维度不一致会让写入与检索失败，必须迁移或修改配置，因此不能静默继续。
func checkEmbeddingDimension(ctx context.Context, gormDB *gorm.DB, want int, log zerolog.Logger) {
	actual, err := db.EmbeddingColumnDimension(ctx, gormDB)
	if err != nil {
		log.Warn().Err(err).Msg("无法读取 document_chunks.embedding 维度，跳过启动校验")
		return
	}
	if actual == 0 {
		log.Warn().Msg("未检测到 document_chunks.embedding 的向量维度，请确认已执行迁移 0002_embedding_dim_1024")
		return
	}
	if actual != want {
		log.Error().
			Int("db_dimension", actual).
			Int("config_dimension", want).
			Msg("向量维度不一致：数据库列 embedding 的维度与 EMBEDDING_DIM 不同，请执行对应迁移或修改配置，否则向量写入与检索都会失败")
		return
	}
	log.Info().Int("dimension", actual).Msg("向量维度校验通过")
}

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
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/knowledge"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/llm"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/logging"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rag"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rerank"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/retrieval"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/storage"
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

	kbService := knowledge.NewService(gormDB)
	docService := document.NewService(gormDB, store, kbService, document.DefaultMaxUploadBytes)
	chatService := chat.NewService(gormDB, kbService)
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
		Config:    cfg,
		Log:       log,
		DB:        gormDB,
		Auth:      auth.NewManager(cfg.JWT.Secret, cfg.JWTTTL()),
		Knowledge: kbService,
		Documents: docService,
		Retrieval: retrievalService,
		RAG:       ragService,
		Chat:      chatService,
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

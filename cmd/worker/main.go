// Command worker 启动文档处理任务 worker。
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/chunk"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/db"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/document"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/embedding"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/logging"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/rag"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/storage"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/task"
)

func main() {
	cfg, err := config.Load("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		os.Exit(1)
	}
	log := logging.New(cfg.Server.Mode)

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

	parser := document.NewHTTPParser(cfg.Parser)
	if !parser.Configured() {
		log.Warn().Msg("PARSER_BASE_URL is empty, document ingestion will fail")
	}
	embedder := embedding.NewOpenAIEmbedder(cfg.Embedding, &http.Client{Timeout: cfg.EmbeddingTimeout()})
	if !embedder.Configured() {
		log.Warn().Msg("EMBEDDING_BASE_URL is empty, ingested documents will end in failed state")
	}

	ingester := rag.NewIngester(
		gormDB,
		parser,
		store,
		embedder,
		chunk.Config{MaxRunes: 800, OverlapRunes: 100, MinRunes: 80},
		cfg.Embedding.Dim,
		log,
	)

	handler := func(ctx context.Context, t *model.DocumentTask) error {
		switch t.Type {
		case model.TaskTypeIngest:
			return ingester.Ingest(ctx, t.DocumentID)
		default:
			return fmt.Errorf("task: unknown task type %q", t.Type)
		}
	}

	worker := task.NewWorker(gormDB, handler, cfg.TaskPollInterval(), log)
	if err := worker.Run(ctx); err != nil {
		log.Fatal().Err(err).Msg("task worker stopped unexpectedly")
	}
}

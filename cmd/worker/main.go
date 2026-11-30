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

	if actual, err := db.EmbeddingColumnDimension(ctx, gormDB); err != nil {
		log.Warn().Err(err).Msg("无法读取 document_chunks.embedding 维度，跳过启动校验")
	} else if actual > 0 && actual != cfg.Embedding.Dim {
		log.Error().
			Int("db_dimension", actual).
			Int("config_dimension", cfg.Embedding.Dim).
			Msg("向量维度不一致：数据库列 embedding 的维度与 EMBEDDING_DIM 不同，请执行对应迁移或修改配置，否则向量写入会失败")
	}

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
		chunkingConfig(cfg.Chunk),
		rag.EmbeddingMeta{
			Model:     cfg.Embedding.Model,
			Version:   cfg.Embedding.Version,
			Dimension: cfg.Embedding.Dim,
		},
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

// chunkingConfig 把配置转换为切分预算：默认按 token，MaxRunes>0 时用 rune 覆盖。
func chunkingConfig(cfg config.ChunkConfig) rag.ChunkingConfig {
	out := rag.ChunkingConfig{
		Tokens: chunk.TokenConfig{Size: cfg.SizeTokens, Overlap: cfg.OverlapTokens},
	}
	if cfg.MaxRunes > 0 {
		overlap := cfg.OverlapRunes
		if overlap < 0 {
			overlap = 0
		}
		out.Runes = chunk.Config{
			MaxRunes:     cfg.MaxRunes,
			OverlapRunes: overlap,
			MinRunes:     cfg.MaxRunes / 10,
		}
	}
	return out
}

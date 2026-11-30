// Command migrate 执行 migrations 目录下的 SQL 迁移。
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/db"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/logging"
)

func main() {
	dir := flag.String("dir", "migrations", "migration directory")
	flag.Parse()

	cfg, err := config.Load("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "load config: %v\n", err)
		os.Exit(1)
	}
	log := logging.New(cfg.Server.Mode)

	ctx := context.Background()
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

	if err := db.RunMigrations(ctx, gormDB, *dir); err != nil {
		log.Fatal().Err(err).Msg("migration failed")
	}
	log.Info().Str("dir", *dir).Msg("migrations applied")
}

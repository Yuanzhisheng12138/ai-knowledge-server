package db

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gorm.io/gorm"
)

// RunMigrations 按文件名顺序执行 dir 下的 *.up.sql，并记录到 schema_migrations。
//
// 说明：迁移文件由人工维护，脚本中不包含函数体等含分号的复杂语句，
// 因此这里按分号简单拆分即可满足当前需求。
func RunMigrations(ctx context.Context, gormDB *gorm.DB, dir string) error {
	if _, err := gormDB.DB(); err != nil {
		return fmt.Errorf("migrations: get sql.DB: %w", err)
	}

	if err := gormDB.WithContext(ctx).Exec(`
CREATE TABLE IF NOT EXISTS schema_migrations (
    version TEXT PRIMARY KEY,
    applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
)`).Error; err != nil {
		return fmt.Errorf("migrations: create schema_migrations: %w", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("migrations: read dir %s: %w", dir, err)
	}

	var files []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".up.sql") {
			continue
		}
		files = append(files, e.Name())
	}
	sort.Strings(files)

	for _, name := range files {
		var applied int
		if err := gormDB.WithContext(ctx).
			Raw(`SELECT count(*) FROM schema_migrations WHERE version = ?`, name).
			Scan(&applied).Error; err != nil {
			return fmt.Errorf("migrations: check %s: %w", name, err)
		}
		if applied > 0 {
			continue
		}

		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("migrations: read %s: %w", name, err)
		}
		statements := splitStatements(string(data))
		if len(statements) == 0 {
			continue
		}

		err = gormDB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			for i, stmt := range statements {
				if err := tx.Exec(stmt).Error; err != nil {
					return fmt.Errorf("statement %d: %w", i+1, err)
				}
			}
			return tx.Exec(`INSERT INTO schema_migrations (version) VALUES (?)`, name).Error
		})
		if err != nil {
			return fmt.Errorf("migrations: apply %s: %w", name, err)
		}
	}
	return nil
}

// splitStatements 去除整行 SQL 注释并按分号拆分。
func splitStatements(script string) []string {
	var cleaned strings.Builder
	for _, line := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "--") {
			continue
		}
		cleaned.WriteString(line)
		cleaned.WriteString("\n")
	}

	var out []string
	for _, part := range strings.Split(cleaned.String(), ";") {
		if stmt := strings.TrimSpace(part); stmt != "" {
			out = append(out, stmt)
		}
	}
	return out
}

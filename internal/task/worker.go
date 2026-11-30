// Package task 提供基于 PostgreSQL 的异步任务轮询骨架。
package task

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"gorm.io/gorm"
)

const maxAttempts = 3

// Handler 处理单条任务。返回 nil 表示成功，否则任务标记为失败/待重试。
type Handler func(ctx context.Context, t *model.DocumentTask) error

// Worker 轮询 document_tasks 表并执行任务。
type Worker struct {
	db       *gorm.DB
	handler  Handler
	interval time.Duration
	log      zerolog.Logger
}

// NewWorker 创建任务 worker。
func NewWorker(db *gorm.DB, handler Handler, interval time.Duration, log zerolog.Logger) *Worker {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	return &Worker{db: db, handler: handler, interval: interval, log: log}
}

// Run 阻塞轮询，直到 ctx 结束。
func (w *Worker) Run(ctx context.Context) error {
	w.log.Info().Dur("interval", w.interval).Msg("task worker started")
	ticker := time.NewTicker(w.interval)
	defer ticker.Stop()

	for {
		// 尽量消费队列，避免积压时每个 tick 只处理一条。
		for {
			processed, err := w.processOne(ctx)
			if err != nil {
				w.log.Error().Err(err).Msg("task worker iteration failed")
				break
			}
			if !processed {
				break
			}
		}

		select {
		case <-ctx.Done():
			w.log.Info().Msg("task worker stopped")
			return nil
		case <-ticker.C:
		}
	}
}

// processOne 使用 FOR UPDATE SKIP LOCKED 领取一条任务。
func (w *Worker) processOne(ctx context.Context) (bool, error) {
	var t model.DocumentTask
	err := w.db.WithContext(ctx).Raw(`
UPDATE document_tasks
SET status = ?, attempts = attempts + 1, updated_at = now()
WHERE id = (
    SELECT id FROM document_tasks
    WHERE status = ?
    ORDER BY created_at
    FOR UPDATE SKIP LOCKED
    LIMIT 1
)
RETURNING *`, model.TaskStatusProcessing, model.TaskStatusPending).Scan(&t).Error
	if err != nil {
		return false, fmt.Errorf("task: claim: %w", err)
	}
	if t.ID == uuid.Nil {
		return false, nil
	}

	if err := w.handle(ctx, &t); err != nil {
		w.log.Error().Err(err).Str("task_id", t.ID.String()).Str("type", t.Type).Msg("task failed")
		status := model.TaskStatusFailed
		if t.Attempts < maxAttempts {
			status = model.TaskStatusPending
		}
		if updateErr := w.db.WithContext(context.WithoutCancel(ctx)).
			Model(&model.DocumentTask{}).
			Where("id = ?", t.ID).
			Updates(map[string]any{
				"status":        status,
				"error_message": truncate(err.Error(), 2000),
				"updated_at":    gorm.Expr("now()"),
			}).Error; updateErr != nil {
			w.log.Error().Err(updateErr).Str("task_id", t.ID.String()).Msg("failed to persist task failure")
		}
		return true, nil
	}

	if err := w.db.WithContext(context.WithoutCancel(ctx)).
		Model(&model.DocumentTask{}).
		Where("id = ?", t.ID).
		Updates(map[string]any{
			"status":        model.TaskStatusDone,
			"error_message": "",
			"updated_at":    gorm.Expr("now()"),
		}).Error; err != nil {
		return true, fmt.Errorf("task: mark done: %w", err)
	}
	return true, nil
}

func (w *Worker) handle(ctx context.Context, t *model.DocumentTask) error {
	if w.handler == nil {
		return errors.New("task: no handler registered")
	}
	return w.handler(ctx, t)
}

func truncate(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "..."
}

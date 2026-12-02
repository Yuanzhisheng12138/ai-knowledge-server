package chat

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/db"
	"github.com/google/uuid"
)

// 使用真实外键验证所有权及级联删除，测试数据在事务中回滚。
func TestDeleteSessionIntegration(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" || testing.Short() {
		t.Skip("TEST_DATABASE_URL required")
	}
	ctx := context.Background()
	database, err := db.Open(ctx, dsn, db.Options{MaxOpenConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(database)
	tx := database.Begin()
	if tx.Error != nil {
		t.Fatal(tx.Error)
	}
	defer tx.Rollback()
	user, kb, conv, msg := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	statements := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users(id,username,password_hash) VALUES(?,?, 'x')`, []any{user, "delete-test-" + user.String()}},
		{`INSERT INTO knowledge_bases(id,name,owner_id) VALUES(?,'delete-test',?)`, []any{kb, user}},
		{`INSERT INTO conversations(id,knowledge_base_id,user_id) VALUES(?,?,?)`, []any{conv, kb, user}},
		{`INSERT INTO messages(id,conversation_id,role) VALUES(?,?,'user')`, []any{msg, conv}},
		{`INSERT INTO message_attachments(message_id,kind) VALUES(?,'link')`, []any{msg}},
		{`INSERT INTO message_citations(message_id,document_id,chunk_id) VALUES(?,?,?)`, []any{msg, uuid.New(), uuid.New()}},
	}
	for _, s := range statements {
		if err := tx.Exec(s.sql, s.args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	service := NewService(tx, nil, nil)
	if err := service.DeleteSession(ctx, uuid.New(), conv); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other user: %v", err)
	}
	var count int64
	tx.Table("messages").Where("id=?", msg).Count(&count)
	if count != 1 {
		t.Fatal("unauthorized delete changed messages")
	}
	if err := service.DeleteSession(ctx, user, conv); err != nil {
		t.Fatal(err)
	}
	for table, condition := range map[string]string{"conversations": "id", "messages": "conversation_id", "message_attachments": "message_id", "message_citations": "message_id"} {
		id := conv
		if condition == "message_id" {
			id = msg
		}
		if err := tx.Table(table).Where(condition+"=?", id).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("orphan records: %s", table)
		}
	}
	if err := service.DeleteSession(ctx, user, conv); !errors.Is(err, ErrNotFound) {
		t.Fatalf("repeat delete: %v", err)
	}
}

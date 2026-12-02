package retrieval

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/db"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// TestKeywordSearchIntegration 需要真实 PostgreSQL（含 migrations 中的表结构）：
//
//	TEST_DATABASE_URL='postgres://user:pass@127.0.0.1:5432/ai_knowledge?sslmode=disable' \
//	  go test ./internal/retrieval -run Integration -v
//
// 未设置 TEST_DATABASE_URL（或使用 -short）时自动跳过；测试在事务内写入并回滚，
// 不会污染现有数据。
func TestKeywordSearchIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in -short mode")
	}
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL is not set")
	}

	ctx := context.Background()
	gormDB, err := db.Open(ctx, dsn, db.Options{MaxOpenConns: 2})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer db.Close(gormDB)

	tx := gormDB.Begin()
	if tx.Error != nil {
		t.Fatalf("begin: %v", tx.Error)
	}
	defer tx.Rollback()

	suffix := uuid.NewString()[:8]
	var userID, kbID, docID string
	if err := tx.Raw(`INSERT INTO users (username, password_hash, display_name)
		VALUES (?, 'x', 'it') RETURNING id`, "it_retrieval_"+suffix).Scan(&userID).Error; err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if err := tx.Raw(`INSERT INTO knowledge_bases (name, description, owner_id)
		VALUES ('it-kb', '', ?) RETURNING id`, userID).Scan(&kbID).Error; err != nil {
		t.Fatalf("insert knowledge base: %v", err)
	}
	if err := tx.Raw(`INSERT INTO documents (knowledge_base_id, filename, status)
		VALUES (?, 'faults.md', 'ready') RETURNING id`, kbID).Scan(&docID).Error; err != nil {
		t.Fatalf("insert document: %v", err)
	}
	kbUUID, err := uuid.Parse(kbID)
	if err != nil {
		t.Fatalf("parse knowledge base id: %v", err)
	}

	// page = 0 表示无页码（Markdown 等），page = 3 模拟有页码的 PDF。
	chunks := []struct {
		content string
		page    int
	}{
		{"储能设备故障码说明", 0},
		{"故障码 E001", 0},
		{"电池组过压。请检查 BMS 通信与采样线束，必要时联系运维。", 0},
		{"故障码 E002", 0},
		{"逆变器过温。确认风扇运行正常并清理散热片，避免长期高温降额。", 3},
	}
	for i, c := range chunks {
		if err := tx.Exec(`INSERT INTO document_chunks (document_id, knowledge_base_id, chunk_index, content, page)
			VALUES (?, ?, ?, ?, ?)`, docID, kbID, i, c.content, c.page).Error; err != nil {
			t.Fatalf("insert chunk %d: %v", i, err)
		}
	}

	svc := NewService(tx, nil, Config{}, zerolog.Nop())

	tests := []struct {
		query       string
		wantAtLeast int
		wantPage    func(t *testing.T, content string, page *int)
	}{
		{
			query: "逆变器过温", wantAtLeast: 1,
			wantPage: func(t *testing.T, content string, page *int) {
				if page == nil || *page != 3 {
					t.Fatalf("chunk %q page = %v, want 3", content, page)
				}
			},
		},
		{
			query: "E002", wantAtLeast: 1,
			wantPage: func(t *testing.T, content string, page *int) {
				if page != nil {
					t.Fatalf("chunk %q page = %v, want nil", content, *page)
				}
			},
		},
		{
			// 关键回归：英文词 + 中文词必须按 OR 召回，而不是 AND 后 0 条。
			query: "E002 逆变器过温", wantAtLeast: 2,
			wantPage: func(t *testing.T, content string, page *int) {
				if strings.Contains(content, "逆变器过温") {
					if page == nil || *page != 3 {
						t.Fatalf("chunk %q page = %v, want 3", content, page)
					}
					return
				}
				if page != nil {
					t.Fatalf("chunk %q page = %v, want nil", content, *page)
				}
			},
		},
		{
			query: "E001 电池组过压怎么处理", wantAtLeast: 1,
			wantPage: func(t *testing.T, content string, page *int) {
				if page != nil {
					t.Fatalf("chunk %q page = %v, want nil", content, *page)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.query, func(t *testing.T) {
			searchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()

			results, err := svc.KeywordSearch(searchCtx, kbUUID, tc.query, 10)
			if err != nil {
				t.Fatalf("search %q: %v", tc.query, err)
			}
			if len(results) < tc.wantAtLeast {
				t.Fatalf("search %q returned %d rows, want >= %d", tc.query, len(results), tc.wantAtLeast)
			}
			for _, r := range results {
				t.Logf("query=%q score=%.4f page=%v content=%q", tc.query, r.Score, pageText(r.Page), r.Content)
				if tc.wantPage != nil {
					tc.wantPage(t, r.Content, r.Page)
				}
			}
		})
	}

	t.Run("exact event identity", func(t *testing.T) {
		for index, content := range []string{
			"device_type_code=118; device_type=Copia-TAL-60kW; event_level=Fault; BUS imbalance",
			"device_type_code=1180; device_type=Copia-TAL-60kW-Pro; event_level=Fault; other model",
		} {
			if err := tx.Exec(`INSERT INTO document_chunks(document_id,knowledge_base_id,chunk_index,content,page) VALUES(?,?,?,?,0)`, docID, kbID, 100+index, content).Error; err != nil {
				t.Fatal(err)
			}
		}
		for _, query := range []string{"Copia-TAL-60kW", "device_type_code=118", "device_type_code=999 Copia-TAL-60kW"} {
			results, err := svc.Search(ctx, kbUUID, query, 5)
			if err != nil {
				t.Fatal(err)
			}
			if len(results) != 1 || !strings.Contains(results[0].Content, "device_type_code=118;") {
				t.Fatalf("query %q wrong results: %+v", query, results)
			}
		}
	})

}

func pageText(page *int) any {
	if page == nil {
		return nil
	}
	return *page
}

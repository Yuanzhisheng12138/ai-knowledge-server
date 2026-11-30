// Command eval 对检索接口做离线评估：读取 JSONL 测试集，输出 Recall@K、MRR、nDCG@10。
//
// 用法：
//
//	go run ./cmd/eval \
//	  --base-url http://localhost:8080 \
//	  --token "$TOKEN" \
//	  --kb-id <knowledge-base-id> \
//	  --dataset scripts/eval/sample_dataset.jsonl \
//	  --top-k 10
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/eval"
)

type testCase struct {
	Question            string   `json:"question"`
	ExpectedDocumentIDs []string `json:"expected_document_ids"`
	ExpectedChunkIDs    []string `json:"expected_chunk_ids"`
}

type searchItem struct {
	ChunkID    string `json:"chunk_id"`
	DocumentID string `json:"document_id"`
}

type searchResponse struct {
	Items []searchItem `json:"items"`
}

func main() {
	dataset := flag.String("dataset", "scripts/eval/sample_dataset.jsonl", "JSONL 测试集路径")
	baseURL := flag.String("base-url", "http://localhost:8080", "服务地址")
	token := flag.String("token", os.Getenv("EVAL_TOKEN"), "Bearer Token（默认读取 EVAL_TOKEN）")
	kbID := flag.String("kb-id", "", "知识库 ID")
	topK := flag.Int("top-k", 10, "检索返回条数（同时作为 Recall@K 的 K）")
	timeout := flag.Duration("timeout", 30*time.Second, "单次请求超时")
	flag.Parse()

	if *kbID == "" {
		fmt.Fprintln(os.Stderr, "--kb-id is required")
		os.Exit(2)
	}

	cases, err := readDataset(*dataset)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read dataset: %v\n", err)
		os.Exit(1)
	}
	if len(cases) == 0 {
		fmt.Fprintln(os.Stderr, "dataset is empty")
		os.Exit(1)
	}

	client := &http.Client{Timeout: *timeout}
	url := strings.TrimRight(*baseURL, "/") + "/api/v1/knowledge-bases/" + *kbID + "/search"

	var docSum, chunkSum accumulator
	for i, tc := range cases {
		items, err := search(client, url, *token, tc.Question, *topK)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[%d] %s: %v\n", i+1, tc.Question, err)
			os.Exit(1)
		}

		docIDs := make([]string, 0, len(items))
		chunkIDs := make([]string, 0, len(items))
		for _, item := range items {
			docIDs = append(docIDs, item.DocumentID)
			chunkIDs = append(chunkIDs, item.ChunkID)
		}

		fmt.Printf("[%d] %s\n", i+1, tc.Question)
		if len(tc.ExpectedDocumentIDs) > 0 {
			docSum.add(docIDs, tc.ExpectedDocumentIDs, *topK)
			docSum.print("  docs ")
		}
		if len(tc.ExpectedChunkIDs) > 0 {
			chunkSum.add(chunkIDs, tc.ExpectedChunkIDs, *topK)
			chunkSum.print("  chunks")
		}
	}

	fmt.Printf("\n=== summary (K=%d) ===\n", *topK)
	docSum.summary("documents")
	if chunkSum.count > 0 {
		chunkSum.summary("chunks")
	}
}

func readDataset(path string) ([]testCase, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var cases []testCase
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var tc testCase
		if err := json.Unmarshal([]byte(line), &tc); err != nil {
			return nil, fmt.Errorf("invalid JSONL line %q: %w", line, err)
		}
		if strings.TrimSpace(tc.Question) == "" {
			continue
		}
		cases = append(cases, tc)
	}
	return cases, scanner.Err()
}

func search(client *http.Client, url, token, question string, topK int) ([]searchItem, error) {
	body, err := json.Marshal(map[string]any{"query": question, "top_k": topK})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return nil, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(buf.String()))
	}

	var parsed searchResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	return parsed.Items, nil
}

type accumulator struct {
	count     int
	recallSum float64
	mrrSum    float64
	ndcgSum   float64
	lastR     float64
	lastMRR   float64
	lastN     float64
}

func (a *accumulator) add(retrieved, expected []string, k int) {
	a.count++
	a.lastR = eval.RecallAtK(expected, retrieved, k)
	a.lastMRR = eval.ReciprocalRank(expected, retrieved)
	a.lastN = eval.NDCGAtK(expected, retrieved, 10)
	a.recallSum += a.lastR
	a.mrrSum += a.lastMRR
	a.ndcgSum += a.lastN
}

func (a *accumulator) print(prefix string) {
	fmt.Printf("%s Recall@K=%.3f MRR=%.3f nDCG@10=%.3f\n", prefix, a.lastR, a.lastMRR, a.lastN)
}

func (a *accumulator) summary(label string) {
	n := float64(a.count)
	fmt.Printf("%s: Recall@K=%.3f MRR=%.3f nDCG@10=%.3f (n=%d)\n",
		label, a.recallSum/n, a.mrrSum/n, a.ndcgSum/n, a.count)
}

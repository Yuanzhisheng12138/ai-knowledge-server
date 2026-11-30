package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
)

func TestResponsesChat(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("path = %q, want /v1/responses", r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-key" {
			t.Errorf("authorization = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("accept = %q", got)
		}

		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		var req responsesRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if req.Model != "deepseek-flash" {
			t.Errorf("model = %q", req.Model)
		}
		if req.Stream {
			t.Error("stream = true, want false")
		}
		if req.Instructions != "你是助手。" {
			t.Errorf("instructions = %q", req.Instructions)
		}
		if len(req.Input) != 2 {
			t.Fatalf("input len = %d, want 2", len(req.Input))
		}
		if req.Input[0].Role != "user" || req.Input[0].Content != "你好" {
			t.Errorf("input[0] = %+v", req.Input[0])
		}
		if req.Input[1].Role != "assistant" || req.Input[1].Content != "在的" {
			t.Errorf("input[1] = %+v", req.Input[1])
		}

		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{
			"id": "resp_1",
			"status": "completed",
			"output": [
				{"type": "reasoning", "content": [{"type": "reasoning_text", "text": "忽略我"}]},
				{"type": "message", "content": [
					{"type": "output_text", "text": "你"},
					{"type": "output_text", "text": "好"}
				]}
			]
		}`)
	}))
	defer server.Close()

	client := NewResponses(config.LLMConfig{
		BaseURL: server.URL + "/v1",
		APIKey:  "test-key",
		Model:   "deepseek-flash",
	}, server.Client())

	answer, err := client.Chat(context.Background(), []Message{
		{Role: "system", Content: "你是助手。"},
		{Role: "user", Content: "你好"},
		{Role: "assistant", Content: "在的"},
	})
	if err != nil {
		t.Fatalf("chat: %v", err)
	}
	if answer != "你好" {
		t.Fatalf("answer = %q, want 你好", answer)
	}
}

func TestResponsesChatStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" {
			t.Errorf("path = %q", r.URL.Path)
		}
		if got := r.Header.Get("Accept"); got != "text/event-stream" {
			t.Errorf("accept = %q", got)
		}
		var req responsesRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if !req.Stream {
			t.Error("stream = false, want true")
		}

		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_1\"}}\n\n")
		fmt.Fprint(w, "event: response.in_progress\ndata: {\"type\":\"response.in_progress\"}\n\n")
		fmt.Fprint(w, "event: response.output_item.added\ndata: {\"type\":\"response.output_item.added\",\"item\":{\"id\":\"msg_1\"}}\n\n")
		fmt.Fprint(w, "event: response.content_part.added\ndata: {\"type\":\"response.content_part.added\",\"content_index\":0}\n\n")
		fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"你\"}\n\n")
		fmt.Fprint(w, ": keep-alive comment\n\n")
		fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"好\"}\n\n")
		fmt.Fprint(w, "event: response.output_text.done\ndata: {\"type\":\"response.output_text.done\",\"text\":\"你好\"}\n\n")
		fmt.Fprint(w, "event: response.some.unknown\ndata: {\"type\":\"response.some.unknown\",\"extra\":{\"nested\":true}}\n\n")
		fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"usage\":{\"input_tokens\":3,\"output_tokens\":2}}}\n\n")
	}))
	defer server.Close()

	client := NewResponses(config.LLMConfig{
		BaseURL: server.URL + "/v1",
		APIKey:  "test-key",
		Model:   "deepseek-flash",
	}, server.Client())

	var got strings.Builder
	err := client.ChatStream(context.Background(), []Message{
		{Role: "system", Content: "你是助手。"},
		{Role: "user", Content: "你好"},
	}, func(delta string) error {
		got.WriteString(delta)
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if got.String() != "你好" {
		t.Fatalf("streamed content = %q, want 你好", got.String())
	}
}

func TestResponsesChatStreamFailed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"部分\"}\n\n")
		fmt.Fprint(w, "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"message\":\"model overloaded\"}}}\n\n")
	}))
	defer server.Close()

	client := NewResponses(config.LLMConfig{
		BaseURL: server.URL + "/v1",
		APIKey:  "test-key",
		Model:   "deepseek-flash",
	}, server.Client())

	var got strings.Builder
	err := client.ChatStream(context.Background(), []Message{{Role: "user", Content: "hi"}}, func(delta string) error {
		got.WriteString(delta)
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "model overloaded") {
		t.Fatalf("err = %v, want model overloaded", err)
	}
	if got.String() != "部分" {
		t.Fatalf("partial content = %q, want 部分", got.String())
	}
}

func TestResponsesChatStreamErrorEvent(t *testing.T) {
	tests := []struct {
		name string
		body string
		want string
	}{
		{
			name: "type error with message",
			body: "event: error\ndata: {\"type\":\"error\",\"message\":\"invalid api key\"}\n\n",
			want: "invalid api key",
		},
		{
			name: "type error with nested error",
			body: "event: error\ndata: {\"type\":\"error\",\"error\":{\"message\":\"rate limited\",\"code\":\"429\"}}\n\n",
			want: "rate limited",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()

			client := NewResponses(config.LLMConfig{
				BaseURL: server.URL + "/v1",
				APIKey:  "test-key",
				Model:   "deepseek-flash",
			}, server.Client())

			err := client.ChatStream(context.Background(), []Message{{Role: "user", Content: "hi"}}, func(string) error {
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestResponsesChatNonStreamErrorStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"bad key"}}`)
	}))
	defer server.Close()

	client := NewResponses(config.LLMConfig{
		BaseURL: server.URL + "/v1",
		APIKey:  "test-key",
		Model:   "deepseek-flash",
	}, server.Client())

	if _, err := client.Chat(context.Background(), []Message{{Role: "user", Content: "hi"}}); err == nil ||
		!strings.Contains(err.Error(), "401") {
		t.Fatalf("err = %v, want 401", err)
	}
}

func TestResponsesChatStreamIgnoresUnknownEvents(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// 只有未知事件，没有 delta：不应报错，也不应产生内容。
		fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"new_field\":\"ignored\"}\n\n")
		fmt.Fprint(w, "event: response.audio.delta\ndata: {\"type\":\"response.audio.delta\",\"delta\":\"ignored\"}\n\n")
		fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n")
	}))
	defer server.Close()

	client := NewResponses(config.LLMConfig{
		BaseURL: server.URL + "/v1",
		APIKey:  "test-key",
		Model:   "deepseek-flash",
	}, server.Client())

	var got strings.Builder
	err := client.ChatStream(context.Background(), []Message{{Role: "user", Content: "hi"}}, func(delta string) error {
		got.WriteString(delta)
		return nil
	})
	if err != nil {
		t.Fatalf("stream: %v", err)
	}
	if got.Len() != 0 {
		t.Fatalf("content = %q, want empty", got.String())
	}
}

func TestResponsesClientNotConfigured(t *testing.T) {
	client := NewResponses(config.LLMConfig{}, nil)
	if client.Configured() {
		t.Fatal("expected not configured")
	}
	if _, err := client.Chat(context.Background(), nil); err != ErrNotConfigured {
		t.Fatalf("err = %v, want ErrNotConfigured", err)
	}
}

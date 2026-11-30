GO ?= go
BIN_DIR := bin

.PHONY: all build build-api build-worker build-migrate build-eval run run-worker eval test lint vet fmt tidy migrate clean docker

all: build

build: build-api build-worker build-migrate

build-api:
	$(GO) build -o $(BIN_DIR)/api ./cmd/api

build-worker:
	$(GO) build -o $(BIN_DIR)/worker ./cmd/worker

build-migrate:
	$(GO) build -o $(BIN_DIR)/migrate ./cmd/migrate

build-eval:
	$(GO) build -o $(BIN_DIR)/eval ./cmd/eval

run:
	$(GO) run ./cmd/api

run-worker:
	$(GO) run ./cmd/worker

# 用法：make eval KB_ID=... TOKEN=... DATASET=scripts/eval/sample_dataset.jsonl
eval:
	$(GO) run ./cmd/eval --kb-id "$(KB_ID)" --token "$(TOKEN)" --dataset "$(or $(DATASET),scripts/eval/sample_dataset.jsonl)" --top-k "$(or $(TOP_K),10)"

# 需要 DATABASE_URL；执行 migrations/*.up.sql
migrate:
	$(GO) run ./cmd/migrate

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

lint: vet

fmt:
	$(GO) fmt ./...

tidy:
	$(GO) mod tidy

docker:
	docker build -t ai-knowledge-server:dev .

clean:
	rm -rf $(BIN_DIR)

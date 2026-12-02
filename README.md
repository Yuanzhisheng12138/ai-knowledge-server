# ai-knowledge-server

AI 知识库服务的 Go 后端，采用**模块化单体**架构，同时承担：用户与权限、知识库管理、文档生命周期、异步处理、RAG 编排、向量/关键词检索、模型调用与 SSE 流式输出。

本仓库是 `web` / `parser` / `deploy` 三个仓库并行开发时约定的**共享 API 契约 v1**的服务端实现，契约见 [docs/api-contract.md](docs/api-contract.md)。契约字段不得随意修改。

## 技术栈

- Go 1.23+ / Gin / GORM
- PostgreSQL + pgvector
- S3 兼容对象存储（MinIO 客户端），未配置时回退本地目录
- JWT（Bearer）鉴权
- OpenAI 兼容的 LLM / Embedding / Rerank HTTP 接口
- SSE（Server-Sent Events）流式回答

## 容器构建

`Dockerfile` 在 builder 阶段执行 `go mod download`。默认使用 `GOPROXY=https://goproxy.cn,direct`，
以适配无法直连 `proxy.golang.org` 的网络；需要其他代理时可覆盖：

```bash
docker build --build-arg GOPROXY=https://proxy.golang.org,direct -t ai-knowledge-server:latest .
```

`GOSUMDB=off` 只关闭校验和数据库查询，`go.sum` 仍会校验依赖内容。

## 架构

```mermaid
flowchart LR
    Client[Web / API Client] -->|REST + SSE| API[cmd/api<br/>Gin HTTP]
    API --> Auth[auth<br/>JWT / bcrypt]
    API --> KB[knowledge]
    API --> Doc[document]
    API --> Chat[chat]
    API --> RAG[rag]
    RAG --> Ret[retrieval<br/>pgvector + FTS]
    RAG --> Rerank[rerank]
    RAG --> LLM[llm]
    Doc --> Store[storage<br/>S3 / local]
    Doc --> Parser[parser service]
    API --> DB[(PostgreSQL + pgvector)]
    Ret --> DB
    Worker[cmd/worker] --> Tasks[task]
    Tasks --> Ingest[rag.Ingest]
    Ingest --> Parser
    Ingest --> Embedding[embedding]
    Ingest --> Store
    Ingest --> DB
```

请求链路：

- **文档入库**：上传 -> 保存对象存储 -> 创建 `documents` + `document_tasks` -> worker 领取任务 -> parser 解析 -> chunk 切分 -> embedding -> 写入 `document_chunks` -> 文档状态 `ready`。
- **问答**：向量召回 + 关键词召回 -> RRF 融合去重 -> rerank（取 top 5）-> 组装 Prompt -> LLM 流式生成 -> SSE 推送 `citations` / `delta` / `done`。

## 目录结构

```
cmd/
  api/             HTTP 服务入口
  worker/          异步任务 worker 入口
  migrate/         数据库迁移入口
  eval/            检索评估入口（Recall@K / MRR / nDCG@10）
internal/
  api/             路由、中间件、handler、SSE
  auth/            JWT 与密码哈希
  chat/            会话与消息
  chunk/           递归文本切分（含单元测试）
  config/          配置加载（YAML + 环境变量）
  db/              连接、迁移执行与向量维度自检
  eval/            检索评估指标
  document/        文档服务与 parser 客户端
  embedding/       Embedding 接口与 OpenAI 兼容适配器
  knowledge/       知识库与成员鉴权
  llm/             LLM 接口、OpenAI 适配器、本地回显降级
  logging/         zerolog 初始化
  model/           GORM 实体
  rag/             入库与问答编排
  rerank/          Rerank 接口与 OpenAI 兼容适配器
  retrieval/       pgvector 向量检索 + 全文检索
  storage/         S3 / 本地目录存储
  task/            document_tasks 轮询 worker
configs/config.yaml
migrations/        0001_init.{up,down}.sql / 0002_embedding_dim_1024.{up,down}.sql
scripts/eval/      评估示例数据与说明
docs/api-contract.md
Dockerfile
Makefile
```

## 本地启动

前置条件：Go 1.23+、PostgreSQL 14+、pgvector 0.5+（HNSW 索引需要）。

1. 创建数据库并安装扩展：

   ```sql
   CREATE DATABASE ai_knowledge;
   \c ai_knowledge
   CREATE EXTENSION IF NOT EXISTS vector;
   ```

2. 复制环境变量示例并按需修改：

   ```bash
   cp .env.example .env
   # 进程管理器需要加载 .env；或直接 export 变量
   export DATABASE_URL='postgres://postgres:postgres@localhost:5432/ai_knowledge?sslmode=disable'
   ```

3. 执行迁移：

   ```bash
   make migrate
   # 等价于 go run ./cmd/migrate -dir migrations
   ```

4. 启动 API（默认 8080）：

   ```bash
   make run
   ```

5. 另开终端启动 worker（文档解析/向量化需要它）：

   ```bash
   make run-worker
   ```

6. 健康检查：

   ```bash
   curl http://localhost:8080/health
   # {"status":"ok"}
   ```

> Parser 服务默认地址 `http://localhost:8090`，需要单独启动（契约见 docs/api-contract.md）。
> 未配置 Embedding 时文档仍可上传，但会在 embedding 阶段标记为 `failed`，检索自动退化为关键词检索。

## 环境变量

| 变量 | 说明 | 默认值 |
| --- | --- | --- |
| `CONFIG_FILE` | 配置文件路径 | `configs/config.yaml` |
| `SERVER_PORT` | HTTP 端口 | `8080` |
| `SERVER_MODE` | `debug` / `release` | `debug` |
| `DATABASE_URL` | PostgreSQL DSN | 本地开发 DSN（见 config.yaml） |
| `DATABASE_MAX_OPEN_CONNS` | 最大连接数 | `20` |
| `DATABASE_MAX_IDLE_CONNS` | 最大空闲连接数 | `5` |
| `STORAGE_LOCAL_DIR` | 本地存储目录 | `data` |
| `S3_ENDPOINT` | S3 兼容服务地址；支持 `minio:9000`、`http://minio:9000`、`https://minio:9000`（路径与尾部斜杠会被忽略） | 空 |
| `S3_BUCKET` | 桶名 | 空 |
| `S3_ACCESS_KEY` / `S3_SECRET_KEY` | 访问密钥 | 空 |
| `S3_REGION` | 区域（可选） | 空 |
| `S3_USE_SSL` | 是否使用 HTTPS；未设置时由 `S3_ENDPOINT` 的 scheme 推断（https -> true），显式设置优先 | 空（推断） |
| `S3_AUTO_CREATE_BUCKET` | 启动时幂等确保桶存在；失败只告警不阻断启动 | `true` |
| `PARSER_BASE_URL` | Parser 服务地址（不含 `/api/v1`，服务端自动追加） | `http://localhost:8090` |
| `LLM_BASE_URL` | LLM OpenAI 兼容地址（含 `/v1`） | 空 |
| `LLM_API_KEY` | LLM 密钥 | 空 |
| `LLM_MODEL` | LLM 模型名 | 空 |
| `LLM_API_STYLE` | 对话协议：`chat`（`/chat/completions`）或 `responses`（`/responses`），大小写不敏感 | `chat` |
| `EMBEDDING_BASE_URL` | Embedding 地址（含 `/v1`） | 空 |
| `EMBEDDING_API_KEY` | Embedding 密钥 | 空 |
| `EMBEDDING_MODEL` | Embedding 模型名 | 空 |
| `EMBEDDING_DIM` | 向量维度；BGE-M3 为 `1024`，必须与模型输出和 `vector(N)` 列一致 | `1024` |
| `EMBEDDING_BATCH_SIZE` | 单次 embedding 请求文本条数 | `8` |
| `EMBEDDING_MAX_RETRIES` | embedding 重试次数（仅网络错误/5xx/429） | `2` |
| `EMBEDDING_VERSION` | 写入 `document_chunks.embedding_version` 的版本标记 | 空 |
| `RERANK_BASE_URL` | Rerank 地址（如 Xinference 的 `/v1`） | 空 |
| `RERANK_API_KEY` | Rerank 密钥 | 空 |
| `RERANK_MODEL` | Rerank 模型 UID | 空 |
| `RERANK_REQUIRED` | `true` 时重排失败即报错；`false` 时降级为原召回顺序 | `false` |
| `RETRIEVAL_VECTOR_TOP_K` | 向量召回条数 | `30` |
| `RETRIEVAL_KEYWORD_TOP_K` | 关键词召回条数 | `30` |
| `RETRIEVAL_FUSION_K` | RRF 融合常数 k | `60` |
| `RETRIEVAL_RERANK_TOP_N` | 融合后交给重排保留的条数 | `5` |
| `VISION_BASE_URL` | 视觉模型地址（含 `/v1`）；为空时回落到 `LLM_BASE_URL` | 空 |
| `VISION_API_KEY` | 视觉模型密钥；为空时回落到 `LLM_API_KEY` | 空 |
| `VISION_MODEL` | 多模态模型名，需能读图并输出 JSON（如 `qwen3.5-ocr`） | `qwen3.5-ocr` |
| `VISION_MAX_IMAGE_BYTES` | 单张截图体积上限 | `8388608` |
| `VISION_MAX_IMAGES_PER_MESSAGE` | 单条提问允许的附件数量 | `3` |
| `VISION_TIMEOUT_SECONDS` | 单次视觉解析超时 | `60` |
| `VISION_ALLOW_LINK_FETCH` | `true` 时把面板链接下载成图片再解析（需配合白名单） | `false` |
| `VISION_ALLOWED_HOSTS` | 出图下载主机白名单，逗号分隔，支持子域 | 空 |
| `VISION_RENDER_WIDTH` / `VISION_RENDER_HEIGHT` | 面板出图尺寸 | `1200` / `700` |
| `GRAFANA_ALLOWED_HOSTS` | 允许调用 Grafana API 的主机白名单；空则回落 `VISION_ALLOWED_HOSTS` | 空 |
| `GRAFANA_TOKEN` | Grafana 只读 token（开放匿名访问时留空） | 空 |
| `GRAFANA_TIMEOUT_SECONDS` | Grafana API 超时 | `30` |
| `GRAFANA_MAX_PANELS` | 单次最多读取的面板数 | `20` |
| `GRAFANA_MAX_QUERIES` | 单次最多执行的查询语句数 | `50` |
| `GRAFANA_MAX_DATA_POINTS` | 每个查询的最大采样点数（决定步长） | `200` |
| `GRAFANA_TOKEN` 为空时 | 不发送 Authorization，按匿名访问处理 | 空 |
| `CHUNK_SIZE_TOKENS` | 单块 token 预算（结构化切分，跨段落累积到接近该值） | `512` |
| `CHUNK_OVERLAP_TOKENS` | 同一标题段落内部切分时的重叠 token 预算 | `64` |
| `CHUNK_MAX_RUNES` | 高级覆盖：>0 时按 rune 切分，忽略 token 预算 | `0` |
| `CHUNK_OVERLAP_RUNES` | 高级覆盖：rune 重叠 | `0` |
| `JWT_SECRET` | JWT 签名密钥；为空时启动生成随机密钥 | 空 |
| `JWT_TTL_HOURS` | Token 有效期 | `72` |
| `TASK_POLL_INTERVAL_SECONDS` | worker 轮询间隔 | `2` |

所有密钥仅通过环境变量注入，仓库中不包含真实密钥。

## 行为与降级说明

- **未配置 `LLM_BASE_URL` 或 `LLM_API_KEY`**：聊天接口使用本地回显客户端，仍会走检索并推送 `citations` / `delta`，但回答内容是回显提示，仅用于验证 SSE 链路。若本地 OpenAI 兼容服务无需鉴权，可把 `LLM_API_KEY` 设为任意非空值（如 `local`）。
- **未配置 Embedding**：文档处理在 embedding 阶段失败（状态 `failed`，`error_message` 给出原因）；检索使用 PostgreSQL 全文检索 + `ILIKE` 兜底。
- **混合检索**：向量召回与关键词召回各自独立执行（默认各 30 条），用 RRF（k=60）融合并去重，
  再交给重排取 top 5。任一路失败只告警并使用另一路，两路都失败才报错。
- **未配置 Rerank**：跳过重排，保留融合顺序（`RERANK_REQUIRED=true` 时视为错误）。
- **未配置 S3**：文件写入 `STORAGE_LOCAL_DIR`（默认 `data/`）。
- **S3 桶自动创建**：启动时先 `BucketExists`，不存在再 `MakeBucket`（幂等，可用 `S3_AUTO_CREATE_BUCKET=false` 关闭）。
  云端桶通常不允许 `CreateBucket`，创建失败只打印 Warn 并继续启动，真实错误留给首次上传暴露；
  存在性检查失败（端点不可达、凭据错误）同样只告警，避免存储侧抖动导致服务起不来。
- **S3_ENDPOINT 写法**：同时接受 `minio:9000`、`http://minio:9000`、`https://minio:9000`；路径与尾部斜杠会被忽略，scheme 用于推断 TLS，显式 `S3_USE_SSL` 优先。
- **未配置 `JWT_SECRET`**：启动时生成随机密钥并打印警告，重启后旧 Token 失效。
- **关键词检索**：查询词之间是 OR 语义（`to_tsquery` 用 `|` 连接）并保留 `ts_rank`，整句完整命中额外加权，
  因此「E002 逆变器过温」这类英文 + 中文的多词查询不会漏召回；无结果时用逐词 `ILIKE` 兜底。
  注意 `simple` 分词器会把整段连续中文当作一个词，因此查询中的关键词之间最好用空格或标点分隔
  （例如「逆变器过温 怎么处理」），真正的词级中文检索需要阶段二接入 zhparser / pg_jieba。
- **页码**：检索结果与 citations 的 `page` 为 1 基页码；文档无页码信息（如 Markdown）时返回 `null`，不再返回 0。
- **结构化切分**：按 parser 的 block 顺序跨段落累积，接近 `CHUNK_SIZE_TOKENS` 才落块，避免每个短 block 单独成块。
  每个块正文前写入标题面包屑（如 `储能设备故障码手册 > 故障码 E002`，空行后接正文），
  因此标题不会与正文被切开，后续切出来的子块也能知道自己的归属。
  页码变化先落块以保证 citations 页码准确；表格单独成块且不从中间切分。
  `CHUNK_OVERLAP_TOKENS` 的重叠只在同一标题段落内部切分时生效，不会跨标题重叠。

## 对话模型 API 风格（chat / responses）

服务端支持两种 OpenAI 兼容的对话协议，通过 `LLM_API_STYLE`（或 YAML 的 `llm.api_style`）切换：

| 取值 | 端点 | 适用场景 |
| --- | --- | --- |
| `chat`（默认） | `POST {LLM_BASE_URL}/chat/completions` | 绝大多数 OpenAI 兼容网关 |
| `responses` | `POST {LLM_BASE_URL}/responses` | OpenAI Responses API 风格的端点（如部分 deepseek-flash 网关） |

- `LLM_BASE_URL` 仍需包含版本前缀（如 `https://gateway.example.com/v1`），两种风格共用。
- `responses` 风格下：系统消息映射为 `instructions`，其余消息作为 `input` 数组；
  非流式从 `output[].content[]` 中 `type == "output_text"` 的文本拼接回答；
  流式解析 SSE，只处理 `response.output_text.delta`，以 `response.completed` 结束，
  `response.failed` 与 `event: error` 转为错误，其余中间事件忽略。
- **Responses API 不提供 embeddings**：向量化仍走 `EMBEDDING_*`（`/embeddings`），需要单独配置。
- 若网关同时暴露 `/chat/completions`，无需切换，保持默认 `chat` 即可。
- 非法 `LLM_API_STYLE` 会在启动加载配置时直接报错，而不是静默降级。

## API 摘要

基础路径 `/api/v1`，除注册/登录外均需 `Authorization: Bearer <token>`。

- 鉴权：`POST /auth/register`、`POST /auth/login`、`GET /auth/me`
- 知识库：`GET|POST /knowledge-bases`、`GET|PUT|DELETE /knowledge-bases/{id}`
- 文档：`POST|GET /knowledge-bases/{id}/documents`、`GET|DELETE /documents/{id}`
- 检索：`POST /knowledge-bases/{id}/search`
- 会话：`POST|GET /chat/sessions`、`GET|POST /chat/sessions/{id}/messages`（POST 为 SSE）

统一错误体：

```json
{"error":{"code":"not_found","message":"document: not found"}}
```

完整请求/响应、状态码、SSE 事件定义见 [docs/api-contract.md](docs/api-contract.md)。

## 检索评估

```bash
make build-eval
./bin/eval --base-url http://localhost:8080 --token "$TOKEN" \
  --kb-id <knowledge-base-id> --dataset scripts/eval/sample_dataset.jsonl --top-k 10
```

或 `make eval KB_ID=... TOKEN=...`。测试集为 JSONL（`question`、`expected_document_ids`、
可选 `expected_chunk_ids`），输出 Recall@K、MRR、nDCG@10。示例数据见
[scripts/eval](scripts/eval/README.md)。

## 数据库迁移

- 迁移文件位于 `migrations/`，命名 `<版本>_<描述>.up.sql` / `.down.sql`。
- `cmd/migrate` 会创建 `schema_migrations` 表，按文件名顺序执行未应用的 `.up.sql`，每个文件在事务中执行。
- 当前只自动执行 up；回滚请手动执行对应 `down.sql`：

  ```bash
  psql "$DATABASE_URL" -f migrations/0001_init.down.sql
  ```

- 向量维度写在迁移与 `EMBEDDING_DIM` 中：`0001` 为 1536，`0002_embedding_dim_1024` 切换为 BGE-M3 的 1024。
  **更换 Embedding 模型时必须新增迁移同步维度、清空旧向量并重建 HNSW 索引，然后再重新向量化。**
- `0002` 会清空 `document_chunks` 并把所有文档置回 `pending` 重新入队（旧向量维度不兼容，无法复用）；
  down 迁移会改回 1536 并同样清空向量，执行前请确认可以重新处理文档。
- 迁移执行器只自动执行 `.up.sql`；回滚使用 `psql -f migrations/<版本>.down.sql`。

## 测试与质量

```bash
go build ./...
go vet ./...
go test ./...
```

单元测试不依赖 PostgreSQL，可在无数据库、无网络的环境运行。CI 见 `.github/workflows/ci.yml`。

关键词检索的真实验证使用集成测试（需要已执行迁移的 PostgreSQL，测试在事务内写入并回滚）：

```bash
TEST_DATABASE_URL='postgres://ai_knowledge:password@127.0.0.1:5432/ai_knowledge?sslmode=disable' \
  go test ./internal/retrieval -run Integration -v -count=1
```

断言覆盖：`逆变器过温`、`E002`、`E002 逆变器过温`（英文 + 中文 OR 召回）、
`E001 电池组过压怎么处理`，以及无页码 chunk 的 `page` 为 `nil`、有页码 chunk 的 `page` 保持 1 基。

## Docker

```bash
docker build -t ai-knowledge-server:dev .
docker run --rm -p 8080:8080 \
  -e DATABASE_URL='postgres://user:pass@host:5432/ai_knowledge?sslmode=disable' \
  -e JWT_SECRET='change-me' \
  ai-knowledge-server:dev
```

镜像内包含 `api`、`worker`、`migrate`、`eval` 四个可执行文件，worker 用 `docker run ... worker` 覆盖 entrypoint 启动。

## 本地模型（Xinference）

第一版规划使用本地 BGE-M3（embedding）+ BGE-Reranker-v2-M3（rerank），由 Xinference 统一提供
OpenAI 兼容 HTTP 接口；对话模型仍可使用远程 deepseek-flash。

| 能力 | 配置 | 说明 |
| --- | --- | --- |
| Embedding | `EMBEDDING_BASE_URL=http://xinference:9997/v1`、`EMBEDDING_MODEL=<模型 UID>` | 调用 `/v1/embeddings`，与 OpenAI 协议一致 |
| Rerank | `RERANK_BASE_URL=http://xinference:9997/v1`、`RERANK_MODEL=<模型 UID>` | 调用 `/v1/rerank`，返回 `results[].index/relevance_score` |
| LLM | `LLM_BASE_URL`/`LLM_API_KEY`/`LLM_MODEL` | 仍为远程 deepseek-flash，`LLM_API_STYLE` 选 `chat` 或 `responses` |

要点：

- **模型 UID**：Xinference 启动模型后返回的 `model` 字段即 UID，填入 `EMBEDDING_MODEL` / `RERANK_MODEL`。
  `base_url` 必须带 `/v1` 前缀。
- **维度校验**：embedding 返回的维度必须严格等于 `EMBEDDING_DIM`（BGE-M3 为 1024），
  不匹配会直接报错，不会截断或补零。启动时还会比对 `document_chunks.embedding` 的实际维度，
  不一致会打印 `向量维度不一致...` 的 Error 日志。
- **换模型必须重新向量化**：不同模型的向量不可混用。更换 embedding 模型（或维度）时，
  需要新增迁移把 `embedding` 改为新维度、清空旧向量并把文档置回 `pending`（参考
  `migrations/0002_embedding_dim_1024.up.sql`），由 worker 重新解析与向量化。
- **维度不一致的表现**：写入时报 `dimension mismatch`，检索因列维度不符而失败；
  处理方式要么执行新维度迁移，要么把 `EMBEDDING_DIM` 改回与数据库列一致。
- **降级**：未配置 `RERANK_BASE_URL` 或重排失败时默认降级为融合顺序；
  设置 `RERANK_REQUIRED=true` 可改为直接报错。

## 当前实现边界与 TODO

已实现：

- 契约 v1 全部路由、统一错误体、JWT 鉴权
- 知识库/文档/会话 CRUD（真实 DB）
- 文档上传到对象存储 + `document_tasks` 入队
- worker 轮询任务、parser 调用、递归切分、embedding 入库、状态流转
- 混合检索：向量 + 关键词各自召回，RRF 融合去重，再重排取 top N
- pgvector 余弦相似度检索 + PostgreSQL 全文检索（OR 召回 + `ts_rank` + 整句加权）+ 逐词 `ILIKE` 兜底
- embedding（批量/重试/维度校验）与 rerank（topN/可配置降级）适配器，兼容 Xinference
- LLM 流式适配器（chat / responses 两种协议）与本地回显降级
- 结构化切分：跨 block 累积 + 标题面包屑 + 表格原子 + 不跨页合并，token 预算（CJK 感知近似）
- 1024 维迁移与启动维度自检
- 检索评估命令 `cmd/eval`（Recall@K / MRR / nDCG@10）
- SSE：`citations` -> `delta` -> `done` / `error`
- 迁移、Dockerfile、Makefile、CI、契约文档

TODO / 已知限制：

1. **中文全文检索**：已用 OR 语义避免多词漏召回，但分词仍使用 `simple`（整段中文是一个 lexeme），
   查询中的关键词最好用空格/标点分隔。阶段二切换 zhparser / pg_jieba 并调整 GIN 索引。
2. **融合权重**：当前 RRF 两路等权（k=60），阶段二可引入向量/关键词权重与业务调参。
3. **成员权限**：目前写操作仅限所有者，成员仅有读权限；后续补充 `admin` 角色。
4. **任务可靠性**：失败最多重试 3 次，无退避/死信队列；建议引入退避与监控指标。
5. **分页**：列表接口暂未分页，数据量增大后需补充 `limit` / `offset`。
6. **会话标题**：未自动根据首轮对话生成标题。
7. **Token 计数**：`token_count` 目前按字符数估算，接入真实 tokenizer 后替换。
8. **删除清理**：删除知识库时对象存储文件不会批量清理（DB 记录会级联删除）。
9. **动态模型配置**：`model_configs` 表已建，但运行时仍以环境变量为准。
10. **可观测性**：仅有结构化日志，暂无 Prometheus 指标与链路追踪。

## 许可

内部项目，未声明开源许可。

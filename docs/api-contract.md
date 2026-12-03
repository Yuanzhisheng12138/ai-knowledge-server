# 共享 API 契约 v1

- 基础路径：`/api/v1`
- 鉴权：除注册/登录外，所有接口必须携带 `Authorization: Bearer <JWT>`。
- 请求/响应编码：JSON（文档上传为 `multipart/form-data`，聊天回复为 `text/event-stream`）。
- 时间格式：RFC 3339（如 `2026-01-01T08:00:00Z`）。
- ID：UUID 字符串。

本文件是 `web` / `parser` / `deploy` 仓库共享的契约，**不得单方面修改字段**。

## 统一错误体

所有非 2xx 响应返回：

```json
{
  "error": {
    "code": "not_found",
    "message": "document: not found"
  }
}
```

| HTTP | code | 含义 |
| --- | --- | --- |
| 400 | `invalid_request` | 请求体/参数非法 |
| 401 | `unauthorized` | 未登录或 Token 无效 |
| 403 | `forbidden` | 无权访问该资源 |
| 404 | `not_found` | 资源不存在 |
| 409 | `conflict` | 资源冲突（如用户名已存在） |
| 413 | `file_too_large` | 上传文件超过限制 |
| 500 | `internal_error` | 服务端错误 |

## 鉴权

### POST /auth/register

请求：

```json
{"username":"alice","password":"secret123","display_name":"Alice"}
```

- `username` 3-64 字符；`password` 6-72 字节；`display_name` 可省略，默认等于 username。

响应 `201`：

```json
{
  "user": {
    "id": "uuid",
    "username": "alice",
    "display_name": "Alice",
    "created_at": "2026-01-01T08:00:00Z"
  }
}
```

### POST /auth/login

请求：

```json
{"username":"alice","password":"secret123"}
```

响应 `200`：

```json
{
  "token": "<jwt>",
  "user": {"id":"uuid","username":"alice","display_name":"Alice","created_at":"2026-01-01T08:00:00Z"}
}
```

失败 `401`：`{"error":{"code":"unauthorized","message":"invalid username or password"}}`

### GET /auth/me

响应 `200`：`{"user":{...}}`

## 知识库

### GET /knowledge-bases

响应 `200`：

```json
{
  "items": [
    {
      "id": "uuid",
      "name": "产品手册",
      "description": "内部产品资料",
      "doc_count": 3,
      "created_at": "2026-01-01T08:00:00Z"
    }
  ]
}
```

### POST /knowledge-bases

请求：

```json
{"name":"产品手册","description":"内部产品资料"}
```

响应 `201`：知识库对象（字段同上，无 `items` 包装）。

### GET /knowledge-bases/{id}

响应 `200`：知识库对象。

### PUT /knowledge-bases/{id}

请求同创建，响应 `200`：知识库对象。仅所有者可操作。

### DELETE /knowledge-bases/{id}

响应 `204 No Content`。仅所有者可操作，关联文档/会话级联删除。

## 文档

### POST /knowledge-bases/{id}/documents

- `Content-Type: multipart/form-data`
- 文件字段名：`file`
- 大小上限：100 MiB

响应 `201`：

```json
{"id":"uuid","filename":"guide.pdf","status":"pending"}
```

文档入库为异步流程，需运行 `cmd/worker`。

### GET /knowledge-bases/{id}/documents

响应 `200`：

```json
{
  "items": [
    {
      "id": "uuid",
      "filename": "guide.pdf",
      "size_bytes": 102400,
      "status": "ready",
      "error_message": "",
      "created_at": "2026-01-01T08:00:00Z"
    }
  ]
}
```

### GET /documents/{id}

响应 `200`：

```json
{
  "id": "uuid",
  "knowledge_base_id": "uuid",
  "filename": "guide.pdf",
  "file_type": "pdf",
  "size_bytes": 102400,
  "status": "ready",
  "error_message": "",
  "page_count": 12,
  "chunk_count": 48,
  "created_at": "2026-01-01T08:00:00Z"
}
```

### DELETE /documents/{id}

响应 `204 No Content`，同时删除 chunks 与存储对象。

### 文档状态枚举

```
pending -> parsing -> chunking -> embedding -> ready
                                            \-> failed
```

`failed` 时 `error_message` 给出原因（如 parser 不可用、embedding 未配置）。

切分策略（影响 `chunk_count` 与 citations 内容）：服务端按 parser block 顺序跨段落累积到 token 预算，
每个 chunk 正文前带有标题面包屑（如 `一级标题 > 二级标题`，空行后接正文）；页码变化处强制分块，
表格单独成块且不从中间切分。因此同一个 chunk 可能包含多个段落和它所属的标题上下文。

## 检索

### POST /knowledge-bases/{id}/search

请求：

```json
{"query":"如何配置权限","top_k":5}
```

- `top_k` 省略时默认 5，最大 50。
- **混合检索**：向量召回（`RETRIEVAL_VECTOR_TOP_K`，默认 30）与关键词召回
  （`RETRIEVAL_KEYWORD_TOP_K`，默认 30）各自独立执行，再用 RRF
  （`RETRIEVAL_FUSION_K`，默认 60）融合并去重，最后按 `top_k` 截断。
  任一路失败时另一路仍返回结果；两路都失败才返回 `internal_error`。
- 关键词检索对查询词使用 **OR** 语义并保留 `ts_rank` 排序，因此「E002 逆变器过温」这类英文 + 中文的
  多词查询不会因为词落在不同 chunk 而漏召回；整句完整命中会获得额外权重。
- `score` 为当前排序分数：检索接口返回 RRF 融合分数；聊天 citations 中为重排分数（未启用重排时为融合分数）。
  不同实现的分数不可直接横向比较。
- `page` 为 **1 基页码**；文档没有页码信息（如 Markdown）时返回 `null`，前端不应展示「第 0 页」。

响应 `200`：

```json
{
  "items": [
    {
      "chunk_id": "uuid",
      "document_id": "uuid",
      "document_name": "guide.pdf",
      "page": 3,
      "content": "……",
      "score": 0.82
    },
    {
      "chunk_id": "uuid",
      "document_id": "uuid",
      "document_name": "README.md",
      "page": null,
      "content": "……",
      "score": 0.71
    }
  ]
}
```

## 设置（只读）

### GET /settings/models

返回后端运行时实际生效的模型与检索配置。**密钥一律不回显**，只给出是否已注入。

```json
{
  "models": [
    {
      "kind": "embedding",
      "label": "向量模型",
      "configured": true,
      "model": "bge-m3",
      "base_url": "http://xinference:9997",
      "location": "local",
      "detail": ["1024 维", "批量 8 条/请求", "用于文档入库与检索的向量计算"]
    }
  ],
  "retrieval": {"vector_top_k": 30, "keyword_top_k": 30, "fusion_k": 60,
                "rerank_top_n": 5, "chunk_tokens": 512, "overlap_tokens": 64},
  "secrets": {"LLM_API_KEY": true, "EMBEDDING_API_KEY": false,
              "RERANK_API_KEY": false, "VISION_API_KEY": true}
}
```

说明：

- `kind` 取值 `llm` / `embedding` / `rerank` / `vision`。
- `base_url` 已脱敏，只保留 `scheme://host[:port]`，不含路径与凭证。
- `location` 为 `local`（compose 内部服务，如 xinference）/ `external`（外部网关）/ `unset`。
- `note` 在端点未配置时给出降级说明。

## 聊天

### POST /chat/sessions

请求：

```json
{"knowledge_base_id":"uuid","title":"权限问题"}
```

响应 `201`：

```json
{
  "id": "uuid",
  "knowledge_base_id": "uuid",
  "title": "权限问题",
  "created_at": "2026-01-01T08:00:00Z",
  "updated_at": "2026-01-01T08:00:00Z"
}
```

### GET /chat/sessions?knowledge_base_id={uuid}

`knowledge_base_id` 可省略，返回当前用户全部会话。

响应 `200`：`{"items":[{...会话对象}]}`

### GET /chat/sessions/{id}/messages

`citations[].page` 与检索接口一致：1 基页码，无页码信息时为 `null`。

响应 `200`：

```json
{
  "items": [
    {
      "id": "uuid",
      "role": "assistant",
      "content": "根据文档……",
      "citations": [
        {
          "document_id": "uuid",
          "document_name": "guide.pdf",
          "chunk_id": "uuid",
          "page": 3,
          "snippet": "……",
          "score": 0.82
        }
      ],
      "created_at": "2026-01-01T08:00:00Z"
    }
  ]
}
```

### POST /chat/sessions/{id}/messages（SSE）

请求（纯文本）：

```json
{"content":"如何配置权限？"}
```

请求（附带监控截图 / 面板链接，`attachments` 可选，最多 `VISION_MAX_IMAGES_PER_MESSAGE` 个，默认 3）：

```json
{
  "content": "为什么支付接口延迟突然升高？",
  "attachments": [
    {
      "kind": "image",
      "filename": "grafana-p99.png",
      "media_type": "image/png",
      "data_base64": "iVBORw0KGgo..."
    },
    {
      "kind": "link",
      "url": "https://grafana.internal/d/abc/api-gateway?viewPanel=12"
    }
  ]
}
```

`content` 与 `attachments` 至少填写一个；仅附件时服务端会补一句默认提问。
`data_base64` 支持裸 base64 或 `data:image/png;base64,...` 形式；实际类型以文件魔数为准，
仅接受 PNG / JPEG / WebP / GIF，单张上限 `VISION_MAX_IMAGE_BYTES`（默认 8 MiB）。
`kind=link` 的解析顺序（主机必须命中 `GRAFANA_ALLOWED_HOSTS` 或 `VISION_ALLOWED_HOSTS`）：

1. **Grafana API 取数**：地址形如 `/d/<uid>[/<slug>]` 或 `/d-solo/...` 时，读取
   `/api/dashboards/uid/{uid}` 并调用 `/api/ds/query`，把面板数据作为证据
   （`ocr_model=grafana-api`，数值精确、时间绝对）。未配置 `GRAFANA_TOKEN` 时不发送
   Authorization 头；`evidence.notes` 会写明时间范围、查询条数、覆盖面板、失败面板、
   步长与聚合说明，供模型说明取证范围；
2. **出图 + OCR**：`VISION_ALLOW_LINK_FETCH=true` 时把地址转成 `/render/d/...` 下载 PNG
   再走视觉解析（需要 Grafana 安装 Image Renderer 插件）；
3. **仅登记 URL**：以上都不可用时 `ocr_status=skipped`，并在 `ocr_error` 写明原因。

响应头：

```
Content-Type: text/event-stream
Cache-Control: no-cache
Connection: keep-alive
```

服务端按以下顺序推送事件（事件名与 data 结构固定）：

```
event: attachments
data: {"message_id":"uuid","attachments":[{"id":"uuid","kind":"image","label":"截图1","ocr_status":"done","evidence":{"metric":"http_server_p99_latency_ms","anomaly_window":"40-55 minutes ago","peak_value":"800ms","threshold":"300ms","facts":["p99 超过 SLO 阈值"]}}]}

event: citations
data: {"citations":[{"document_id":"uuid","document_name":"guide.pdf","chunk_id":"uuid","page":3,"snippet":"...","score":0.82},{"attachment_id":"uuid","source_type":"observation","label":"截图1","document_name":"API Gateway p99 latency","snippet":"指标：http_server_p99_latency_ms；峰值：800ms"}]}

event: delta
data: {"content":"根据"}

event: delta
data: {"content":"文档……"}

event: done
data: {"message_id":"uuid"}
```

异常时：

```
event: error
data: {"message":"...错误说明..."}
```

说明：

- `attachments` 仅在请求附带附件时推送，早于 `citations`；视觉解析失败不会中断对话，
  `ocr_status` 会为 `failed`/`skipped` 并带上 `ocr_error`。
- `citations` 在生成开始前推送一次；无检索结果时 `citations` 为空数组。
- `citations[].source_type`：`document`（文档片段）| `observation`（截图证据）| `link`（未解析的面板链接）。
  非 `document` 时不带 `document_id`/`chunk_id`/`score`，改用 `attachment_id` + `label` 定位。
- 引用链路：向量 + 关键词混合召回 -> RRF 融合 -> 重排取 `RETRIEVAL_RERANK_TOP_N`（默认 5）条作为 citations；
  `RERANK_REQUIRED=false`（默认）时重排失败降级为融合顺序。
- `citations[].page` 为 1 基页码，无页码信息时为 `null`（JSON `null`，不是 0）。
- `delta` 为增量文本，客户端按顺序拼接。
- `done` 表示回答已持久化，`message_id` 可用于刷新消息列表。
- 服务端会先保存用户消息再开始流式输出。
- 客户端断开时，服务端尽力保存已生成的部分回答。

### GET /attachments/{id}/content

返回附件原图（需鉴权），`Content-Type` 为图片实际类型。
前端用 `fetch` + `Authorization` 头取回后转 object URL，避免把 token 放进 URL。

## Parser 服务契约（Server 作为调用方）

- 基础路径：`/api/v1`（由 `PARSER_BASE_URL` 配置，默认 `http://localhost:8090`）
- `GET /health` -> `{"status":"ok"}`
- `POST /parse`：`multipart/form-data`，字段名 `file`

响应：

```json
{
  "document": {
    "filename": "guide.pdf",
    "file_type": "pdf",
    "page_count": 12,
    "size_bytes": 102400,
    "parser": "pdfium",
    "warnings": []
  },
  "blocks": [
    {
      "type": "heading",
      "level": 1,
      "page": 1,
      "text": "第一章",
      "table": null,
      "meta": {}
    },
    {
      "type": "table",
      "level": 0,
      "page": 2,
      "text": "",
      "table": {"rows": [["列1", "列2"], ["值1", "值2"]]},
      "meta": {}
    }
  ]
}
```

`block.type` 枚举：`heading` / `paragraph` / `list` / `table` / `image`。

## 服务端实现约定

- 创建类接口返回 `201`，删除类接口返回 `204`。
- 列表接口统一 `{"items":[...]}`。
- JWT 默认有效期 72 小时，可通过 `JWT_TTL_HOURS` 调整。
- 服务端监听端口 `8080`（`SERVER_PORT`）。

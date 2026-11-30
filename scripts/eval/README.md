# 检索评估脚本

`cmd/eval` 读取 JSONL 测试集，逐个问题调用检索接口，输出 Recall@K、MRR 与 nDCG@10。

## 数据格式

每行一个 JSON 对象：

```json
{
  "question": "逆变器过温怎么处理",
  "expected_document_ids": ["<document-uuid>"],
  "expected_chunk_ids": ["<chunk-uuid>"]
}
```

- `expected_document_ids` 用于计算文档级指标（必需）。
- `expected_chunk_ids` 可选；提供时额外计算片段级指标。
- `note` 等额外字段会被忽略。
- 以 `#` 开头的行视为注释。

`sample_dataset.jsonl` 是**示例数据**，其中的 UUID 是占位值，需要替换为真实 ID 后再运行。

## 运行

```bash
go run ./cmd/eval \
  --base-url http://localhost:8080 \
  --token "$TOKEN" \
  --kb-id <knowledge-base-id> \
  --dataset scripts/eval/sample_dataset.jsonl \
  --top-k 10
```

`--token` 也可通过 `EVAL_TOKEN` 环境变量提供。不接入 CI，按需手动运行。

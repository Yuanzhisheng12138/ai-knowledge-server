// Package observation 负责「提问时附带的观测证据」：
// 保存截图 / 面板链接，调用视觉模型抽取结构化事实，并生成可供问答使用与展示的证据记录。
package observation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/config"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/grafana"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/storage"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/vision"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"gorm.io/gorm"
)

// 附件校验错误。
var (
	ErrTooManyAttachments = errors.New("observation: too many attachments in one message")
	ErrEmptyAttachment    = errors.New("observation: attachment payload is empty")
)

// Input 是 API 层提交的一个附件。
type Input struct {
	// Kind 为 "image" 或 "link"。
	Kind string
	// Filename 是原始文件名（截图可选）。
	Filename string
	// MimeType 是声明的图片类型，最终以魔数嗅探结果为准。
	MimeType string
	// Data 是图片原始字节（kind=image 时必填）。
	Data []byte
	// SourceURL 是面板链接（kind=link 时必填）。
	SourceURL string
}

// Record 是已落库的附件及其抽取结果。
type Record struct {
	ID        uuid.UUID
	Kind      string
	Filename  string
	MimeType  string
	SourceURL string
	OCRStatus string
	OCRModel  string
	OCRError  string
	// Evidence 为 nil 表示视觉抽取未成功（未配置 / 失败 / 链接未下载）。
	Evidence *vision.Evidence
	// Label 是给模型和前端用的短标签，例如「截图1」「链接1」。
	Label string
	// HasImage 表示对象存储里有原始图片，可通过 /attachments/{id}/content 取回。
	HasImage bool
}

// Service 负责观测证据的落库与视觉抽取。
type Service struct {
	db       *gorm.DB
	store    storage.Store
	analyzer vision.Analyzer
	panels   *grafana.Client
	cfg      config.VisionConfig
	log      zerolog.Logger
}

// NewService 创建观测证据服务。panels 可为 nil（不启用 Grafana API 取数）。
func NewService(db *gorm.DB, store storage.Store, analyzer vision.Analyzer, panels *grafana.Client, cfg config.VisionConfig, log zerolog.Logger) *Service {
	return &Service{db: db, store: store, analyzer: analyzer, panels: panels, cfg: cfg, log: log}
}

// Enabled 表示视觉模型已配置，截图会被解析成结构化事实。
func (s *Service) Enabled() bool {
	return s != nil && s.analyzer != nil && s.analyzer.Configured()
}

// MaxAttachments 返回单条消息允许的附件上限。
func (s *Service) MaxAttachments() int {
	if s == nil || s.cfg.MaxImagesPerMessage <= 0 {
		return 3
	}
	return s.cfg.MaxImagesPerMessage
}

// Ingest 分析并保存附件，返回带证据的记录。
//
// 视觉解析失败不会让整个提问失败：附件仍会保存，ocr_status 记录为 failed，
// 由上层决定是否提示用户。
func (s *Service) Ingest(ctx context.Context, convID, messageID uuid.UUID, question string, inputs []Input) ([]Record, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	if len(inputs) > s.MaxAttachments() {
		return nil, ErrTooManyAttachments
	}

	records := make([]Record, 0, len(inputs))
	imageIndex, linkIndex := 0, 0
	for _, input := range inputs {
		kind := strings.ToLower(strings.TrimSpace(input.Kind))
		if kind == "" {
			kind = model.AttachmentKindImage
		}
		switch kind {
		case model.AttachmentKindImage:
			imageIndex++
		case model.AttachmentKindLink:
			linkIndex++
		default:
			return nil, fmt.Errorf("%w: unsupported attachment kind %q", ErrEmptyAttachment, kind)
		}

		record, err := s.ingestOne(ctx, convID, messageID, question, kind, input, imageIndex, linkIndex)
		if err != nil {
			return nil, err
		}
		records = append(records, *record)
	}
	return records, nil
}

// SaveGrafanaEvidence 将按需查询的结果或失败原因保存为可引用的会话附件。
func (s *Service) SaveGrafanaEvidence(ctx context.Context, convID, messageID uuid.UUID, label, source, modelName string, evidence *vision.Evidence, reason string) (*Record, error) {
	record := &Record{
		ID: uuid.New(), Kind: model.AttachmentKindLink, Label: label, Filename: label, SourceURL: source,
		OCRModel: modelName, OCRStatus: model.OCRStatusDone, Evidence: evidence,
	}
	if evidence == nil {
		record.OCRStatus = model.OCRStatusFailed
		record.OCRError = reason
	}
	return s.persist(ctx, convID, messageID, record, nil, "")
}

func (s *Service) ingestOne(
	ctx context.Context,
	convID, messageID uuid.UUID,
	question, kind string,
	input Input,
	imageIndex, linkIndex int,
) (*Record, error) {
	record := &Record{
		ID:        uuid.New(),
		Kind:      kind,
		Filename:  strings.TrimSpace(input.Filename),
		SourceURL: strings.TrimSpace(input.SourceURL),
		OCRStatus: model.OCRStatusPending,
	}
	if kind == model.AttachmentKindImage {
		record.Label = fmt.Sprintf("截图%d", imageIndex)
	} else {
		record.Label = fmt.Sprintf("链接%d", linkIndex)
	}

	data := input.Data
	mimeType := ""

	switch kind {
	case model.AttachmentKindImage:
		if len(data) == 0 {
			return nil, ErrEmptyAttachment
		}
		// 以魔数为准，避免客户端声明错误的 Content-Type。
		mimeType = vision.SniffMimeType(data)
		if mimeType == "" {
			return nil, fmt.Errorf("%w: content is not a supported image", vision.ErrUnsupportedImage)
		}
		if record.Filename == "" {
			record.Filename = "screenshot"
		}

	case model.AttachmentKindLink:
		if record.SourceURL == "" {
			return nil, fmt.Errorf("%w: link url is required", ErrEmptyAttachment)
		}
		// 优先走 Grafana API 取真实数据：不受 Image Renderer 插件是否安装的影响。
		if s.panels != nil && s.panels.Enabled() {
			evidence, grafanaErr := s.panels.Evidence(ctx, record.SourceURL, question)
			if grafanaErr == nil {
				record.OCRStatus = model.OCRStatusDone
				record.OCRModel = "grafana-api"
				record.Evidence = evidence
				record.Filename = evidence.Title
				return s.persist(ctx, convID, messageID, record, nil, "")
			}
			// 不是面板地址属于正常降级；其余错误记录下来，供出图兜底或前端提示。
			if !errors.Is(grafanaErr, grafana.ErrNotAPanelURL) && !errors.Is(grafanaErr, grafana.ErrHostNotAllowed) {
				s.log.Warn().Err(grafanaErr).Str("url", record.SourceURL).Msg("grafana api extraction failed")
			}
			record.OCRError = grafanaErr.Error()
		}

		if s.panels.UsesAnonymousTransport() || !s.cfg.AllowLinkFetch {
			// 未开启链接抓取时只登记 URL，由对话模型把它当作文本参考。
			record.OCRStatus = model.OCRStatusSkipped
			if record.OCRError == "" {
				record.OCRError = "链接仅作为来源参考"
			}
			record.Filename = record.SourceURL
			return s.persist(ctx, convID, messageID, record, nil, "")
		}

		// 面板浏览地址返回 HTML，必须换成 render 地址才能出图。
		renderURL, ok := vision.RenderURL(record.SourceURL, s.cfg.RenderWidth, s.cfg.RenderHeight)
		if !ok {
			record.OCRStatus = model.OCRStatusSkipped
			if record.OCRError == "" {
				record.OCRError = "该链接不是可出图的面板地址（需形如 /d/<uid>/<slug> 或 /render/...）"
			}
			record.Filename = record.SourceURL
			return s.persist(ctx, convID, messageID, record, nil, "")
		}

		fetched, fetchedMime, err := vision.FetchImage(ctx, renderURL, s.cfg.AllowedHosts, s.cfg.MaxImageBytes, s.linkFetchTimeout())
		if err != nil {
			// 抓取失败不算致命错误：保留链接文本参考。
			s.log.Warn().Err(err).Str("url", renderURL).Msg("fetch panel link failed, falling back to text reference")
			record.OCRStatus = model.OCRStatusSkipped
			record.OCRError = err.Error()
			record.Filename = record.SourceURL
			return s.persist(ctx, convID, messageID, record, nil, "")
		}
		data = fetched
		mimeType = vision.SniffMimeType(fetched)
		if mimeType == "" {
			mimeType = fetchedMime
		}
	}

	record.MimeType = mimeType

	if !s.Enabled() {
		record.OCRStatus = model.OCRStatusSkipped
		record.OCRError = "视觉模型未配置（VISION_BASE_URL/VISION_MODEL 为空），已跳过截图解析"
		return s.persist(ctx, convID, messageID, record, data, mimeType)
	}

	record.OCRModel = s.analyzer.Model()
	evidence, err := s.analyzeWithTimeout(ctx, data, mimeType, question, record.SourceURL)
	if err != nil {
		record.OCRStatus = model.OCRStatusFailed
		record.OCRError = err.Error()
		s.log.Warn().Err(err).Str("attachment_id", record.ID.String()).Msg("vision analyze failed")
		return s.persist(ctx, convID, messageID, record, data, mimeType)
	}
	record.OCRStatus = model.OCRStatusDone
	record.Evidence = evidence
	return s.persist(ctx, convID, messageID, record, data, mimeType)
}

func (s *Service) analyzeWithTimeout(ctx context.Context, data []byte, mimeType, question, sourceURL string) (*vision.Evidence, error) {
	analyzeCtx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()
	return s.analyzer.Analyze(analyzeCtx, vision.AnalyzeRequest{
		Image:     data,
		MimeType:  mimeType,
		Question:  question,
		SourceURL: sourceURL,
	})
}

// linkFetchTimeout 给面板出图留出比普通请求更长的预算（渲染大面板较慢）。
func (s *Service) linkFetchTimeout() time.Duration {
	timeout := s.timeout()
	if timeout > 30*time.Second {
		return 30 * time.Second
	}
	return timeout
}

func (s *Service) timeout() time.Duration {
	if s.cfg.TimeoutSeconds <= 0 {
		return 60 * time.Second
	}
	return time.Duration(s.cfg.TimeoutSeconds) * time.Second
}

// persist 保存附件字节与元数据。data 为空表示只登记链接，不落对象存储。
func (s *Service) persist(ctx context.Context, convID, messageID uuid.UUID, record *Record, data []byte, mimeType string) (*Record, error) {
	storageKey := ""
	if len(data) > 0 {
		key := fmt.Sprintf("chat/%s/%s%s", convID, record.ID, extensionFor(mimeType))
		if err := s.store.Put(ctx, key, bytes.NewReader(data), int64(len(data)), mimeType); err != nil {
			return nil, fmt.Errorf("observation: store attachment: %w", err)
		}
		storageKey = key
		record.HasImage = true
	}

	evidenceJSON := "{}"
	if record.Evidence != nil {
		encoded, err := json.Marshal(record.Evidence)
		if err != nil {
			return nil, fmt.Errorf("observation: encode evidence: %w", err)
		}
		evidenceJSON = string(encoded)
	}

	row := &model.MessageAttachment{
		Base:         model.Base{ID: record.ID},
		MessageID:    messageID,
		Kind:         record.Kind,
		Filename:     record.Filename,
		MimeType:     record.MimeType,
		SizeBytes:    int64(len(data)),
		StorageKey:   storageKey,
		SourceURL:    record.SourceURL,
		OCRModel:     record.OCRModel,
		OCRStatus:    record.OCRStatus,
		OCRError:     record.OCRError,
		EvidenceJSON: evidenceJSON,
	}
	if err := s.db.WithContext(ctx).Create(row).Error; err != nil {
		return nil, fmt.Errorf("observation: save attachment: %w", err)
	}
	return record, nil
}

// Load 返回指定消息的附件记录。
func (s *Service) Load(ctx context.Context, messageIDs []uuid.UUID) (map[uuid.UUID][]Record, error) {
	out := make(map[uuid.UUID][]Record, len(messageIDs))
	if len(messageIDs) == 0 {
		return out, nil
	}
	for _, id := range messageIDs {
		out[id] = []Record{}
	}

	var rows []model.MessageAttachment
	if err := s.db.WithContext(ctx).
		Where("message_id IN ?", messageIDs).
		Order("created_at ASC").
		Find(&rows).Error; err != nil {
		return nil, err
	}

	for _, row := range rows {
		record := Record{
			ID:        row.ID,
			Kind:      row.Kind,
			Filename:  row.Filename,
			MimeType:  row.MimeType,
			SourceURL: row.SourceURL,
			OCRStatus: row.OCRStatus,
			OCRModel:  row.OCRModel,
			OCRError:  row.OCRError,
			HasImage:  row.StorageKey != "",
		}
		if row.EvidenceJSON != "" && row.EvidenceJSON != "{}" {
			var evidence vision.Evidence
			if err := json.Unmarshal([]byte(row.EvidenceJSON), &evidence); err == nil {
				record.Evidence = &evidence
			}
		}
		out[row.MessageID] = append(out[row.MessageID], record)
	}

	for messageID, items := range out {
		assignLabels(items)
		out[messageID] = items
	}
	return out, nil
}

// assignLabels 按类型分别从 1 开始编号，与 Ingest 时的规则保持一致，
// 这样历史消息里的「截图1」和引用面板里的标签能对上。
func assignLabels(items []Record) {
	imageCount, linkCount := 0, 0
	for i := range items {
		if items[i].Kind == model.AttachmentKindLink {
			linkCount++
			items[i].Label = fmt.Sprintf("链接%d", linkCount)
			continue
		}
		imageCount++
		items[i].Label = fmt.Sprintf("截图%d", imageCount)
	}
}

// Open 读取附件原始字节，用于前端展示缩略图。
func (s *Service) Open(ctx context.Context, attachmentID uuid.UUID) ([]byte, string, error) {
	var row model.MessageAttachment
	if err := s.db.WithContext(ctx).First(&row, "id = ?", attachmentID).Error; err != nil {
		return nil, "", err
	}
	if row.StorageKey == "" {
		return nil, "", gorm.ErrRecordNotFound
	}
	reader, err := s.store.Get(ctx, row.StorageKey)
	if err != nil {
		return nil, "", err
	}
	defer reader.Close()

	buf, err := io.ReadAll(io.LimitReader(reader, s.cfg.MaxImageBytes+1))
	if err != nil {
		return nil, "", err
	}
	return buf, row.MimeType, nil
}

func extensionFor(mimeType string) string {
	switch mimeType {
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ".png"
	}
}

// DeleteStoredImages 在会话删除提交后清理原图；存储故障不撤销已完成的会话删除。
func (s *Service) DeleteStoredImages(ctx context.Context, keys []string) {
	for _, key := range keys {
		if err := s.store.Delete(ctx, key); err != nil {
			s.log.Warn().Err(err).Str("storage_key", key).Msg("delete session image failed")
		}
	}
}

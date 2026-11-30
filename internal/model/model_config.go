package model

// ModelConfig 保存模型端点的非密钥配置。
// 密钥只通过环境变量注入，不落库。
type ModelConfig struct {
	Base
	Name      string `gorm:"size:128;not null" json:"name"`
	Type      string `gorm:"size:32;not null" json:"type"` // llm / embedding / rerank
	BaseURL   string `gorm:"size:512" json:"base_url"`
	Model     string `gorm:"size:128" json:"model"`
	APIKeyEnv string `gorm:"size:128" json:"api_key_env"`
	IsDefault bool   `gorm:"not null;default:false" json:"is_default"`
}

func (ModelConfig) TableName() string { return "model_configs" }

package model

// User 是平台用户。
type User struct {
	Base
	Username     string `gorm:"size:64;uniqueIndex;not null" json:"username"`
	PasswordHash string `gorm:"size:255;not null" json:"-"`
	DisplayName  string `gorm:"size:128" json:"display_name"`
}

func (User) TableName() string { return "users" }

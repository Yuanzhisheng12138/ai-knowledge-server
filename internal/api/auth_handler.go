package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/auth"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type userDTO struct {
	ID          uuid.UUID `json:"id"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
	CreatedAt   time.Time `json:"created_at"`
}

type registerRequest struct {
	Username    string `json:"username"`
	Password    string `json:"password"`
	DisplayName string `json:"display_name"`
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func toUserDTO(u *model.User) userDTO {
	return userDTO{
		ID:          u.ID,
		Username:    u.Username,
		DisplayName: u.DisplayName,
		CreatedAt:   u.CreatedAt,
	}
}

func (s *Server) register(c *gin.Context) {
	var req registerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		s.badRequest(c, "invalid request body")
		return
	}

	req.Username = strings.TrimSpace(req.Username)
	req.DisplayName = strings.TrimSpace(req.DisplayName)
	if len(req.Username) < 3 || len(req.Username) > 64 {
		s.badRequest(c, "username must be 3-64 characters")
		return
	}
	if len(req.Password) < 6 {
		s.badRequest(c, "password must be at least 6 characters")
		return
	}
	if len(req.Password) > 72 {
		s.badRequest(c, "password must be at most 72 bytes")
		return
	}
	if req.DisplayName == "" {
		req.DisplayName = req.Username
	}

	hash, err := auth.HashPassword(req.Password)
	if err != nil {
		s.internalError(c, err)
		return
	}

	user := &model.User{
		Username:     req.Username,
		PasswordHash: hash,
		DisplayName:  req.DisplayName,
	}
	if err := s.DB.WithContext(c.Request.Context()).Create(user).Error; err != nil {
		if isDuplicateKey(err) {
			fail(c, http.StatusConflict, CodeConflict, "username already exists")
			return
		}
		s.internalError(c, err)
		return
	}

	c.JSON(http.StatusCreated, gin.H{"user": toUserDTO(user)})
}

func (s *Server) login(c *gin.Context) {
	var req loginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		s.badRequest(c, "invalid request body")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" || req.Password == "" {
		s.badRequest(c, "username and password are required")
		return
	}

	var user model.User
	err := s.DB.WithContext(c.Request.Context()).
		First(&user, "username = ?", req.Username).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && !auth.CheckPassword(user.PasswordHash, req.Password)) {
		fail(c, http.StatusUnauthorized, CodeUnauthorized, "invalid username or password")
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}

	token, err := s.Auth.Issue(user.ID, user.Username)
	if err != nil {
		s.internalError(c, err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"token": token,
		"user":  toUserDTO(&user),
	})
}

func (s *Server) me(c *gin.Context) {
	var user model.User
	err := s.DB.WithContext(c.Request.Context()).
		First(&user, "id = ?", currentUserID(c)).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		fail(c, http.StatusUnauthorized, CodeUnauthorized, "user no longer exists")
		return
	}
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"user": toUserDTO(&user)})
}

func isDuplicateKey(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate key") || strings.Contains(msg, "sqlstate 23505")
}

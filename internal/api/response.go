package api

import (
	"errors"
	"net/http"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/chat"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/document"
	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/knowledge"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// 统一错误码。
const (
	CodeInvalidRequest   = "invalid_request"
	CodeUnauthorized     = "unauthorized"
	CodeForbidden        = "forbidden"
	CodeNotFound         = "not_found"
	CodeConflict         = "conflict"
	CodeFileTooLarge     = "file_too_large"
	CodeMethodNotAllowed = "method_not_allowed"
	CodeInternal         = "internal_error"
)

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type errorBody struct {
	Error errorDetail `json:"error"`
}

// fail 输出统一错误体并终止后续处理。
func fail(c *gin.Context, status int, code, message string) {
	c.AbortWithStatusJSON(status, errorBody{Error: errorDetail{Code: code, Message: message}})
}

// serviceError 把业务层错误映射为 HTTP 错误响应。
func (s *Server) serviceError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, knowledge.ErrNotFound),
		errors.Is(err, document.ErrNotFound),
		errors.Is(err, chat.ErrNotFound):
		fail(c, http.StatusNotFound, CodeNotFound, err.Error())
	case errors.Is(err, knowledge.ErrForbidden):
		fail(c, http.StatusForbidden, CodeForbidden, "you do not have access to this knowledge base")
	case errors.Is(err, document.ErrInvalidFile):
		fail(c, http.StatusBadRequest, CodeInvalidRequest, err.Error())
	case errors.Is(err, document.ErrTooLarge):
		fail(c, http.StatusRequestEntityTooLarge, CodeFileTooLarge, err.Error())
	default:
		s.Log.Error().Err(err).Str("path", c.FullPath()).Msg("request failed")
		fail(c, http.StatusInternalServerError, CodeInternal, "internal server error")
	}
}

func parseUUIDParam(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		fail(c, http.StatusBadRequest, CodeInvalidRequest, "invalid "+name)
		return uuid.Nil, false
	}
	return id, true
}

func (s *Server) badRequest(c *gin.Context, message string) {
	fail(c, http.StatusBadRequest, CodeInvalidRequest, message)
}

func (s *Server) internalError(c *gin.Context, err error) {
	s.Log.Error().Err(err).Str("path", c.FullPath()).Msg("internal error")
	fail(c, http.StatusInternalServerError, CodeInternal, "internal server error")
}

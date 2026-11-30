package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// health 是存活探针。
func (s *Server) health(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

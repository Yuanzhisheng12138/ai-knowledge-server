package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

type knowledgeBaseRequest struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func (s *Server) listKnowledgeBases(c *gin.Context) {
	items, err := s.Knowledge.List(c.Request.Context(), currentUserID(c))
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (s *Server) createKnowledgeBase(c *gin.Context) {
	var req knowledgeBaseRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		s.badRequest(c, "invalid request body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		s.badRequest(c, "name is required")
		return
	}
	if len([]rune(req.Name)) > 200 {
		s.badRequest(c, "name is too long (max 200 characters)")
		return
	}

	kb, err := s.Knowledge.Create(c.Request.Context(), currentUserID(c), req.Name, req.Description)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusCreated, kb)
}

func (s *Server) getKnowledgeBase(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	kb, err := s.Knowledge.Get(c.Request.Context(), currentUserID(c), id)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, kb)
}

func (s *Server) updateKnowledgeBase(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req knowledgeBaseRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		s.badRequest(c, "invalid request body")
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		s.badRequest(c, "name is required")
		return
	}

	kb, err := s.Knowledge.Update(c.Request.Context(), currentUserID(c), id, req.Name, req.Description)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, kb)
}

func (s *Server) deleteKnowledgeBase(c *gin.Context) {
	id, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	if err := s.Knowledge.Delete(c.Request.Context(), currentUserID(c), id); err != nil {
		s.serviceError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

type searchRequest struct {
	Query string `json:"query"`
	TopK  int    `json:"top_k"`
}

func (s *Server) searchKnowledgeBase(c *gin.Context) {
	kbID, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	var req searchRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		s.badRequest(c, "invalid request body")
		return
	}
	req.Query = strings.TrimSpace(req.Query)
	if req.Query == "" {
		s.badRequest(c, "query is required")
		return
	}

	ctx := c.Request.Context()
	if err := s.Knowledge.Authorize(ctx, currentUserID(c), kbID); err != nil {
		s.serviceError(c, err)
		return
	}

	topK := req.TopK
	if topK <= 0 {
		topK = 5
	}
	if topK > 50 {
		topK = 50
	}

	items, err := s.Retrieval.Search(ctx, kbID, req.Query, topK)
	if err != nil {
		s.internalError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

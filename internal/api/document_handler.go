package api

import (
	"errors"
	"net/http"

	"github.com/Yuanzhisheng12138/ai-knowledge-server/internal/document"
	"github.com/gin-gonic/gin"
)

const maxUploadBytes int64 = document.DefaultMaxUploadBytes

func (s *Server) uploadDocument(c *gin.Context) {
	kbID, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}

	// 预留 1 MiB 给 multipart 头部，文件本体由 document.Service 再做精确校验。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxUploadBytes+(1<<20))

	header, err := c.FormFile("file")
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			fail(c, http.StatusRequestEntityTooLarge, CodeFileTooLarge, "file exceeds the upload limit")
			return
		}
		s.badRequest(c, "multipart field \"file\" is required")
		return
	}

	file, err := header.Open()
	if err != nil {
		s.internalError(c, err)
		return
	}
	defer file.Close()

	doc, err := s.Documents.Upload(c.Request.Context(), currentUserID(c), kbID, header.Filename, header.Size, file)
	if err != nil {
		s.serviceError(c, err)
		return
	}

	c.JSON(http.StatusCreated, gin.H{
		"id":       doc.ID,
		"filename": doc.Filename,
		"status":   doc.Status,
	})
}

func (s *Server) listDocuments(c *gin.Context) {
	kbID, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	items, err := s.Documents.List(c.Request.Context(), currentUserID(c), kbID)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items})
}

func (s *Server) getDocument(c *gin.Context) {
	docID, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	detail, err := s.Documents.Get(c.Request.Context(), currentUserID(c), docID)
	if err != nil {
		s.serviceError(c, err)
		return
	}
	c.JSON(http.StatusOK, detail)
}

func (s *Server) deleteDocument(c *gin.Context) {
	docID, ok := parseUUIDParam(c, "id")
	if !ok {
		return
	}
	if err := s.Documents.Delete(c.Request.Context(), currentUserID(c), docID); err != nil {
		s.serviceError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

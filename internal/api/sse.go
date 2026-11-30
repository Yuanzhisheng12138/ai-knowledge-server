package api

import (
	"encoding/json"
	"fmt"

	"github.com/gin-gonic/gin"
)

// writeSSE 写入一条 SSE 事件并立即 flush。
func writeSSE(c *gin.Context, event string, data any) error {
	payload, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("sse: marshal event %s: %w", event, err)
	}
	if _, err := fmt.Fprintf(c.Writer, "event: %s\ndata: %s\n\n", event, payload); err != nil {
		return fmt.Errorf("sse: write event %s: %w", event, err)
	}
	c.Writer.Flush()
	return nil
}

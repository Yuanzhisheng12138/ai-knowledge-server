// Package logging 统一日志输出格式。
package logging

import (
	"os"
	"time"

	"github.com/rs/zerolog"
)

// New 根据运行模式创建 logger：release 输出 JSON，其余输出易读的控制台格式。
func New(mode string) zerolog.Logger {
	if mode == "release" {
		return zerolog.New(os.Stdout).With().Timestamp().Logger()
	}
	writer := zerolog.ConsoleWriter{Out: os.Stdout, TimeFormat: time.RFC3339}
	return zerolog.New(writer).With().Timestamp().Logger()
}

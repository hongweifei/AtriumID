// Package platform bundles process-level plumbing: logging, HTTP middleware and problem responses.
package platform

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// NewLogger builds a structured logger writing to standard error.
func NewLogger(level, environment string) *slog.Logger {
	logger, _, err := NewLoggerWithFile(level, environment, "")
	if err != nil {
		return slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	return logger
}

// NewLoggerWithFile also appends to a log file when a path is configured.
func NewLoggerWithFile(level, environment, path string) (*slog.Logger, io.Closer, error) {
	writer := io.Writer(os.Stderr)
	var closer io.Closer
	if path != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, nil, err
		}
		rotateLogFile(path)
		file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return nil, nil, err
		}
		// A Windows service has no console, so writing to stderr fails; io.MultiWriter
		// would then abandon the file as well and every log line would be lost.
		writer = teeWriter{os.Stderr, file}
		closer = file
	}
	var handler slog.Handler
	opts := &slog.HandlerOptions{Level: parseLevel(level)}
	if environment == "development" {
		handler = slog.NewTextHandler(writer, opts)
	} else {
		handler = slog.NewJSONHandler(writer, opts)
	}
	return slog.New(handler).With("service", "atrium"), closer, nil
}

const logRotationSize = 20 << 20

func rotateLogFile(path string) {
	info, err := os.Stat(path)
	if err != nil || info.Size() < logRotationSize {
		return
	}
	_ = os.Remove(path + ".1")
	_ = os.Rename(path, path+".1")
}

// teeWriter writes to every sink even when one of them fails, so a log file still
// receives lines when the process has no usable standard error (a Windows service).
type teeWriter []io.Writer

func (w teeWriter) Write(p []byte) (int, error) {
	var firstErr error
	for _, target := range w {
		if _, err := target.Write(p); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return len(p), firstErr
}

func parseLevel(level string) slog.Level {
	switch strings.ToLower(level) {
	case "debug":
		return slog.LevelDebug
	case "warn":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

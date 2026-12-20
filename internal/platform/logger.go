package platform

import (
	"io"
	"log/slog"
	"os"
	"strings"
)

// sensitiveKeys are key fragments whose values are always redacted.
func sensitiveKeys() []string {
	return []string{"authorization", "api_key", "apikey", "password", "token", "secret"}
}

// NewLogger returns a redacting JSON logger on stdout tagged with service and
// version; extra handlers (e.g. OpenTelemetry) get every record too.
func NewLogger(service, version, level string, extra ...slog.Handler) *slog.Logger {
	return buildLogger(os.Stdout, service, version, level, extra...)
}

func buildLogger(w io.Writer, service, version, level string, extra ...slog.Handler) *slog.Logger {
	opts := &slog.HandlerOptions{Level: parseLevel(level), ReplaceAttr: redact}
	var handler slog.Handler = slog.NewJSONHandler(w, opts)
	if len(extra) > 0 {
		handler = slog.NewMultiHandler(append([]slog.Handler{handler}, extra...)...)
	}
	return slog.New(handler).With("service", service, "version", version)
}

// redact hides values whose key contains a sensitive fragment (any case).
func redact(_ []string, attr slog.Attr) slog.Attr {
	key := strings.ToLower(attr.Key)
	for _, fragment := range sensitiveKeys() {
		if strings.Contains(key, fragment) {
			return slog.String(attr.Key, redacted)
		}
	}
	return attr
}

// parseLevel parses debug/info/warn/error (any case); default info.
func parseLevel(name string) slog.Level {
	var level slog.Level
	if err := level.UnmarshalText([]byte(name)); err != nil {
		return slog.LevelInfo
	}
	return level
}

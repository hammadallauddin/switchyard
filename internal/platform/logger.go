package platform

import (
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"unicode"
)

// sensitiveWords are whole words in a key whose values are always redacted.
// Whole words, so "admin_token" is hidden but "prompt_tokens" is not.
func sensitiveWords() []string {
	return []string{"authorization", "apikey", "passwd", "password", "secret", "token"}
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

// redact hides the value of any attribute whose key is sensitive.
func redact(_ []string, attr slog.Attr) slog.Attr {
	if isSensitiveKey(attr.Key) {
		return slog.String(attr.Key, redacted)
	}
	return attr
}

// isSensitiveKey reports whether key contains a sensitive word or "api key".
func isSensitiveKey(key string) bool {
	words := keyWords(key)
	for i, word := range words {
		if slices.Contains(sensitiveWords(), word) || word == "api" && i+1 < len(words) && words[i+1] == "key" {
			return true
		}
	}
	return false
}

// keyWords splits a snake_case, kebab-case or camelCase key into lowercase words.
func keyWords(key string) []string {
	var words []string
	var word strings.Builder
	flush := func() {
		if word.Len() > 0 {
			words = append(words, strings.ToLower(word.String()))
			word.Reset()
		}
	}
	prevLower := false
	for _, r := range key {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			prevLower = false
			continue
		}
		if unicode.IsUpper(r) && prevLower {
			flush()
		}
		word.WriteRune(r)
		prevLower = unicode.IsLower(r) || unicode.IsDigit(r)
	}
	flush()
	return words
}

// parseLevel parses debug/info/warn/error (any case); default info.
func parseLevel(name string) slog.Level {
	var level slog.Level
	if err := level.UnmarshalText([]byte(name)); err != nil {
		return slog.LevelInfo
	}
	return level
}

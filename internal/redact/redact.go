// Package redact provides helpers that remove sensitive values from
// configuration snapshots, log lines and audit payloads.
package redact

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Placeholder replaces sensitive values.
const Placeholder = "[REDACTED]"

var sensitiveKeywords = []string{
	"token", "secret", "password", "passwd", "authorization",
	"cookie", "api_key", "apikey", "credential",
}

// keyValuePattern matches common "key=value" and `"key":"value"` text forms.
var keyValuePattern = regexp.MustCompile(`(?i)("?[A-Za-z0-9_.-]*(?:token|secret|password|passwd|authorization|cookie|api_key|apikey|credential)[A-Za-z0-9_.-]*"?)(\s*[:=]\s*)("?)([^\s",}]+)`)

// IsSensitiveKey reports whether key contains one of the sensitive keywords,
// ignoring ASCII case.
func IsSensitiveKey(key string) bool {
	lower := strings.ToLower(key)
	for _, keyword := range sensitiveKeywords {
		if strings.Contains(lower, keyword) {
			return true
		}
	}
	return false
}

// Value recursively replaces values whose object key is sensitive. Maps and
// slices are copied; other values are returned unchanged.
func Value(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			if IsSensitiveKey(key) {
				out[key] = Placeholder
				continue
			}
			out[key] = Value(item)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, item := range typed {
			out[i] = Value(item)
		}
		return out
	default:
		return v
	}
}

// JSON redacts sensitive keys in a JSON document. Invalid JSON is treated as
// plain text via Text.
func JSON(raw []byte) string {
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return Text(string(raw))
	}
	redacted := Value(value)
	out, err := json.Marshal(redacted)
	if err != nil {
		return Text(string(raw))
	}
	return string(out)
}

// Text masks key/value pairs whose key looks sensitive.
func Text(text string) string {
	return keyValuePattern.ReplaceAllString(text, "${1}${2}${3}"+Placeholder)
}

package telemetry

import (
	"unicode/utf8"

	"mcpproxy/internal/redact"
)

func truncateBytes(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func truncateRunes(text string, maxRunes int) string {
	if maxRunes <= 0 || text == "" {
		return ""
	}
	count := 0
	for index := range text {
		if count == maxRunes {
			return text[:index]
		}
		count++
	}
	return text
}

func sanitizeText(sanitizer func(string) string, text string) string {
	text = redact.Text(text)
	if sanitizer != nil {
		text = sanitizer(text)
	}
	return text
}
